package hostworker_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// notReady is a candidate link that exists but has no transport to send on.
type notReady struct{ fakeLink }

func (notReady) Ready() bool { return false }

// bindableLink is a host link that accepts the generation source the worker binds.
type bindableLink struct {
	*link
	bound func() int64
}

func (b *bindableLink) BindGeneration(current func() int64) { b.bound = current }

// announcedFeatures returns the features the first registration announced for the codex executor.
func announcedFeatures(t *testing.T, l *link) []string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.registrations) == 0 {
		t.Fatal("the worker announced no inventory")
	}
	for _, e := range l.registrations[0].Executors {
		if e.Executor != "codex" {
			continue
		}
		var features []string
		if err := json.Unmarshal(e.Capabilities, &features); err != nil {
			t.Fatal(err)
		}
		return features
	}
	t.Fatal("codex is not announced")
	return nil
}

// A host announces the Discussion protocol only with a candidate link that is ready to send; the Orchestrator hands a Discussion turn to
// no other host (IMPL-083 phase 5 FIN-ORCH-02).
func TestDiscussionCapabilityIsAnnouncedOnlyWithAReadyLink(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pub  ports.LoopHostLink
		want bool
	}{
		{name: "ready link", pub: &fakeLink{}, want: true},
		{name: "no link"},
		{name: "link without transport", pub: &notReady{}},
	} {
		l := &link{}
		if f, ok := tc.pub.(*fakeLink); ok {
			f.l = l
		}
		workerWith(t, l, &cli{l: l, digest: "x"}, tc.pub)
		if got := slices.Contains(announcedFeatures(t, l), ports.DiscussionCapability); got != tc.want {
			t.Fatalf("%s: announced = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// Every host binds the registration generation it holds to its polls, with the candidate link or without it: the Orchestrator refuses a
// poll that names no generation (IMPL-083 phase 5 FIN-ORCH-05, IMPL-084 phase 7 A06).
func TestHostBindsItsGenerationToItsPollsWithOrWithoutALink(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pub  ports.LoopHostLink
		want bool
	}{
		{name: "ready link", pub: &fakeLink{}, want: true},
		{name: "no link", want: true},
	} {
		b := &bindableLink{link: &link{}}
		if f, ok := tc.pub.(*fakeLink); ok {
			f.l = b.link
		}
		w := hostworker.New(b, hostworker.Config{
			HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": &cli{l: b.link, digest: "x"}}, Backoff: time.Millisecond,
			Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
			Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) }, DiscussionLink: tc.pub,
		}, slog.New(slog.DiscardHandler))
		if err := w.Register(context.Background()); err != nil {
			t.Fatal(err)
		}
		if (b.bound != nil) != tc.want {
			t.Fatalf("%s: generation bound = %t, want %t", tc.name, b.bound != nil, tc.want)
		}
		if tc.want && b.bound() != generation {
			t.Fatalf("%s: bound generation %d, want the registered %d", tc.name, b.bound(), generation)
		}
	}
}
