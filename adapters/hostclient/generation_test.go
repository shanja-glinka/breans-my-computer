package hostclient_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/discussionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
)

// A bound client carries the registration generation its host holds now in every poll and command poll, and reads it at each poll, so a
// re-registration is followed at once; an unbound client, and a generation below one, add no field and keep the bytes of the poll as they
// were (IMPL-083 phase 5 FIN-ORCH-05).
func TestPollCarriesTheBoundGeneration(t *testing.T) {
	t.Parallel()
	generation := int64(0)
	tr := &bodyTransport{}
	bound := hostclient.New(tr, "host")
	bound.BindGeneration(func() int64 { return generation })
	for _, c := range []struct {
		generation int64
		want       string
	}{{0, ""}, {-4, ""}, {7, `"hostGeneration":7`}, {8, `"hostGeneration":8`}} {
		generation = c.generation
		if _, _, err := bound.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		if (c.want == "") == strings.Contains(tr.body, "hostGeneration") || !strings.Contains(tr.body, c.want) {
			t.Fatalf("generation %d: poll sent %s", c.generation, tr.body)
		}
		if _, err := bound.PollCommands(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(tr.body, c.want) || (c.want == "" && strings.Contains(tr.body, "hostGeneration")) {
			t.Fatalf("generation %d: command poll sent %s", c.generation, tr.body)
		}
	}
	plain := &bodyTransport{}
	if _, _, err := hostclient.New(plain, "host").Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain.body, "hostGeneration") {
		t.Fatalf("an unbound client sent a generation: %s", plain.body)
	}
}

// A candidate link built without a transport is not ready and refuses every candidate with an error instead of failing on the missing
// transport (IMPL-083 phase 5 FIN-ORCH-13).
func TestLinkWithoutTransportIsNotReadyAndRefuses(t *testing.T) {
	t.Parallel()
	link := hostclient.NewLink(nil)
	if link.Ready() {
		t.Fatal("a link without a transport reports ready")
	}
	if _, err := link.SubmitCandidate(context.Background(), discussionv1.Candidate{}); err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("a link without a transport sent a candidate: %v", err)
	}
	var nilLink *hostclient.Link
	if nilLink.Ready() {
		t.Fatal("a nil link reports ready")
	}
	if _, err := nilLink.SubmitCandidate(context.Background(), discussionv1.Candidate{}); err == nil {
		t.Fatal("a nil link sent a candidate")
	}
}
