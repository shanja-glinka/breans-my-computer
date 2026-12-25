//go:build livecodex

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

// Opt in with -tags livecodex AND the three synthetic offers of the Messenger test.
// The local link records replies but has no external recipient, repository or user data.
var loopFixturePath = flag.String("persona-loop-fixture", "", "synthetic Messenger offers for the local Codex continuity run")

type continuityLink struct{ liveLink }

func (l *continuityLink) Act(ctx context.Context, in loopv1.ActRequest) (loopv1.ActReceipt, error) {
	if in.Tool != loopv1.ToolSay {
		return loopv1.ActReceipt{Status: loopv1.ActRefused, Code: "unavailable"}, nil
	}
	return l.liveLink.Act(ctx, in)
}

func continuityOffers(t *testing.T) []loopv1.InputRequest {
	t.Helper()
	raw, err := os.ReadFile(*loopFixturePath)
	if err != nil {
		t.Fatal(err)
	}
	var offers []loopv1.InputRequest
	if err := json.Unmarshal(raw, &offers); err != nil || len(offers) != 3 {
		t.Fatal("expected three synthetic offers")
	}
	for i, o := range offers {
		m := o.Manifest
		if o.ValidateFormat() != nil || o.CommandKind != loopv1.CommandInputTools || m.Executor != "codex" || (m.Model != models.TestSol && m.Model != models.TestTerra) ||
			m.Model != offers[0].Manifest.Model || m.Effort != "high" || m.ToolProfile != loopv1.ToolProfileText || len(o.Input.Attachments) > 0 ||
			o.AgentID != offers[0].AgentID || o.ConversationID != offers[0].ConversationID || o.Input.Seq != int64(i+3) ||
			!strings.Contains(o.Input.Bootstrap, "Маяк-265") || strings.Contains(o.Input.Bootstrap, "Нефрит-481") != (i < 2) {
			t.Fatalf("unexpected fixture at index %d", i)
		}
	}
	return offers
}

// TestLiveContinuityFromMessenger runs the real assistant loop and CLI on three frozen inputs.
// The second input loads the journal from disk. The third follows a memory revocation.
func TestLiveContinuityFromMessenger(t *testing.T) {
	if *loopFixturePath == "" {
		t.Skip("requires explicit synthetic inputs from TestLoopContinuityAcrossSummariesAndErasure")
	}
	offers := continuityOffers(t)
	root := t.TempDir()
	runner := processRunner{}
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + ownerHome, "LANG=C.UTF-8"}
	probes := map[string]ports.CLIExecutor{"codex": codexcli.New(codexcli.Config{Bin: "codex", Runner: runner, Env: env, OwnLogin: true})}
	link := &continuityLink{}
	var previous string
	var threads []string
	for _, batch := range [][]loopv1.InputRequest{offers[:1], offers[1:]} {
		func() {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
			defer cancel()
			reports := make(chan continuityUpdate, 32)
			report := func(c context.Context, id string, u ports.HostCommandUpdate) error {
				var status loopv1.InputResult
				if err := json.Unmarshal(u.Result, &status); err != nil {
					return err
				}
				select {
				case reports <- continuityUpdate{id, status}:
					return nil
				case <-c.Done():
					return c.Err()
				}
			}
			service, err := newAssistantLoops(true, "codex", "", probes, runner, root, env, link, nil, report, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			if err := service.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() {
				cancel()
				if err := service.Close(); err != nil {
					t.Error(err)
				}
			}()
			for _, offer := range batch {
				id := offer.Input.CommandID
				args := loopv1.InputArgs{
					SessionKey: "persona-continuity", ConversationID: offer.ConversationID, AgentID: offer.AgentID, AgentName: offer.AgentName,
					Manifest: offer.Manifest, Input: offer.Input, ExpiresAt: time.Now().Add(150 * time.Second), StrictOrder: true, PriorCommandID: previous,
					Basis: offer.Input.Basis, Fence: 1, HostCommandID: id,
				}
				raw, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				service.Handle(ctx, ports.HostCommand{ID: id, Kind: offer.CommandKind, PrincipalID: "local", Args: raw}, func(u ports.HostCommandUpdate) { t.Fatalf("claim refused: %s", u.Reason) })
				result, err := waitForContinuityTurn(ctx, reports, id)
				if err != nil {
					t.Fatal(err)
				}
				previous = id
				threads = append(threads, result.ThreadID)
				t.Logf("step=%d requested=%s runtime=%v outputs=%d", len(threads), offer.Manifest.Model, result.Runtime != nil, len(link.says()))
			}
		}()
	}
	says := link.says()
	if len(says) != 3 {
		t.Fatalf("expected one local reply per input, got %d", len(says))
	}
	for i, say := range says {
		_, text, _ := strings.Cut(say, " | ")
		text = strings.NewReplacer("‑", "-", "–", "-", "‐", "-").Replace(text)
		says[i] = text
		t.Logf("synthetic answer %d: %s", i+1, text)
	}
	// After a restart the conversation goes on in its kept thread, or in a new one with the bootstrap when the frozen settings differ.
	// Deletion must rotate it on the *running* server in both cases.
	if threads[2] == threads[0] || threads[2] == threads[1] {
		t.Error("the thread outlived the erasure")
	}
	for i, id := range threads {
		if id == "" {
			t.Errorf("step %d has no thread", i+1)
		}
		if !strings.Contains(says[i], "Сосна-37") || !strings.Contains(strings.ToLower(says[i]), "пятниц") {
			t.Errorf("step %d missed the revised meeting", i+1)
		}
	}
	if !strings.Contains(says[1], "Т-68") && !strings.Contains(says[1], "T-68") {
		t.Error("draft identifier lost after restart")
	}
	if !strings.Contains(says[0], "Нефрит-481") || !strings.Contains(says[0], "Маяк-265") || !strings.Contains(says[2], "Маяк-265") || strings.Contains(says[2], "Нефрит-481") {
		t.Fatal("wrong code before or after memory erasure")
	}
}

type continuityUpdate struct {
	id     string
	result loopv1.InputResult
}

func waitForContinuityTurn(ctx context.Context, reports <-chan continuityUpdate, id string) (loopv1.InputResult, error) {
	for {
		select {
		case <-ctx.Done():
			return loopv1.InputResult{}, ctx.Err()
		case update := <-reports:
			if update.id != id {
				continue
			}
			r := update.result
			switch r.Status {
			case loopv1.StatusDone:
				return r, nil
			case loopv1.StatusUndelivered, loopv1.StatusOutcomeUnknown:
				return r, fmt.Errorf("host: %s %s", r.Status, r.Reason)
			}
		}
	}
}
