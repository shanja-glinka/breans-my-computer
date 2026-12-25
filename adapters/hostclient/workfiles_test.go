package hostclient_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

const (
	wfHost = "host-a"
	wfFile = "00000000-0000-4000-8000-0000000000f1"
)

var wfAuthority = workfilesv1.Authority{OwnerID: "00000000-0000-4000-8000-0000000000a1", HostID: wfHost, Generation: 4}

// wfCore is a Core that serves the two routes by the contract: it verifies the Orchestrator's stream assertion from the
// headers, answers a GET with the bytes of its file and checks a PUT against the digest the assertion declared.
type wfCore struct {
	t        *testing.T
	content  []byte
	cutAt    int // a GET that ends here, with the length of the whole file declared
	puts     [][]byte
	notYet   int // the first PUTs are answered with not-yet
	authSeen []workfilesv1.Authority
}

func (c *wfCore) handler(verifier *serviceauth.MachineVerifier) http.Handler {
	mux := http.NewServeMux()
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.authSeen = append(c.authSeen, workfilesv1.ParseAuthority(r.URL.Query()))
		if r.PathValue("id") != wfFile {
			machinehttp.WriteError(w, wire.NewError(wire.CodeNotFound, ""))
			return
		}
		if r.Method == http.MethodGet {
			sum := sha256.Sum256(c.content)
			w.Header().Set(workfilesv1.HeaderSHA256, hex.EncodeToString(sum[:]))
			w.Header().Set("Content-Length", strconv.Itoa(len(c.content)))
			n := len(c.content)
			if c.cutAt > 0 {
				n = c.cutAt
			}
			_, _ = w.Write(c.content[:n])
			return
		}
		body, _ := io.ReadAll(r.Body)
		declared, _ := machinehttp.DeclaredBodyDigest(r.Context())
		got := sha256.Sum256(body)
		if !bytes.Equal(declared, got[:]) {
			machinehttp.WriteError(w, wire.NewError(workfilesv1.CodeMismatch, ""))
			return
		}
		if c.notYet > 0 {
			c.notYet--
			machinehttp.WriteError(w, wire.NewError(workfilesv1.CodeNotYet, ""))
			return
		}
		c.puts = append(c.puts, body)
		machinehttp.WriteJSON(w, http.StatusOK, workfilesv1.PutResponse{Header: wire.V1(), FileID: wfFile, MediaID: "media-1", State: "stored"})
	})
	mux.Handle("GET "+workfilesv1.CorePathPrefix+"{id}", verifier.VerifyStreamHTTP(workfilesv1.RouteClass, serve, wire.ServiceOrchestrator))
	mux.Handle("PUT "+workfilesv1.CorePathPrefix+"{id}", verifier.VerifyStreamHTTP(workfilesv1.RouteClass, serve, wire.ServiceOrchestrator))
	return mux
}

// startOrchestrator runs the hop the Orchestrator makes: it verifies the host's stream assertion, builds the authority and calls
// Core with its own assertion, streaming the body through.
func startOrchestrator(t *testing.T, core *wfCore) (url string, hostSigner *serviceauth.MachineSigner) {
	t.Helper()
	hostKey, coreKey := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	coreVerifier, err := serviceauth.NewMachineVerifier(serviceauth.AudienceCore, serviceauth.MachinePeer{Issuer: serviceauth.IssuerOrchestrator, Key: coreKey})
	if err != nil {
		t.Fatal(err)
	}
	coreSrv := httptest.NewServer(core.handler(coreVerifier))
	t.Cleanup(coreSrv.Close)
	orchSigner, err := serviceauth.NewMachineSigner(coreKey, serviceauth.IssuerOrchestrator, serviceauth.AudienceCore)
	if err != nil {
		t.Fatal(err)
	}
	hostVerifier, err := serviceauth.NewMachineVerifier(serviceauth.AudienceOrchestrator, serviceauth.MachinePeer{Issuer: serviceauth.HostIssuer(wfHost), Key: hostKey})
	if err != nil {
		t.Fatal(err)
	}
	hop := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		declared, _ := machinehttp.DeclaredBodyDigest(r.Context())
		req, err := http.NewRequestWithContext(r.Context(), r.Method, coreSrv.URL+workfilesv1.CoreTarget(r.PathValue("id"), wfAuthority), r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		req.ContentLength = r.ContentLength
		if r.Method == http.MethodGet {
			declared = nil
		}
		if err := orchSigner.SignStream(req, workfilesv1.RouteClass, declared); err != nil {
			t.Error(err)
			return
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			machinehttp.WriteError(w, wire.NewError(wire.CodeUnavailable, ""))
			return
		}
		defer func() { _ = resp.Body.Close() }()
		maps.Copy(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
	mux := http.NewServeMux()
	mux.Handle("GET /internal/v1/hosts/{host}/work:files/{id}", hostVerifier.VerifyStreamHTTP(workfilesv1.RouteClass, hop, serviceauth.HostIssuer(wfHost)))
	mux.Handle("PUT /internal/v1/hosts/{host}/work:files/{id}", hostVerifier.VerifyStreamHTTP(workfilesv1.RouteClass, hop, serviceauth.HostIssuer(wfHost)))
	orch := httptest.NewServer(mux)
	t.Cleanup(orch.Close)
	signer, err := serviceauth.NewMachineSigner(hostKey, serviceauth.HostIssuer(wfHost), serviceauth.AudienceOrchestrator)
	if err != nil {
		t.Fatal(err)
	}
	return orch.URL, signer
}

func newWorkFiles(t *testing.T, core *wfCore) *hostclient.WorkFiles {
	t.Helper()
	url, signer := startOrchestrator(t, core)
	stream, err := machinehttp.NewStreamClient(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c, err := hostclient.NewWorkFiles(url, wfHost, stream, signer)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func digest(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// TestWorkFilesGoThroughTheHostRouteToCore: a download and an upload cross the Orchestrator hop, carry the authority of the
// verified host in the signed query, and move bytes larger than the buffered machine bound.
func TestWorkFilesGoThroughTheHostRouteToCore(t *testing.T) {
	content := bytes.Repeat([]byte("file bytes "), 700<<10/11*8) // about 5.4 MiB, over the 4 MiB machine bound
	core := &wfCore{t: t, content: content}
	c := newWorkFiles(t, core)
	var got bytes.Buffer
	sum, err := c.Download(context.Background(), wfFile, &got, int64(len(content)))
	if err != nil || sum != digest(content) || !bytes.Equal(got.Bytes(), content) {
		t.Fatalf("download: %v sha %q, %d bytes", err, sum, got.Len())
	}
	out, err := c.Upload(context.Background(), wfFile, bytes.NewReader(content), int64(len(content)), digest(content))
	if err != nil || out.MediaID != "media-1" || len(core.puts) != 1 || !bytes.Equal(core.puts[0], content) {
		t.Fatalf("upload: %+v %v", out, err)
	}
	for _, a := range core.authSeen {
		if a != wfAuthority {
			t.Fatalf("Core saw the authority %+v", a)
		}
	}
}

func TestWorkFilesCutDownloadIsAnError(t *testing.T) {
	content := bytes.Repeat([]byte("x"), 100000)
	core := &wfCore{t: t, content: content, cutAt: 40000}
	var got bytes.Buffer
	if _, err := newWorkFiles(t, core).Download(context.Background(), wfFile, &got, int64(len(content))); err == nil {
		t.Fatalf("a cut download ended without an error after %d bytes", got.Len())
	}
}

func TestWorkFilesRefusalsKeepTheirCodes(t *testing.T) {
	content := []byte("bytes")
	core := &wfCore{t: t, content: content, notYet: 1}
	c := newWorkFiles(t, core)
	if _, err := c.Upload(context.Background(), wfFile, bytes.NewReader(content), int64(len(content)), digest(content)); wire.CodeOf(err) != workfilesv1.CodeNotYet {
		t.Fatalf("not yet: %v", err)
	}
	// A body that is not the digest the call declared is the server's mismatch.
	if _, err := c.Upload(context.Background(), wfFile, bytes.NewReader([]byte("bytes!")), 6, digest(content)); wire.CodeOf(err) != workfilesv1.CodeMismatch {
		t.Fatalf("mismatch: %v", err)
	}
	if _, err := c.Download(context.Background(), "00000000-0000-4000-8000-0000000000f9", io.Discard, 10); wire.CodeOf(err) != wire.CodeNotFound {
		t.Fatalf("unknown file: %v", err)
	}
}

func TestWorkFilesRefuseBadInputsBeforeAnyRequest(t *testing.T) {
	c := newWorkFiles(t, &wfCore{t: t})
	ctx := context.Background()
	if _, err := c.Download(ctx, "../etc/passwd", io.Discard, 10); err == nil {
		t.Error("a path as an id")
	}
	if _, err := c.Upload(ctx, wfFile, bytes.NewReader(nil), 0, digest(nil)); err == nil {
		t.Error("an empty upload")
	}
	if _, err := c.Upload(ctx, wfFile, bytes.NewReader([]byte("x")), 1, "nothex"); err == nil {
		t.Error("a malformed sha256")
	}
	if _, err := c.Upload(ctx, wfFile, bytes.NewReader([]byte("x")), 26<<20, digest([]byte("x"))); err == nil {
		t.Error("an upload over the limit")
	}
	if _, err := hostclient.NewWorkFiles("", wfHost, nil, nil); err == nil {
		t.Error("a client without its parts")
	}
}

// TestConfirmTellsTheOutcomeInTheSignedQuery: the confirmation is a POST of the host route of the file with no body, the outcome and the
// reason in the query the proof signs; a bare 404 of a peer that does not serve it is "not supported", and a wrong file in the answer is a
// mismatch.
func TestConfirmTellsTheOutcomeInTheSignedQuery(t *testing.T) {
	hostKey := bytes.Repeat([]byte{1}, 32)
	verifier, err := serviceauth.NewMachineVerifier(serviceauth.AudienceOrchestrator, serviceauth.MachinePeer{Issuer: serviceauth.HostIssuer(wfHost), Key: hostKey})
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	answerFile := wfFile
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || len(body) != 0 || r.PathValue("id") != wfFile || r.PathValue("host") != wfHost {
			t.Errorf("call %s %s with %d bytes", r.Method, r.URL.Path, len(body))
		}
		seen = append(seen, r.URL.Query().Get(workfilesv1.QueryOutcome)+"|"+r.URL.Query().Get(workfilesv1.QueryReason))
		machinehttp.WriteJSON(w, http.StatusOK, workfilesv1.ConfirmResponse{Header: wire.V1(), FileID: answerFile, State: "delivered", Applied: true})
	})
	mux := http.NewServeMux()
	mux.Handle("POST /internal/v1/hosts/{host}/work:files/{id}", verifier.VerifyStreamHTTP(workfilesv1.RouteClass, serve, serviceauth.HostIssuer(wfHost)))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	signer, err := serviceauth.NewMachineSigner(hostKey, serviceauth.HostIssuer(wfHost), serviceauth.AudienceOrchestrator)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := machinehttp.NewStreamClient(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c, err := hostclient.NewWorkFiles(srv.URL, wfHost, stream, signer)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if out, err := c.Confirm(ctx, wfFile, true, ""); err != nil || out.State != "delivered" || !out.Applied {
		t.Fatalf("delivered: %+v %v", out, err)
	}
	if _, err := c.Confirm(ctx, wfFile, false, "store_full"); err != nil {
		t.Fatalf("failed: %v", err)
	}
	if want := []string{"delivered|", "failed|store_full"}; !slices.Equal(seen, want) {
		t.Fatalf("core saw %v, want %v", seen, want)
	}
	answerFile = "00000000-0000-0000-0000-00000000f099"
	if _, err := c.Confirm(ctx, wfFile, true, ""); !errors.Is(err, hostclient.ErrWorkFileMismatch) {
		t.Fatalf("an answer about another file: %v", err)
	}
	if _, err := c.Confirm(ctx, "../etc/passwd", true, ""); err == nil {
		t.Fatal("a path as an id")
	}
	old := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(old.Close)
	oldClient, err := hostclient.NewWorkFiles(old.URL, wfHost, stream, signer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oldClient.Confirm(ctx, wfFile, true, ""); !errors.Is(err, hostclient.ErrWorkFilesUnsupported) {
		t.Fatalf("a peer without the route: %v", err)
	}
}

// TestFailOutboundTellsTheReportInTheSignedQuery: the report of an outbound file that cannot be uploaded is a POST with the failed outcome,
// the reason and the direction out in the signed query and the place of the kept copy in a header alone; a bare 404 and a refusal of state (a Core that predates it) are "not supported".
func TestFailOutboundTellsTheReportInTheSignedQuery(t *testing.T) {
	hostKey := bytes.Repeat([]byte{1}, 32)
	verifier, err := serviceauth.NewMachineVerifier(serviceauth.AudienceOrchestrator, serviceauth.MachinePeer{Issuer: serviceauth.HostIssuer(wfHost), Key: hostKey})
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	refuse := false
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		seen = append(seen, q.Get(workfilesv1.QueryOutcome)+"|"+q.Get(workfilesv1.QueryReason)+"|"+q.Get(workfilesv1.QueryDirection))
		// Access logs hold the address of a request: the place on the owner's computer is not in it (D-221 item 5).
		if kept, ok := workfilesv1.KeptPathOf(r.Header); strings.Contains(r.URL.String(), "breans") || !ok || kept != "" && kept != "/Users/o/.breans/helper-files/work-x/отчёт x.pdf" {
			t.Errorf("the place of the copy: %q %v, address %s", kept, ok, r.URL)
		}
		if refuse {
			machinehttp.WriteError(w, wire.NewError(wire.CodeInvalidState, ""))
			return
		}
		machinehttp.WriteJSON(w, http.StatusOK, workfilesv1.ConfirmResponse{Header: wire.V1(), FileID: wfFile, State: "failed", Applied: true})
	})
	mux := http.NewServeMux()
	mux.Handle("POST /internal/v1/hosts/{host}/work:files/{id}", verifier.VerifyStreamHTTP(workfilesv1.RouteClass, serve, serviceauth.HostIssuer(wfHost)))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	signer, err := serviceauth.NewMachineSigner(hostKey, serviceauth.HostIssuer(wfHost), serviceauth.AudienceOrchestrator)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := machinehttp.NewStreamClient(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c, err := hostclient.NewWorkFiles(srv.URL, wfHost, stream, signer)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := c.FailOutbound(context.Background(), wfFile, "unsupported_type", "/Users/o/.breans/helper-files/work-x/отчёт x.pdf"); err != nil || out.State != "failed" || !slices.Equal(seen, []string{"failed|unsupported_type|out"}) {
		t.Fatalf("the report: %+v %v, core saw %v", out, err, seen)
	}
	notSupported := func(err error) bool {
		var ns interface{ NotSupported() bool }
		return errors.As(err, &ns) && ns.NotSupported()
	}
	refuse = true
	if _, err := c.FailOutbound(context.Background(), wfFile, "conflict", ""); !notSupported(err) {
		t.Fatalf("a Core that predates the report: %v", err)
	}
	old := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(old.Close)
	oldClient, err := hostclient.NewWorkFiles(old.URL, wfHost, stream, signer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := oldClient.FailOutbound(context.Background(), wfFile, "conflict", ""); !notSupported(err) || !errors.Is(err, hostclient.ErrWorkFilesUnsupported) {
		t.Fatalf("an Orchestrator without the route: %v", err)
	}
}
