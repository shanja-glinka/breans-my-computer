package hostjournal_test

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// D-238: a leg the program lost is reported gone with the time its CLI had worked; a leg whose finished result waits on disk is not lost.
func TestTheProofOfALostLegCarriesItsTimeAndSparesAFinishedOne(t *testing.T) {
	ctx, j, state := t.Context(), journal(t), t.TempDir()
	records := map[string]map[string]string{
		"lost":     {"job.json": `{"run":{"attempt":"lost","ranMs":2400000}}`},
		"finished": {"job.json": `{"run":{"attempt":"finished","ranMs":5}}`, "delivery.json": `{"attempt":"finished","fence":7}`},
		"plain":    {},
	}
	for id, files := range records {
		if _, err := j.Begin(ctx, id, 7); err != nil {
			t.Fatal(err)
		}
		if err := j.Dispatch(ctx, id, 7); err != nil {
			t.Fatal(err)
		}
		if err := j.MarkTurn(ctx, id, 7, "p"); err != nil {
			t.Fatal(err)
		}
		root := filepath.Join(state, "sessions", "job-"+id)
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	proof := hostworker.TurnProof{
		Journal: hostworker.JobProofs{TurnProofJournal: j, GoneAfter: j.TurnGoneAfter, StateRoot: state},
		Stop:    func(string) error { return nil }, Log: slog.New(slog.DiscardHandler),
	}
	if err := proof.Prove(ctx); err != nil {
		t.Fatal(err)
	}
	pending, err := j.Pending(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ran := map[string]*int64{}
	for _, r := range pending {
		var body struct {
			Code string `json:"code"`
			loopv1.ComputerJobRunReport
		}
		if err := json.Unmarshal(r.Body, &body); err != nil || body.Code != "process_gone" {
			t.Fatalf("receipt %s: %v", r.Body, err)
		}
		ran[r.AttemptID] = body.RanMS
	}
	if len(ran) != 2 || ran["lost"] == nil || *ran["lost"] != 2400000 || ran["plain"] != nil {
		t.Fatalf("proofs %v", ran)
	}
}
