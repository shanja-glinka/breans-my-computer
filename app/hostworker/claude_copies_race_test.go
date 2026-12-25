package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// gateSync is a launcher whose write into the folder block is held until released: a write that is
// "in flight". It records every write.
type gateSync struct {
	mu      sync.Mutex
	block   string        // cli folder whose write waits
	entered chan struct{} // closed when the blocked write has started
	release chan struct{}
	calls   []string // cli|oauth
	busy    bool
}

func newGateSync(block string) *gateSync {
	return &gateSync{block: block, entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *gateSync) CredentialSync(_ context.Context, _, cli, _ string, oauth []byte) error {
	g.mu.Lock()
	if g.busy {
		g.mu.Unlock()
		return busyErr{}
	}
	hold := cli == g.block
	g.mu.Unlock()
	if hold {
		select {
		case <-g.entered:
		default:
			close(g.entered)
		}
		<-g.release
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, cli+"|"+string(oauth))
	return nil
}

func (g *gateSync) writesTo(cli string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, c := range g.calls {
		if strings.HasPrefix(c, cli+"|") {
			out = append(out, c)
		}
	}
	return out
}

func testCopies(login *memLogin, syncer CredentialSyncer) *ClaudeCopies {
	return &ClaudeCopies{Sync: syncer, Login: login, Now: func() time.Time { return time.UnixMilli(clock) }}
}

// loginWithExpiry is a host login whose access token expires at the given millisecond.
func loginWithExpiry(t *testing.T, expiresAtMs int64) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"claudeAiOauth": map[string]any{"accessToken": "acc", "refreshToken": "ref", "expiresAt": expiresAtMs}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

const (
	cliA = "/s/a/home/.claude"
	cliB = "/s/b/home/.claude"
)

// finishes reports whether f returned within the wait.
func finishes(f func(), wait time.Duration) bool {
	done := make(chan struct{})
	go func() { f(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(wait):
		return false
	}
}

// B2b-2 fix round 1, finding 4: a reconcile selects the folders, then writes them one by one. A
// session that stops and starts again on the same CLI path in between is seeded with the current
// login, and the entry of the stopped session must not write over it.
func TestClaudeCopiesRewriteSkipsAFolderRestartedAfterSelection(t *testing.T) {
	t.Parallel()
	login := &memLogin{file: loginFile(t, 600)}
	syncer := newGateSync(cliA)
	copies := testCopies(login, syncer)
	ctx := context.Background()
	// Both sessions are adopted, not seeded: nothing is written until the reconcile.
	copies.Adopt("p", "/s/a", cliA)
	untrackB := copies.Adopt("p", "/s/b", cliB)
	rewritten := make(chan struct{})
	go func() { copies.Rewrite(ctx, "p"); close(rewritten) }()
	<-syncer.entered // the write of folder A is in flight; folder B is selected, not yet written
	// The session of B stops and starts again on the same path with a new login in the host folder.
	untrackB()
	login.mu.Lock()
	login.file = append([]byte(nil), loginFile(t, 700)...)
	login.mu.Unlock()
	if _, err := copies.Seed(ctx, "p", "/s/b", cliB, 10*time.Minute, true); err != nil {
		t.Fatal(err)
	}
	close(syncer.release)
	<-rewritten
	if got := syncer.writesTo(cliB); len(got) != 1 {
		t.Fatalf("folder B is written by its new seed only, not again by the entry of the stopped session: %v", got)
	}
}

// Unregistering waits for a write of the folder that is in flight, so the path can be reused at once.
func TestClaudeCopiesUntrackWaitsForAWriteInFlight(t *testing.T) {
	t.Parallel()
	login := &memLogin{file: loginFile(t, 600)}
	syncer := newGateSync(cliA)
	copies := testCopies(login, syncer)
	untrack := copies.Adopt("p", "/s/a", cliA)
	rewritten := make(chan struct{})
	go func() { copies.Rewrite(context.Background(), "p"); close(rewritten) }()
	<-syncer.entered
	if finishes(untrack, 100*time.Millisecond) {
		t.Fatal("unregistering must wait for the write in flight")
	}
	close(syncer.release)
	<-rewritten
	if !finishes(untrack, 5*time.Second) {
		t.Fatal("unregistering returns once the write ended")
	}
	if copies.Live("p") != 0 {
		t.Fatal("the folder stays registered")
	}
}

// A login activated between the selection of the folders and their write: Retire marks every folder
// of the principal and returns only when the write in flight has ended; the folders not yet written
// are not written afterwards.
func TestClaudeCopiesRetireBetweenSelectionAndWrite(t *testing.T) {
	t.Parallel()
	login := &memLogin{file: loginFile(t, 600)}
	syncer := newGateSync(cliA)
	copies := testCopies(login, syncer)
	copies.Adopt("p", "/s/a", cliA)
	copies.Adopt("p", "/s/b", cliB)
	rewritten := make(chan struct{})
	go func() { copies.Rewrite(context.Background(), "p"); close(rewritten) }()
	<-syncer.entered
	retired := make(chan int, 1)
	go func() { retired <- copies.Retire(context.Background(), "p") }()
	select {
	case <-retired:
		t.Fatal("Retire must wait for the write in flight")
	case <-time.After(100 * time.Millisecond):
	}
	close(syncer.release)
	if n := <-retired; n != 2 {
		t.Fatalf("retired %d folders, want 2", n)
	}
	<-rewritten
	if got := syncer.writesTo(cliB); len(got) != 0 {
		t.Fatalf("a retired folder was written after the selection: %v", got)
	}
}

// While an activation freezes the principal no copy is written (neither a folder of the old login
// nor a new one), and thawing writes again; a freeze waits for the write in flight.
func TestClaudeCopiesFreezeStopsWritesDuringAnActivation(t *testing.T) {
	t.Parallel()
	login := &memLogin{file: loginFile(t, 600)}
	syncer := &fakeSync{}
	copies := testCopies(login, syncer)
	copies.Adopt("p", "/s/a", cliA)
	thaw := copies.Freeze("p")
	copies.Rewrite(context.Background(), "p")
	if len(syncer.calls) != 0 {
		t.Fatalf("a frozen principal is written: %v", syncer.calls)
	}
	other := copies.Freeze("p") // freezes nest
	thaw()
	copies.Rewrite(context.Background(), "p")
	if len(syncer.calls) != 0 {
		t.Fatal("one freeze lifted, the other still holds")
	}
	other()
	copies.Rewrite(context.Background(), "p")
	if len(syncer.calls) != 1 {
		t.Fatalf("thawed: %v", syncer.calls)
	}
}

// diskSync is a launcher with a disk: each folder holds the last oauth written to it.
type diskSync struct {
	mu   sync.Mutex
	disk map[string]string
}

func (d *diskSync) CredentialSync(_ context.Context, _, cli, _ string, oauth []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.disk[cli] = string(oauth)
	return nil
}

// B2b-2 fix round 1, finding 5: the reconcile is authoritative. A copy that the session deleted or
// changed is written back by the next tick, though the host's login did not change.
func TestClaudeCopiesRewriteRepairsACopyTheSessionChanged(t *testing.T) {
	t.Parallel()
	login := &memLogin{file: loginFile(t, 600)}
	disk := &diskSync{disk: map[string]string{}}
	copies := testCopies(login, disk)
	if _, err := copies.Seed(context.Background(), "p", "/s/a", cliA, 10*time.Minute, true); err != nil {
		t.Fatal(err)
	}
	want := disk.disk[cliA]
	disk.mu.Lock()
	delete(disk.disk, cliA) // the session removed claudeAiOauth
	disk.mu.Unlock()
	copies.Rewrite(context.Background(), "p")
	if disk.disk[cliA] != want || want == "" {
		t.Fatalf("the deleted copy is not repaired: %q", disk.disk[cliA])
	}
	disk.mu.Lock()
	disk.disk[cliA] = `{"claudeAiOauth":{"accessToken":"changed"}}`
	disk.mu.Unlock()
	copies.Rewrite(context.Background(), "p")
	if disk.disk[cliA] != want {
		t.Fatalf("the changed copy is not repaired: %q", disk.disk[cliA])
	}
}

// countingPoster answers the first request with a short-lived token and every later one with 502.
type countingPoster struct {
	calls  atomic.Int32
	onFail func()
}

func (p *countingPoster) PostToken(context.Context, []byte) (status int, response []byte, err error) {
	if p.calls.Add(1) == 1 {
		return 200, []byte(`{"access_token":"acc-new","expires_in":60}`), nil
	}
	if p.onFail != nil {
		p.onFail()
	}
	return 502, nil, nil
}

// B2b-2 fix round 1, finding 6: the copies are reconciled on every tick, independently of the HTTP
// refresh schedule. A refresh that succeeded while the copy's lock was busy, followed by a 5xx and
// the pause after it, still gets its copy written by a later tick.
func TestClaudeRunReconcilesCopiesWhileTheRefreshIsBackedOff(t *testing.T) {
	t.Parallel()
	login := &memLogin{file: loginFile(t, 5)}
	syncer := &gateSync{busy: true, block: "none"}
	copies := testCopies(login, syncer)
	copies.Adopt("p", "/s/a", cliA)
	poster := &countingPoster{onFail: func() {
		// The second request (the 5xx) frees the copy's lock: only a reconcile can write it now.
		syncer.mu.Lock()
		syncer.busy = false
		syncer.mu.Unlock()
	}}
	r := newRefresher(login, poster)
	r.Copies = copies
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx, []string{"p"}, 5*time.Millisecond); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(syncer.writesTo(cliA)) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	if len(syncer.writesTo(cliA)) == 0 {
		t.Fatalf("the copy was never written (refresh requests: %d)", poster.calls.Load())
	}
	if n := poster.calls.Load(); n != 2 {
		t.Fatalf("the refresh must be paused after the 5xx, not repeated: %d requests", n)
	}
}

// B2b-2 fix round 1, finding 11: the margin of a session seed is counted once. At the session
// margin (the CLI's self-refresh window and one refresher tick) a token is accepted, one second
// less is refused; a turn adds the CLI's window to its timeout.
func TestClaudeSeedMarginIsCountedOnce(t *testing.T) {
	t.Parallel()
	if claudeSessionMargin != 10*time.Minute {
		t.Fatalf("session margin %v", claudeSessionMargin)
	}
	seed := func(lasts, margin time.Duration) error {
		login := &memLogin{file: loginFile(t, 0)}
		raw := loginWithExpiry(t, clock+lasts.Milliseconds())
		login.file = raw
		_, err := testCopies(login, &fakeSync{}).Seed(context.Background(), "p", "/s/a", cliA, margin, true)
		return err
	}
	if err := seed(claudeSessionMargin, claudeSessionMargin); err != nil {
		t.Fatalf("a token that lives exactly the margin is accepted: %v", err)
	}
	if err := seed(claudeSessionMargin-time.Second, claudeSessionMargin); !errors.Is(err, ErrClaudeTokenShort) {
		t.Fatalf("a token a second short of the margin is refused: %v", err)
	}
	turn := 20 * time.Minute
	if err := seed(turn+ClaudeSelfRefreshWindow, turn+ClaudeSelfRefreshWindow); err != nil {
		t.Fatalf("a turn needs its timeout plus the CLI's window: %v", err)
	}
	if err := seed(turn+ClaudeSelfRefreshWindow-time.Second, turn+ClaudeSelfRefreshWindow); !errors.Is(err, ErrClaudeTokenShort) {
		t.Fatalf("a second short for a turn: %v", err)
	}
}

// gateLogin holds the first read of the host login until released: a seed that has read the login
// and not yet written it.
type gateLogin struct {
	*memLogin
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (g *gateLogin) ClaudeHostCredential(ctx context.Context, principal string) ([]byte, error) {
	raw, err := g.memLogin.ClaudeHostCredential(ctx, principal)
	g.once.Do(func() {
		close(g.entered)
		<-g.release
	})
	return raw, err
}

// B2b-2 fix round 2, finding 2: a seed reads login A, and an activation of the principal (Freeze,
// replace by B, Retire, thaw) runs in that gap. The folder is registered before the login is read,
// so the activation waits for the seed's write (it cannot finish before) and then retires the
// folder: the next reconcile does not switch the running session from A to B. With the old order
// (read, register, write) the activation found no folder to retire and finished first.
func TestClaudeSeedIsInsideTheActivationBoundary(t *testing.T) {
	t.Parallel()
	a, b := loginFile(t, 600), loginFile(t, 700)
	login := &gateLogin{memLogin: &memLogin{file: a}, entered: make(chan struct{}), release: make(chan struct{})}
	disk := &diskSync{disk: map[string]string{}}
	copies := testCopies(login.memLogin, disk)
	copies.Login = login
	ctx := context.Background()
	seeded := make(chan error, 1)
	go func() { _, err := copies.Seed(ctx, "p", "/s/a", cliA, 10*time.Minute, true); seeded <- err }()
	<-login.entered // login A is read; the seed has not written it yet
	var retired int
	activated := make(chan struct{})
	go func() {
		defer close(activated)
		thaw := copies.Freeze("p")
		defer thaw()
		login.mu.Lock()
		login.file = append([]byte(nil), b...)
		login.mu.Unlock()
		retired = copies.Retire(ctx, "p")
	}()
	// The activation must not get past the seed's write (with the old order it finished here).
	select {
	case <-activated:
	case <-time.After(150 * time.Millisecond):
	}
	close(login.release)
	if err := <-seeded; err != nil {
		t.Fatal(err)
	}
	<-activated
	if retired != 1 {
		t.Fatalf("the activation must retire the folder the seed registered: %d", retired)
	}
	want := disk.disk[cliA]
	copies.Rewrite(ctx, "p")
	if got := disk.disk[cliA]; got != want || !strings.Contains(got, `"expiresAt":`+jsonMillis(t, a)) {
		t.Fatalf("the running session must stay on login A: %q", got)
	}
}

// jsonMillis is the expiresAt of a test login file, as it is written in a copy.
func jsonMillis(t *testing.T, raw []byte) string {
	t.Helper()
	var f struct {
		OAuth struct {
			At json.Number `json:"expiresAt"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f.OAuth.At.String()
}

// A tracked seed that meets an activation in progress is refused with a retryable reason and
// leaves nothing behind; the start a moment later takes the login the activation wrote.
func TestClaudeSeedIsRefusedWhileTheLoginIsBeingReplaced(t *testing.T) {
	t.Parallel()
	login := &memLogin{file: loginFile(t, 600)}
	disk := &diskSync{disk: map[string]string{}}
	copies := testCopies(login, disk)
	ctx := context.Background()
	thaw := copies.Freeze("p")
	_, err := copies.Seed(ctx, "p", "/s/a", cliA, 10*time.Minute, true)
	if !errors.Is(err, ErrClaudeLoginChanging) || claudeSeedRefusal(err) != "credential_login_changing" {
		t.Fatalf("the seed must be refused while the login is replaced: %v", err)
	}
	if copies.Live("p") != 0 || len(disk.disk) != 0 {
		t.Fatalf("a refused seed leaves no entry and no copy: live %d, disk %v", copies.Live("p"), disk.disk)
	}
	thaw()
	if _, err := copies.Seed(ctx, "p", "/s/a", cliA, 10*time.Minute, true); err != nil || copies.Live("p") != 1 {
		t.Fatalf("the start after the activation seeds: %v (live %d)", err, copies.Live("p"))
	}
}
