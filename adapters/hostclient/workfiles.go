package hostclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strconv"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
)

// ErrWorkFileMismatch reports that the bytes of a work file do not have the size and sha256 the caller expected, or that the
// answer names other facts than the file announced. Nothing is kept from a mismatched download.
var ErrWorkFileMismatch = errors.New("work file does not match its announced size or sha256")

// ErrWorkFilesUnsupported reports an Orchestrator that has no route for the files of a Work: it answered the host route with a bare
// 404, no refusal of its own. It is no failure that repeating cures, so it carries no wire code and the transfer does not repeat on it
// (the computer announces the capability again at its next registration, and an Orchestrator that learned the route serves it then).
var ErrWorkFilesUnsupported = errors.New("the orchestrator does not serve the files of a work")

// notSupported turns the bare 404 of a route nobody mounted into [ErrWorkFilesUnsupported]; every other error passes unchanged.
func notSupported(err error) error {
	if status, ok := errors.AsType[*machinehttp.StatusError](err); ok && status.Status == http.StatusNotFound {
		return ErrWorkFilesUnsupported
	}
	return err
}

// WorkFileTransport moves the body of one file call. platform/machinehttp.StreamClient implements it.
type WorkFileTransport interface {
	// Put sends size bytes of body to url as a PUT and returns the answer body.
	Put(ctx context.Context, url string, headers http.Header, body io.Reader, size int64) ([]byte, error)
	// Upload sends size bytes of body to url as a POST (none for a call without a body) and returns the answer body.
	Upload(ctx context.Context, url string, headers http.Header, body io.Reader, size int64) ([]byte, error)
	// DownloadWithHeader writes the body of url to w, failing above maxBytes, and returns the answer header.
	DownloadWithHeader(ctx context.Context, url string, headers http.Header, w io.Writer, maxBytes int64) (http.Header, error)
}

// WorkFileSigner sets the machine proof of a streaming call on req; bodySHA256 is the 32-byte sha256 the caller declares for
// the body, empty for a call without one. The signers of the main host (HMAC), of a shared worker and of a personal machine
// (Ed25519) implement it.
type WorkFileSigner interface {
	SignStream(req *http.Request, route string, bodySHA256 []byte) error
}

// WorkFiles moves the bytes of the files of a Work between this computer and Core over the host route of the Orchestrator
// (IMPL-071 P7, stage 3). The base URL is the configured one; a command never names an address, and a request body never
// names an owner or a host: the Orchestrator adds the authority of the verified computer. It is safe for concurrent use when
// its transport and signer are.
type WorkFiles struct {
	base   string
	hostID string
	stream WorkFileTransport
	signer WorkFileSigner
	// generation is the registration generation the host holds now; a bound client carries it in the query of every file call (IMPL-084 phase 4-O4 C3).
	generation func() int64
}

// NewWorkFiles builds the client of the Orchestrator at baseURL for the computer hostID. Every argument is required.
func NewWorkFiles(baseURL, hostID string, stream WorkFileTransport, signer WorkFileSigner) (*WorkFiles, error) {
	if baseURL == "" || hostID == "" || stream == nil || signer == nil {
		return nil, errors.New("work file client needs a base URL, a host id, a transport and a signer")
	}
	return &WorkFiles{base: baseURL, hostID: hostID, stream: stream, signer: signer}, nil
}

func (c *WorkFiles) url(fileID string) (string, error) {
	if !workfilesv1.ValidFileID(fileID) {
		return "", errors.New("work file id must be a lower-case uuid")
	}
	return c.base + workfilesv1.HostPath(c.hostID, fileID), nil
}

// BindGeneration makes every file call carry the registration generation the host holds now, in the query of the call, which the
// signature covers. The Orchestrator refuses the call of an older process of the host with the stale fence (IMPL-084 phase 4-O4 C3). A
// client that is not bound, or a generation below one, sends none, and the Orchestrator refuses that call.
func (c *WorkFiles) BindGeneration(current func() int64) {
	c.generation = current
}

// callTarget returns the target of a file call: base with the query q, and the generation the host holds now when the client is bound.
// It is built before the call is signed, because the signature covers the query.
func (c *WorkFiles) callTarget(base string, q neturl.Values) string {
	if c.generation != nil {
		if g := c.generation(); g >= 1 {
			q.Set(workfilesv1.QueryHostGeneration, strconv.FormatInt(g, 10))
		}
	}
	if len(q) == 0 {
		return base
	}
	return base + "?" + q.Encode()
}

// Download fetches the bytes of an inbound file (or of a stored outbound one) into w and returns the sha256 the answer named.
// The body is bounded by maxBytes. The caller checks size and digest against what it was told about the file; the bytes
// written to w before a failure are not undone, the caller discards them. A refusal is a *wire.Error whose code the caller
// reads (workfilesv1 codes, binding_mismatch, bound_elsewhere, not_found, invalid_state); a transport failure is an
// unavailable error, which the caller repeats.
func (c *WorkFiles) Download(ctx context.Context, fileID string, w io.Writer, maxBytes int64) (sha string, err error) {
	url, err := c.url(fileID)
	if err != nil {
		return "", err
	}
	url = c.callTarget(url, neturl.Values{})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return "", fmt.Errorf("build work file download: %w", err)
	}
	if err := c.signer.SignStream(req, workfilesv1.RouteClass, nil); err != nil {
		return "", fmt.Errorf("sign work file download: %w", err)
	}
	header, err := c.stream.DownloadWithHeader(ctx, url, req.Header, w, maxBytes)
	if err != nil {
		return "", fmt.Errorf("download work file: %w", notSupported(err))
	}
	return header.Get(workfilesv1.HeaderSHA256), nil
}

// Confirm tells Core that the bytes of the inbound file fileID are in the store of this computer (delivered) or that the computer
// could not take the file (failed, with a reason of the closed list of domain/workfile). A repeat answers the state the file is in;
// a late or repeated update changes nothing (Applied false). Refusals are as for [WorkFiles.Download]; an Orchestrator or a Core that
// does not serve the confirmation answers [ErrWorkFilesUnsupported].
func (c *WorkFiles) Confirm(ctx context.Context, fileID string, delivered bool, reason string) (workfilesv1.ConfirmResponse, error) {
	base, err := c.url(fileID)
	if err != nil {
		return workfilesv1.ConfirmResponse{}, err
	}
	q := neturl.Values{}
	if delivered {
		q.Set(workfilesv1.QueryOutcome, workfilesv1.OutcomeDelivered)
	} else {
		q.Set(workfilesv1.QueryOutcome, workfilesv1.OutcomeFailed)
		q.Set(workfilesv1.QueryReason, reason)
	}
	target := c.callTarget(base, q)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, http.NoBody)
	if err != nil {
		return workfilesv1.ConfirmResponse{}, fmt.Errorf("build work file confirmation: %w", err)
	}
	if err := c.signer.SignStream(req, workfilesv1.RouteClass, nil); err != nil {
		return workfilesv1.ConfirmResponse{}, fmt.Errorf("sign work file confirmation: %w", err)
	}
	raw, err := c.stream.Upload(ctx, target, req.Header, nil, 0)
	if err != nil {
		return workfilesv1.ConfirmResponse{}, fmt.Errorf("confirm work file: %w", notSupported(err))
	}
	var out workfilesv1.ConfirmResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return workfilesv1.ConfirmResponse{}, fmt.Errorf("decode work file confirmation: %w", err)
	}
	if err := wire.CheckVersion(out.V); err != nil {
		return workfilesv1.ConfirmResponse{}, err
	}
	if out.FileID != fileID {
		return workfilesv1.ConfirmResponse{}, ErrWorkFileMismatch
	}
	return out, nil
}

// unsupportedReport marks the answer of an Orchestrator or a Core that does not serve the report of a failed outbound file; the program
// above reads it by NotSupported and leaves the file announced.
type unsupportedReport struct{ cause error }

func (e unsupportedReport) Error() string      { return e.cause.Error() }
func (e unsupportedReport) Unwrap() error      { return e.cause }
func (e unsupportedReport) NotSupported() bool { return true }

// FailOutbound tells Core that the outbound file fileID will never be uploaded (for a reason of the closed list of domain/workfile): the
// reservation is released and the files attached from it fail with it. keptPath is where this computer kept its copy, empty for
// none; the owner of the work is shown it. A repeat answers the state the file is in. An Orchestrator or a
// Core that does not serve the report answers [ErrWorkFilesUnsupported] (a bare 404, or a refusal of state from a Core that predates it).
func (c *WorkFiles) FailOutbound(ctx context.Context, fileID, reason, keptPath string) (workfilesv1.ConfirmResponse, error) {
	base, err := c.url(fileID)
	if err != nil {
		return workfilesv1.ConfirmResponse{}, err
	}
	q := neturl.Values{}
	q.Set(workfilesv1.QueryOutcome, workfilesv1.OutcomeFailed)
	q.Set(workfilesv1.QueryReason, reason)
	q.Set(workfilesv1.QueryDirection, workfilesv1.DirectionOut)
	target := c.callTarget(base, q)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, http.NoBody)
	if err != nil {
		return workfilesv1.ConfirmResponse{}, fmt.Errorf("build work file report: %w", err)
	}
	if err := c.signer.SignStream(req, workfilesv1.RouteClass, nil); err != nil {
		return workfilesv1.ConfirmResponse{}, fmt.Errorf("sign work file report: %w", err)
	}
	workfilesv1.SetKeptPath(req.Header, keptPath)
	raw, err := c.stream.Upload(ctx, target, req.Header, nil, 0)
	if err != nil {
		err = notSupported(err)
		if errors.Is(err, ErrWorkFilesUnsupported) || wire.CodeOf(err) == wire.CodeInvalidState {
			err = unsupportedReport{err}
		}
		return workfilesv1.ConfirmResponse{}, fmt.Errorf("fail work file: %w", err)
	}
	var out workfilesv1.ConfirmResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return workfilesv1.ConfirmResponse{}, fmt.Errorf("decode work file report: %w", err)
	}
	if err := wire.CheckVersion(out.V); err != nil {
		return workfilesv1.ConfirmResponse{}, err
	}
	if out.FileID != fileID {
		return workfilesv1.ConfirmResponse{}, ErrWorkFileMismatch
	}
	return out, nil
}

// Upload sends size bytes of body as the bytes of an announced outbound file whose sha256 (64 lower-case hex digits) is sha.
// The sha256 is signed into the call before a byte moves, so the server refuses a body that does not reproduce it. The answer
// is the stored file; a repeat of the same upload answers the same media id. Refusals are as for [WorkFiles.Download].
func (c *WorkFiles) Upload(ctx context.Context, fileID string, body io.Reader, size int64, sha string) (workfilesv1.PutResponse, error) {
	url, err := c.url(fileID)
	if err != nil {
		return workfilesv1.PutResponse{}, err
	}
	declared, err := hex.DecodeString(sha)
	if err != nil || len(declared) != sha256.Size || size < 1 || size > workfilesv1.MaxFileBytes {
		return workfilesv1.PutResponse{}, errors.New("work file upload needs a size within the limit and a sha256")
	}
	url = c.callTarget(url, neturl.Values{})
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, http.NoBody)
	if err != nil {
		return workfilesv1.PutResponse{}, fmt.Errorf("build work file upload: %w", err)
	}
	if err := c.signer.SignStream(req, workfilesv1.RouteClass, declared); err != nil {
		return workfilesv1.PutResponse{}, fmt.Errorf("sign work file upload: %w", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	raw, err := c.stream.Put(ctx, url, req.Header, body, size)
	if err != nil {
		return workfilesv1.PutResponse{}, fmt.Errorf("upload work file: %w", notSupported(err))
	}
	var out workfilesv1.PutResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return workfilesv1.PutResponse{}, fmt.Errorf("decode work file receipt: %w", err)
	}
	if err := wire.CheckVersion(out.V); err != nil {
		return workfilesv1.PutResponse{}, err
	}
	if out.FileID != fileID || out.MediaID == "" {
		return workfilesv1.PutResponse{}, ErrWorkFileMismatch
	}
	return out, nil
}
