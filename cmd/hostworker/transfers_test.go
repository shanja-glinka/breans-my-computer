package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/machinehttp"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/transferv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/agentlauncher"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/transferjournal"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// transferTestLauncher is a launcher that is never run: the wiring only stores its configuration.
func transferTestLauncher(t *testing.T) *agentlauncher.Launcher {
	t.Helper()
	return agentlauncher.New(agentlauncher.Config{Sudo: "/usr/bin/sudo", Launcher: "/usr/local/lib/threads-agent/launch", Sessions: t.TempDir()})
}

// transferTestMainSigner is the enrolled signer of a main host.
func transferTestMainSigner(t *testing.T) *serviceauth.MachineSigner {
	t.Helper()
	signer, err := serviceauth.NewMachineSigner([]byte("test-orchestrator-key-0123456789abcdef"), serviceauth.HostIssuer("host-1"), serviceauth.AudienceOrchestrator)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestPersonalHostHasNoTransferHandler(t *testing.T) {
	t.Parallel()
	cfg := config.HostWorkerConfig{HostID: "host-1", OrchURL: "https://orch.example.test", PersonalKeyRoot: t.TempDir()}
	worker, err := newTransferWorker(cfg, t.TempDir(), transferTestMainSigner(t), transferTestLauncher(t))
	if err != nil || worker != nil {
		t.Fatalf("personal host: worker = %v, err = %v; want no handler", worker, err)
	}
}

func TestHostWithoutLauncherOrOnFakeHasNoTransferHandler(t *testing.T) {
	t.Parallel()
	signer := transferTestMainSigner(t)
	cases := []struct {
		name     string
		cfg      config.HostWorkerConfig
		launcher *agentlauncher.Launcher
	}{
		{"no launcher", config.HostWorkerConfig{HostID: "host-1", OrchURL: "https://orch.example.test"}, nil},
		{"fake host", config.HostWorkerConfig{HostID: "host-1", OrchURL: "https://orch.example.test", Fake: true}, transferTestLauncher(t)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			worker, err := newTransferWorker(tc.cfg, t.TempDir(), signer, tc.launcher)
			if err != nil || worker != nil {
				t.Fatalf("worker = %v, err = %v; want no handler", worker, err)
			}
		})
	}
}

func TestMainHostBuildsHandlerThatAnnouncesOnlyInProductionLayout(t *testing.T) {
	t.Parallel()
	cfg := config.HostWorkerConfig{HostID: "host-1", OrchURL: "https://orch.example.test"}
	worker, err := newTransferWorker(cfg, t.TempDir(), transferTestMainSigner(t), transferTestLauncher(t))
	if err != nil || worker == nil {
		t.Fatalf("main host: worker = %v, err = %v; want a handler", worker, err)
	}
	// A state root other than the production one is never ready, and the probe of the launcher is not run for it.
	if worker.Ready(context.Background()) {
		t.Fatal("a non-production layout announced worker transfers")
	}
}

func TestSharedHostBuildsHandlerWithSharedSigner(t *testing.T) {
	t.Parallel()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := serviceauth.NewSharedSigner(key, "host-2", 1)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.HostWorkerConfig{HostID: "host-2", OrchURL: "https://orch.example.test", SharedKeyRoot: t.TempDir()}
	worker, err := newTransferWorker(cfg, t.TempDir(), signer, transferTestLauncher(t))
	if err != nil || worker == nil {
		t.Fatalf("shared host: worker = %v, err = %v; want a handler", worker, err)
	}
}

// The launcher's busy refusal reaches the handler as its own kind, so a removal can wait for it and an import can keep its
// outcome unknown; a refusal and a cut-off verb keep their kinds, and any other failure stays generic.
func TestLauncherErrorsKeepTheirKinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   error
		want error
	}{
		{"busy", agentlauncher.ErrTransferBusy, hostworker.ErrLauncherBusy},
		{"refused", agentlauncher.ErrTransferRefused, hostworker.ErrLauncherRefused},
		{"not run", agentlauncher.ErrTransferNotRun, hostworker.ErrLauncherNotRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := launcherError(tc.in)
			if !errors.Is(got, tc.want) {
				t.Fatalf("launcherError(%v) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
	if got := launcherError(errors.New("other")); errors.Is(got, hostworker.ErrLauncherBusy) || errors.Is(got, hostworker.ErrLauncherRefused) || errors.Is(got, hostworker.ErrLauncherNotRun) {
		t.Fatalf("an unknown failure = %v, want a generic error", got)
	}
}

// copyProofOrchestrator stands in for the Orchestrator's download route of an archive. It verifies the proof of each
// request with the real verifier, then serves the archive only when the claims name it: a declared size of at least one
// byte, the archive's size and its digest. Anything else is refused, and the refusal is a failure of the test's host.
type copyProofOrchestrator struct {
	verifier *serviceauth.TransferVerifier
	payload  []byte

	mu        sync.Mutex
	downloads []int64
}

// ServeHTTP routes the download of one item.
func (o *copyProofOrchestrator) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+transferv1.ItemPathPrefix+"{id}/items/{item}", o.download)
	mux.ServeHTTP(w, r)
}

// download serves the archive to a verified request whose claims name it, and records the size it declared.
func (o *copyProofOrchestrator) download(w http.ResponseWriter, r *http.Request) {
	id, item := r.PathValue("id"), strings.TrimSuffix(r.PathValue("item"), transferv1.DownloadSuffix)
	proof, err := o.verifier.Verify(r.Context(), r, id, item)
	if err != nil {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	sum := sha256.Sum256(o.payload)
	if proof.Claims.Size < 1 || proof.Claims.Size != int64(len(o.payload)) || proof.Claims.SHA256 != hex.EncodeToString(sum[:]) {
		http.Error(w, "claims do not name the archive", http.StatusConflict)
		return
	}
	o.mu.Lock()
	o.downloads = append(o.downloads, proof.Claims.Size)
	o.mu.Unlock()
	w.Header().Set("Content-Length", strconv.Itoa(len(o.payload)))
	_, _ = w.Write(o.payload)
}

// downloadCount returns how many downloads were served.
func (o *copyProofOrchestrator) downloadCount() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.downloads)
}

// copyProofLauncher is the launcher double of the copy-proof test. An import reads the archive it is given and reports
// its digest, as a launcher that placed it does, unless importErr is set; a removal is counted.
type copyProofLauncher struct {
	importErr error
	mu        sync.Mutex
	imports   int
	removes   int
}

// Export is never run by the copy-proof test.
func (l *copyProofLauncher) Export(context.Context, string, string, string, []string, int64) (hostworker.LauncherExport, error) {
	return hostworker.LauncherExport{}, errors.New("export is not part of the copy-proof test")
}

// Import places the archive in inFile, or fails with importErr.
func (l *copyProofLauncher) Import(_ context.Context, _, _, inFile string, _ int64) (hostworker.LauncherImport, error) {
	if l.importErr != nil {
		return hostworker.LauncherImport{}, l.importErr
	}
	raw, err := os.ReadFile(inFile)
	if err != nil {
		return hostworker.LauncherImport{}, err
	}
	sum := sha256.Sum256(raw)
	l.mu.Lock()
	l.imports++
	l.mu.Unlock()
	return hostworker.LauncherImport{SHA256: hex.EncodeToString(sum[:])}, nil
}

// Remove counts a removal of the item; nothing was there to take away from the test's point of view.
func (l *copyProofLauncher) Remove(context.Context, string, string) (hostworker.LauncherRemove, error) {
	l.mu.Lock()
	l.removes++
	l.mu.Unlock()
	return hostworker.LauncherRemove{}, nil
}

// SessionTransferContract answers the contract probe as a launcher that has the verbs.
func (l *copyProofLauncher) SessionTransferContract(context.Context) (bool, error) {
	return true, nil
}

// copyProofItem and copyProofArgs are the wire form of a transfer command for one item, as the Orchestrator sends it.
type copyProofItem struct {
	ItemID string `json:"itemId"`
	Kind   string `json:"kind"`
	Ref    string `json:"ref"`
	Fence  int64  `json:"fence"`
	Side   string `json:"side,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

type copyProofArgs struct {
	V          int             `json:"v"`
	TransferID string          `json:"transferId"`
	Items      []copyProofItem `json:"items"`
}

// runCopyProof sends one command to the worker and returns its single report.
func runCopyProof(t *testing.T, w *hostworker.TransferWorker, kind, transfer, id string, it copyProofItem) ports.HostCommandUpdate {
	t.Helper()
	args, err := json.Marshal(copyProofArgs{V: wire.Version, TransferID: transfer, Items: []copyProofItem{it}})
	if err != nil {
		t.Fatal(err)
	}
	var got []ports.HostCommandUpdate
	w.Handle(context.Background(), ports.HostCommand{ID: id, Kind: kind, Args: args}, func(u ports.HostCommandUpdate) { got = append(got, u) })
	if len(got) != 1 {
		t.Fatalf("reports = %d, want 1", len(got))
	}
	return got[0]
}

// TestCopyProofThroughRealArchivesRemovesOnlyTheProvenCopy shows the cancel that follows a lost import receipt. The
// import was cut off, so the target's copy is unproven. The removal's command names the archive, and the host proves the
// copy through the real archive client against the Orchestrator stand-in, which enforces the claims: the copy is then
// removed. A removal whose command carries no size is refused before the host downloads anything.
func TestCopyProofThroughRealArchivesRemovesOnlyTheProvenCopy(t *testing.T) {
	t.Parallel()
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	peers, err := serviceauth.NewMachineVerifier(serviceauth.AudienceOrchestrator, serviceauth.MachinePeer{Issuer: serviceauth.HostIssuer("main"), Key: key})
	if err != nil {
		t.Fatal(err)
	}
	verifier, err := serviceauth.NewTransferVerifier(peers, nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := serviceauth.NewMachineSigner(key, serviceauth.HostIssuer("main"), serviceauth.AudienceOrchestrator)
	if err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 8192)
	if _, err := rand.Read(payload); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	digest, size := hex.EncodeToString(sum[:]), int64(len(payload))

	orchestrator := &copyProofOrchestrator{verifier: verifier, payload: payload}
	srv := httptest.NewServer(orchestrator)
	t.Cleanup(srv.Close)
	stream, err := machinehttp.NewStreamClient(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	archives, err := hostclient.NewArchives(srv.URL, stream, signer)
	if err != nil {
		t.Fatal(err)
	}

	state := t.TempDir()
	journal, err := transferjournal.Open(filepath.Join(state, "transfer", "journal"))
	if err != nil {
		t.Fatal(err)
	}
	launcher := &copyProofLauncher{importErr: hostworker.ErrLauncherNotRun}
	w, err := hostworker.NewTransferWorker(hostworker.TransferConfig{
		StateRoot: state,
		Layout:    true,
		Launcher:  launcher,
		Archives:  archiveStore{archives: archives},
		Ledger:    transferLedger{journal: journal},
		Contract:  launcher,
	})
	if err != nil {
		t.Fatal(err)
	}

	transfer := uuid.NewString()
	item := copyProofItem{ItemID: transferv1.ItemID("binding", "b-1"), Kind: "binding", Ref: "b-1", Fence: 1, SHA256: digest, Size: size}
	if imp := runCopyProof(t, w, hostworker.CommandTransferImport, transfer, uuid.NewString(), item); imp.State == ports.CommandCompleted {
		t.Fatal("an import the launcher never ran completed")
	}

	removal := copyProofItem{ItemID: item.ItemID, Kind: "binding", Ref: "b-1", Fence: 2, Side: "target", SHA256: digest}
	before := orchestrator.downloadCount()
	if rm := runCopyProof(t, w, hostworker.CommandTransferRemove, transfer, uuid.NewString(), removal); rm.State != ports.CommandFailed {
		t.Fatalf("copy removal without a size = %q, want failed", rm.State)
	}
	if n := orchestrator.downloadCount(); n != before {
		t.Fatalf("a copy removal without a size downloaded %d archives", n-before)
	}
	if launcher.removes != 0 {
		t.Fatalf("a copy removal without a size removed %d copies", launcher.removes)
	}

	launcher.importErr = nil
	removal.Size = size
	if rm := runCopyProof(t, w, hostworker.CommandTransferRemove, transfer, uuid.NewString(), removal); rm.State != ports.CommandCompleted {
		t.Fatalf("copy removal with the proof = %q (%s), want completed", rm.State, rm.Reason)
	}
	if n := orchestrator.downloadCount(); n != before+1 {
		t.Fatalf("copy removal with the proof downloaded %d archives, want 1", n-before)
	}
	if launcher.imports != 1 || launcher.removes != 1 {
		t.Fatalf("launcher imports %d and removes %d, want the proof to place the copy once and remove it once", launcher.imports, launcher.removes)
	}
}
