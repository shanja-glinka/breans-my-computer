package hostworker_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// refusedLink refuses every turn poll with the update reason.
type refusedLink struct{ *pollingLink }

func (l refusedLink) Poll(context.Context) (ports.Envelope, bool, error) {
	l.mu.Lock()
	l.polls++
	l.mu.Unlock()
	return ports.Envelope{}, false, orch.ErrHostUpdateRequired
}

// TestWorkerNamesTheUpdateAndSlowsItsPoll: a host refused for its release label tells its owner once to update and polls at a slow rate; it
// does not treat the refusal as a lost lease or poll in a tight loop (D-191 item 2, IMPL-084 phase 7 A04).
func TestWorkerNamesTheUpdateAndSlowsItsPoll(t *testing.T) {
	t.Parallel()
	link := refusedLink{&pollingLink{}}
	logs := &lockedBuffer{}
	wake := make(chan struct{}, 1)
	w := hostworker.New(link, hostworker.Config{UpdateWake: wake, HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Backoff: time.Millisecond}, slog.New(slog.NewTextHandler(logs, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := runWorker(ctx, w)
	waitReady(t, w)
	time.Sleep(300 * time.Millisecond)
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(wake) != 1 {
		t.Fatal("refusal did not wake the updater")
	}
	if n := link.pollCount(); n < 2 || n > 20 {
		t.Fatalf("%d polls in 300ms of refusal, want a slow but live poll", n)
	}
	if got := strings.Count(logs.String(), "breans update"); got != 1 {
		t.Fatalf("the update message was logged %d times, want once:\n%s", got, logs.String())
	}
}
