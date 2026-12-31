package main

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/selfcheck"
)

// handsUnderTest is a probe whose proof answers with the given errors, one after another; the last one repeats.
func handsUnderTest(ctx context.Context, answers ...error) (*handsProbe, *atomic.Int32) {
	p := newHandsProbe(ctx, processRunner{}, systemCLIs{}, nil, "", "", "", nil, false, slog.New(slog.DiscardHandler))
	var made atomic.Int32
	p.proof = func(context.Context, string, ports.Binary) error {
		n := int(made.Add(1))
		time.Sleep(time.Second)
		return answers[min(n, len(answers))-1]
	}
	return p, &made
}

// launch starts the proof of one binary and announces it, as an inventory does.
func (p *handsProbe) launch(digest string) handsProbeKey {
	key := p.start(clisupport.Codex, ports.Binary{Path: "/cli/codex", Digest: digest})
	p.mu.Lock()
	defer p.mu.Unlock()
	p.announced[clisupport.Codex] = handsAnnouncement{binary: digest, proof: key}
	return key
}

// A computer that stood still when the program started gets its hands back by itself, without a restart.
func TestAHandsProofThatBrokeOffIsMadeAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p, made := handsUnderTest(ctx, selfcheck.Unfinished(context.DeadlineExceeded), nil)
		p.launch("d1")
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if p.ready(clisupport.Codex, "d1") || p.pending() || made.Load() != 1 {
			t.Fatalf("after the first proof: ready %t, pending %t, proofs %d", p.ready(clisupport.Codex, "d1"), p.pending(), made.Load())
		}
		time.Sleep(hostworker.ProbePause(0) + 2*time.Second)
		synctest.Wait()
		if !p.ready(clisupport.Codex, "d1") || made.Load() != 2 {
			t.Fatalf("the hands did not come back: proofs %d", made.Load())
		}
		time.Sleep(3 * time.Hour)
		if made.Load() != 2 {
			t.Fatalf("a proof that passed was made again: %d", made.Load())
		}
	})
}

// A finding is a verdict: the same binary is not asked until it happens to pass.
func TestAHandsProofThatFoundSomethingIsFinal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p, made := handsUnderTest(ctx, errors.Join(errors.New("a command ran without an approval"), selfcheck.Unfinished(context.DeadlineExceeded)), nil)
		p.launch("d1")
		time.Sleep(3 * time.Hour)
		if p.ready(clisupport.Codex, "d1") || made.Load() != 1 {
			t.Fatalf("a refused binary: ready %t, proofs %d", p.ready(clisupport.Codex, "d1"), made.Load())
		}
	})
}

// A gate seen broken in a real session stays closed, whatever a proof under way says.
func TestABrokenGateOutlivesAProofUnderWay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p, _ := handsUnderTest(ctx, nil)
		p.launch("d1")
		p.invalidate(clisupport.Codex, "d1")
		time.Sleep(time.Hour)
		if p.ready(clisupport.Codex, "d1") {
			t.Fatal("a proof opened a gate that was seen broken")
		}
	})
}

// The proof of a binary the computer no longer has ends, and starts anew if the binary comes back.
func TestAHandsProofOfAReplacedBinaryEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p, made := handsUnderTest(ctx, selfcheck.Unfinished(context.DeadlineExceeded), nil)
		p.launch("d1")
		time.Sleep(2 * time.Second)
		p.launch("d2") // passes at its first proof
		time.Sleep(3 * time.Hour)
		if !p.ready(clisupport.Codex, "d2") || made.Load() != 2 {
			t.Fatalf("the new binary: ready %t, proofs %d", p.ready(clisupport.Codex, "d2"), made.Load())
		}
		p.launch("d1")
		time.Sleep(2 * time.Second)
		if !p.ready(clisupport.Codex, "d1") {
			t.Fatal("the binary that came back was not proved again")
		}
	})
}

// A session that needs hands is told whether to wait for the proof or to do without.
func TestAHandsSessionWaitsForARunningProofOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p, _ := handsUnderTest(ctx, errors.New("a finding"))
		p.fake = true // resolves the binary without a file; the proof itself is ours
		key := handsKey(clisupport.Codex, "fake:"+clisupport.Codex)
		for state, want := range map[handsProbeResult]error{handsChecking: hostworker.ErrHandsChecking, handsWaiting: hostworker.ErrHandsUnavailable, handsRejected: hostworker.ErrHandsUnavailable} {
			p.mu.Lock()
			p.passed[key] = state
			p.mu.Unlock()
			if _, _, err := p.server(ctx, clisupport.Codex, "p", providerlogins.Login{}, false); !errors.Is(err, want) {
				t.Errorf("state %d: %v, want %v", state, err, want)
			}
		}
	})
}
