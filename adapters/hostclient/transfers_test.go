package hostclient_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/transferv1"
)

const (
	testTransferID = "6f1c9d2e-3b4a-4c5d-8e9f-0a1b2c3d4e5f"
	testCommandID  = "7a8b9c0d-1e2f-4a3b-9c8d-7e6f5a4b3c2d"
	testItemRef    = "binding-1"
)

// archiveHost stands in for the Orchestrator's archive routes. It verifies every request with the real
// serviceauth.TransferVerifier, keeps the claims and the uploaded bytes, and serves payload to downloads.
type archiveHost struct {
	verifier *serviceauth.TransferVerifier
	payload  []byte

	mu       sync.Mutex
	uploaded []byte
	claims   []transferv1.Claims
}

// ServeHTTP routes the two archive routes of one item.
func (h *archiveHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+transferv1.ItemPathPrefix+"{id}/items/{item}", h.upload)
	mux.HandleFunc("GET "+transferv1.ItemPathPrefix+"{id}/items/{item}", h.download)
	mux.ServeHTTP(w, r)
}

// upload verifies the proof, reads the whole archive and answers with the size and digest it holds.
func (h *archiveHost) upload(w http.ResponseWriter, r *http.Request) {
	id, item := r.PathValue("id"), strings.TrimSuffix(r.PathValue("item"), transferv1.UploadSuffix)
	proof, err := h.verifier.Verify(r.Context(), r, id, item)
	if err != nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	body, err := io.ReadAll(r.Body)
	sum := sha256.Sum256(body)
	if err != nil || int64(len(body)) != proof.Claims.Size || hex.EncodeToString(sum[:]) != proof.Claims.SHA256 {
		http.Error(w, "archive does not match its claims", http.StatusBadRequest)
		return
	}
	h.mu.Lock()
	h.uploaded = body
	h.claims = append(h.claims, proof.Claims)
	h.mu.Unlock()
	machinehttp.WriteJSON(w, http.StatusOK, map[string]any{"v": wire.V1().V, "size": proof.Claims.Size, "sha256": proof.Claims.SHA256})
}

// download verifies the proof and serves the payload, which must be the declared archive.
func (h *archiveHost) download(w http.ResponseWriter, r *http.Request) {
	id, item := r.PathValue("id"), strings.TrimSuffix(r.PathValue("item"), transferv1.DownloadSuffix)
	proof, err := h.verifier.Verify(r.Context(), r, id, item)
	if err != nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	if int64(len(h.payload)) != proof.Claims.Size {
		http.Error(w, "no such archive", http.StatusNotFound)
		return
	}
	h.mu.Lock()
	h.claims = append(h.claims, proof.Claims)
	h.mu.Unlock()
	w.Header().Set("Content-Length", strconv.Itoa(len(h.payload)))
	_, _ = w.Write(h.payload)
}

// archiveFixture is one Orchestrator stand-in with the archive client of one host signer.
type archiveFixture struct {
	srv    *httptest.Server
	host   *archiveHost
	client *hostclient.Archives
	itemID string
}

// newArchiveFixture builds the fixture with the main host's HMAC family (shared=false) or a shared host's
// Ed25519 family (shared=true), both known to the verifier. The archive served to downloads is payload.
func newArchiveFixture(t *testing.T, shared bool, payload []byte) archiveFixture {
	t.Helper()
	var (
		verifier *serviceauth.TransferVerifier
		signer   hostclient.TransferSigner
	)
	if shared {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		reader := func(_ context.Context, host string) (serviceauth.KeyPeer, bool, error) {
			if host != "sh1" {
				return serviceauth.KeyPeer{}, false, nil
			}
			return serviceauth.KeyPeer{PublicKey: pub, Generation: 2, State: "active"}, true, nil
		}
		v, err := serviceauth.NewTransferVerifier(nil, reader)
		if err != nil {
			t.Fatal(err)
		}
		verifier = v
		s, err := serviceauth.NewSharedSigner(priv, "sh1", 2)
		if err != nil {
			t.Fatal(err)
		}
		signer = s
	} else {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			t.Fatal(err)
		}
		peers, err := serviceauth.NewMachineVerifier(serviceauth.AudienceOrchestrator, serviceauth.MachinePeer{Issuer: serviceauth.HostIssuer("main"), Key: key})
		if err != nil {
			t.Fatal(err)
		}
		v, err := serviceauth.NewTransferVerifier(peers, nil)
		if err != nil {
			t.Fatal(err)
		}
		verifier = v
		s, err := serviceauth.NewMachineSigner(key, serviceauth.HostIssuer("main"), serviceauth.AudienceOrchestrator)
		if err != nil {
			t.Fatal(err)
		}
		signer = s
	}
	host := &archiveHost{verifier: verifier, payload: payload}
	srv := httptest.NewServer(host)
	t.Cleanup(srv.Close)
	stream, err := machinehttp.NewStreamClient(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	client, err := hostclient.NewArchives(srv.URL, stream, signer)
	if err != nil {
		t.Fatal(err)
	}
	return archiveFixture{srv: srv, host: host, client: client, itemID: transferv1.ItemID("binding", testItemRef)}
}

// randomBytes returns n random bytes.
func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// digestOf returns the lowercase hex SHA-256 of b.
func digestOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestUploadArchiveStreamsAVerifiedArchive(t *testing.T) {
	t.Parallel()
	archive := randomBytes(t, 5<<20)
	for _, shared := range []bool{false, true} {
		name := map[bool]string{false: "main host", true: "shared host"}[shared]
		t.Run(name, func(t *testing.T) {
			f := newArchiveFixture(t, shared, nil)
			file := filepath.Join(t.TempDir(), "item.tar")
			if err := os.WriteFile(file, archive, 0o600); err != nil {
				t.Fatal(err)
			}
			receipt, err := f.client.UploadArchive(context.Background(), testTransferID, f.itemID, testCommandID, 3, file)
			if err != nil {
				t.Fatalf("upload: %v", err)
			}
			want := hostclient.ArchiveReceipt{Size: int64(len(archive)), SHA256: digestOf(archive)}
			if receipt != want {
				t.Fatalf("receipt = %+v, want %+v", receipt, want)
			}
			f.host.mu.Lock()
			defer f.host.mu.Unlock()
			if !bytes.Equal(f.host.uploaded, archive) {
				t.Fatalf("the Orchestrator holds %d bytes, not the archive", len(f.host.uploaded))
			}
			if len(f.host.claims) != 1 {
				t.Fatalf("the Orchestrator verified %d requests, want 1", len(f.host.claims))
			}
			got := f.host.claims[0]
			if got.TransferID != testTransferID || got.ItemID != f.itemID || got.CommandID != testCommandID || got.Fence != 3 || got.SHA256 != want.SHA256 || got.Size != want.Size {
				t.Fatalf("signed claims = %+v", got)
			}
		})
	}
}

func TestUploadArchiveRefusesUnprovedAndMalformedRequests(t *testing.T) {
	t.Parallel()
	t.Run("a proof from another key is refused", func(t *testing.T) {
		f := newArchiveFixture(t, false, nil)
		other := make([]byte, 32)
		other[0] = 1
		wrong, err := serviceauth.NewMachineSigner(other, serviceauth.HostIssuer("main"), serviceauth.AudienceOrchestrator)
		if err != nil {
			t.Fatal(err)
		}
		client, err := hostclient.NewArchives(f.srv.URL, mustStream(t), wrong)
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "item.tar")
		if err := os.WriteFile(file, []byte("archive"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := client.UploadArchive(context.Background(), testTransferID, f.itemID, testCommandID, 1, file); err == nil {
			t.Fatal("an upload with another key must fail")
		}
	})
	t.Run("malformed identifiers and paths never reach the server", func(t *testing.T) {
		f := newArchiveFixture(t, false, nil)
		dir := t.TempDir()
		file := filepath.Join(dir, "item.tar")
		if err := os.WriteFile(file, []byte("archive"), 0o600); err != nil {
			t.Fatal(err)
		}
		cases := map[string]func() error{
			"transfer id not a uuid": func() error {
				_, err := f.client.UploadArchive(context.Background(), "../x", f.itemID, testCommandID, 1, file)
				return err
			},
			"item id not a digest": func() error {
				_, err := f.client.UploadArchive(context.Background(), testTransferID, "abc", testCommandID, 1, file)
				return err
			},
			"fence below one": func() error {
				_, err := f.client.UploadArchive(context.Background(), testTransferID, f.itemID, testCommandID, 0, file)
				return err
			},
			"relative path": func() error {
				_, err := f.client.UploadArchive(context.Background(), testTransferID, f.itemID, testCommandID, 1, "item.tar")
				return err
			},
			"a folder instead of a file": func() error {
				_, err := f.client.UploadArchive(context.Background(), testTransferID, f.itemID, testCommandID, 1, dir)
				return err
			},
		}
		for name, run := range cases {
			if err := run(); err == nil {
				t.Fatalf("%s must be refused", name)
			}
		}
		f.host.mu.Lock()
		defer f.host.mu.Unlock()
		if len(f.host.claims) != 0 {
			t.Fatalf("%d malformed requests reached the Orchestrator", len(f.host.claims))
		}
	})
}

// mustStream builds the streaming transport of the tests.
func mustStream(t *testing.T) hostclient.ArchiveTransport {
	t.Helper()
	stream, err := machinehttp.NewStreamClient(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func TestDownloadArchivePlacesOnlyAVerifiedArchive(t *testing.T) {
	t.Parallel()
	archive := randomBytes(t, 2<<20)
	sum := digestOf(archive)
	for _, shared := range []bool{false, true} {
		name := map[bool]string{false: "main host", true: "shared host"}[shared]
		t.Run(name, func(t *testing.T) {
			f := newArchiveFixture(t, shared, archive)
			dest := filepath.Join(t.TempDir(), "item.tar")
			if err := os.WriteFile(dest+".partial", []byte("stale"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := f.client.DownloadArchive(context.Background(), testTransferID, f.itemID, testCommandID, 4, sum, int64(len(archive)), dest); err != nil {
				t.Fatalf("download: %v", err)
			}
			got, err := os.ReadFile(dest)
			if err != nil || !bytes.Equal(got, archive) {
				t.Fatalf("destination holds %d bytes, err %v; want the archive", len(got), err)
			}
			info, err := os.Stat(dest)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Fatalf("archive mode = %o, want 600", info.Mode().Perm())
			}
			if _, err := os.Stat(dest + ".partial"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("partial file left behind: %v", err)
			}
		})
	}
}

func TestDownloadArchiveKeepsDestinationWhenTheArchiveIsNotWhatWasDeclared(t *testing.T) {
	t.Parallel()
	archive := randomBytes(t, 1<<20)
	sum := digestOf(archive)
	cases := map[string]struct {
		digest string
		size   int64
	}{
		"digest differs": {digest: digestOf([]byte("other")), size: int64(len(archive))},
		"size differs":   {digest: sum, size: int64(len(archive)) + 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newArchiveFixture(t, false, archive)
			dest := filepath.Join(t.TempDir(), "item.tar")
			if err := os.WriteFile(dest, []byte("verified before"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := f.client.DownloadArchive(context.Background(), testTransferID, f.itemID, testCommandID, 4, c.digest, c.size, dest); err == nil {
				t.Fatal("a download that does not match its declaration must fail")
			}
			got, err := os.ReadFile(dest)
			if err != nil || string(got) != "verified before" {
				t.Fatalf("destination changed to %q, err %v", got, err)
			}
			if _, err := os.Stat(dest + ".partial"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("partial file left behind: %v", err)
			}
		})
	}
}

func TestDownloadArchiveRejectsRelativeDestination(t *testing.T) {
	t.Parallel()
	f := newArchiveFixture(t, false, nil)
	if err := f.client.DownloadArchive(context.Background(), testTransferID, f.itemID, testCommandID, 1, digestOf([]byte("x")), 1, "item.tar"); err == nil {
		t.Fatal("a relative destination must be refused")
	}
}
