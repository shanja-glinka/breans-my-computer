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
	"os"
	"path/filepath"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/transferv1"
)

// ErrArchiveMismatch reports that an archive does not have the size and digest its command declared, or that
// the Orchestrator answered with other ones. Nothing is kept from a mismatched download.
var ErrArchiveMismatch = errors.New("transfer archive does not match its declared size or digest")

// archiveContentType is the media type of a session archive, a tar stream.
const archiveContentType = "application/x-tar"

// ArchiveTransport moves one archive body. platform/machinehttp.StreamClient implements it.
type ArchiveTransport interface {
	// Upload sends size bytes of body to url and returns the answer body.
	Upload(ctx context.Context, url string, headers http.Header, body io.Reader, size int64) ([]byte, error)
	// Download writes the body of url to w, failing above maxBytes.
	Download(ctx context.Context, url string, headers http.Header, w io.Writer, maxBytes int64) error
}

// TransferSigner sets the transfer proof of an archive request for claims. The main host's HMAC signer and a
// shared host's Ed25519 signer implement it. A personal machine has no archive proof and cannot move archives.
type TransferSigner interface {
	SignTransfer(req *http.Request, claims transferv1.Claims) error
}

// Archives moves the archives of worker transfers between this host and its Orchestrator. The base URL is the
// configured one; a command never names an address. Archives is safe for concurrent use when its transport
// and signer are.
type Archives struct {
	base   string
	stream ArchiveTransport
	signer TransferSigner
}

// ArchiveReceipt is what the Orchestrator holds of an uploaded archive.
type ArchiveReceipt struct {
	Size   int64
	SHA256 string
}

// archiveReceipt is the answer of an accepted upload on the wire.
type archiveReceipt struct {
	wire.Header
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// NewArchives builds the archive client of the Orchestrator at baseURL. Every argument is required.
func NewArchives(baseURL string, stream ArchiveTransport, signer TransferSigner) (*Archives, error) {
	if baseURL == "" || stream == nil || signer == nil {
		return nil, errors.New("archive client needs a base URL, a transport and a signer")
	}
	return &Archives{base: baseURL, stream: stream, signer: signer}, nil
}

// archiveClaims checks the identifiers of one archive request and returns its signed claims. The identifiers
// end up in a route path, so only their exact shapes pass.
func archiveClaims(transferID, itemID, commandID string, fence int64, digest string, size int64) (transferv1.Claims, error) {
	if uuid.Validate(transferID) != nil || uuid.Validate(commandID) != nil || !transferv1.ValidItemID(itemID) ||
		fence < 1 || size < 1 || !transferv1.ValidDigest(digest) {
		return transferv1.Claims{}, errors.New("archive request has invalid identifiers")
	}
	return transferv1.Claims{TransferID: transferID, ItemID: itemID, CommandID: commandID, Fence: fence, SHA256: digest, Size: size}, nil
}

// UploadArchive streams the archive file of one item to the Orchestrator and returns what it holds. The file is
// hashed first, because the signed claims carry its size and digest, and then streamed through the same
// descriptor, so a path replaced meanwhile cannot change what is sent; a mismatch makes the server refuse it.
// The answer must repeat the claims, or the upload fails with [ErrArchiveMismatch]. The file must be an absolute
// path to a regular file.
func (a *Archives) UploadArchive(ctx context.Context, transferID, itemID, commandID string, fence int64, file string) (ArchiveReceipt, error) {
	if !filepath.IsAbs(file) {
		return ArchiveReceipt{}, errors.New("archive path must be absolute")
	}
	f, err := os.Open(file) //nolint:gosec // the host worker names its own transfer folder
	if err != nil {
		return ArchiveReceipt{}, fmt.Errorf("open archive: %w", err)
	}
	defer f.Close() //nolint:errcheck // read-only file
	info, err := f.Stat()
	if err != nil {
		return ArchiveReceipt{}, fmt.Errorf("stat archive: %w", err)
	}
	if !info.Mode().IsRegular() {
		return ArchiveReceipt{}, errors.New("archive is not a regular file")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ArchiveReceipt{}, fmt.Errorf("hash archive: %w", err)
	}
	digest := hex.EncodeToString(h.Sum(nil))
	claims, err := archiveClaims(transferID, itemID, commandID, fence, digest, info.Size())
	if err != nil {
		return ArchiveReceipt{}, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return ArchiveReceipt{}, fmt.Errorf("rewind archive: %w", err)
	}
	url := a.base + transferv1.UploadPath(transferID, itemID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, http.NoBody)
	if err != nil {
		return ArchiveReceipt{}, fmt.Errorf("build upload: %w", err)
	}
	if err := a.signer.SignTransfer(req, claims); err != nil {
		return ArchiveReceipt{}, fmt.Errorf("sign upload: %w", err)
	}
	req.Header.Set("Content-Type", archiveContentType)
	raw, err := a.stream.Upload(ctx, url, req.Header, f, claims.Size)
	if err != nil {
		return ArchiveReceipt{}, fmt.Errorf("upload archive: %w", err)
	}
	var receipt archiveReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return ArchiveReceipt{}, fmt.Errorf("decode archive receipt: %w", err)
	}
	if err := wire.CheckVersion(receipt.V); err != nil {
		return ArchiveReceipt{}, err
	}
	if receipt.Size != claims.Size || receipt.SHA256 != digest {
		return ArchiveReceipt{}, ErrArchiveMismatch
	}
	return ArchiveReceipt{Size: receipt.Size, SHA256: receipt.SHA256}, nil
}

// DownloadArchive fetches the archive of one item into dest. The bytes go to dest+".partial", a file of mode 0600
// that is removed first if it is there and created exclusively. Once every byte has arrived, the exact size and
// the digest are checked, the file is synced and renamed over dest, and the folder of dest is synced. A failure
// before the rename removes the partial file and leaves dest as it was. A failure to sync the folder after the
// rename is returned with dest already replaced by the verified archive; a retry of the same download is idempotent
// and finds the same bytes. dest must be an absolute path.
func (a *Archives) DownloadArchive(ctx context.Context, transferID, itemID, commandID string, fence int64, digest string, size int64, dest string) error {
	if !filepath.IsAbs(dest) {
		return errors.New("archive destination must be absolute")
	}
	claims, err := archiveClaims(transferID, itemID, commandID, fence, digest, size)
	if err != nil {
		return err
	}
	partial := dest + ".partial"
	if err := os.Remove(partial); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear partial archive: %w", err)
	}
	f, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the host worker names its own transfer folder
	if err != nil {
		return fmt.Errorf("create partial archive: %w", err)
	}
	h := sha256.New()
	cw := &countWriter{w: io.MultiWriter(f, h)}
	if err := a.fetch(ctx, transferID, itemID, claims, cw, size); err != nil {
		return failPartial(f, partial, err)
	}
	if cw.n != size || hex.EncodeToString(h.Sum(nil)) != digest {
		return failPartial(f, partial, ErrArchiveMismatch)
	}
	if err := f.Sync(); err != nil {
		return failPartial(f, partial, fmt.Errorf("sync partial archive: %w", err))
	}
	if err := f.Close(); err != nil {
		return failPartial(nil, partial, fmt.Errorf("close partial archive: %w", err))
	}
	if err := os.Rename(partial, dest); err != nil {
		return failPartial(nil, partial, fmt.Errorf("place archive: %w", err))
	}
	if err := syncDir(filepath.Dir(dest)); err != nil {
		return fmt.Errorf("sync archive folder: %w", err)
	}
	return nil
}

// fetch signs and streams the download of one item into w.
func (a *Archives) fetch(ctx context.Context, transferID, itemID string, claims transferv1.Claims, w io.Writer, size int64) error {
	url := a.base + transferv1.DownloadPath(transferID, itemID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return fmt.Errorf("build download: %w", err)
	}
	if err := a.signer.SignTransfer(req, claims); err != nil {
		return fmt.Errorf("sign download: %w", err)
	}
	if err := a.stream.Download(ctx, url, req.Header, w, size); err != nil {
		return fmt.Errorf("download archive: %w", err)
	}
	return nil
}

// failPartial closes f when it is still open, removes the partial file and returns cause. A nil f means the file
// is already closed.
func failPartial(f *os.File, partial string, cause error) error {
	if f != nil {
		_ = f.Close()
	}
	_ = os.Remove(partial)
	return cause
}

// countWriter counts the bytes written through it.
type countWriter struct {
	w io.Writer
	n int64
}

// Write implements io.Writer.
func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// syncDir makes the entries of dir durable.
func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // the folder of an archive the host worker placed
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}
