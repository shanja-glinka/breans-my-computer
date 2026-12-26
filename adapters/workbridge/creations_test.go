package workbridge

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// creationPoster records the one host call and answers with a canned value or error.
type creationPoster struct {
	path, route string
	in          any
	creations   workbridgev1.CreationsResponse
	fail        workbridgev1.CreationFailResponse
	err         error
}

// Post records the call and fills the answer.
func (p *creationPoster) Post(_ context.Context, path, route string, in, out any) error {
	p.path, p.route, p.in = path, route, in
	if p.err != nil {
		return p.err
	}
	switch o := out.(type) {
	case *workbridgev1.CreationsResponse:
		*o = p.creations
	case *workbridgev1.CreationFailResponse:
		*o = p.fail
	}
	return nil
}

// creationOf returns a wire creation of the test work.
func creationOf(attempt int64) workbridgev1.Creation {
	return workbridgev1.Creation{WorkID: "work-1", Attempt: attempt, AssemblyRevisionID: "asm-1", ContainerID: "c-1", LeaseUntil: "2026-11-03T10:00:00Z"}
}

// TestPollCreationsUsesTheSignedHostRoute checks the route, the route class, the body and the mapping of the answer.
func TestPollCreationsUsesTheSignedHostRoute(t *testing.T) {
	named := creationOf(2)
	named.OwnerID = "owner-7"
	named.ProjectFolder = &workbridgev1.ProjectFolder{
		TrialOf: "11111111-1111-4111-8111-111111111111", TrialDraft: "22222222-2222-4222-8222-222222222222",
		TrialSource: "33333333-3333-4333-8333-333333333333", TrialAttempt: 2,
	}
	p := &creationPoster{creations: workbridgev1.CreationsResponse{Header: wire.V1(), Creations: []workbridgev1.Creation{creationOf(1), named}}}
	c, err := NewHostCreations(p, "host-1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.PollCreations(context.Background(), 4)
	if err != nil || len(got) != 2 || got[1].WorkID != "work-1" || got[1].Attempt != 2 || got[1].AssemblyRevisionID != "asm-1" || got[1].ContainerID != "c-1" || got[1].ProjectFolder != *named.ProjectFolder || got[1].OwnerID != "owner-7" || got[0].OwnerID != "" {
		t.Fatalf("creations = %+v err = %v", got, err)
	}
	if p.path != "/internal/v1/hosts/host-1/work:creations" || p.route != hostv1.RouteClass {
		t.Fatalf("polled %q under %q", p.path, p.route)
	}
	if req := p.in.(workbridgev1.HostCreationsRequest); req.Limit != 4 {
		t.Fatalf("limit = %d", req.Limit)
	}
}

// TestPollCreationsCarriesTheCooperationSwitch (10G-S): an explicit off reaches the host as NoCooperation; on, and the
// answer of a Core that predates the field, leave the work as before.
func TestPollCreationsCarriesTheCooperationSwitch(t *testing.T) {
	on, off := true, false
	withOn, withOff, absent := creationOf(1), creationOf(2), creationOf(3)
	withOn.Cooperation, withOff.Cooperation = &on, &off
	c, _ := NewHostCreations(&creationPoster{creations: workbridgev1.CreationsResponse{Creations: []workbridgev1.Creation{withOn, withOff, absent}}}, "host-1")
	got, err := c.PollCreations(context.Background(), 4)
	if err != nil || len(got) != 3 {
		t.Fatalf("creations = %+v err = %v", got, err)
	}
	if got[0].NoCooperation || !got[1].NoCooperation || got[2].NoCooperation {
		t.Fatalf("NoCooperation = %v %v %v, want false true false", got[0].NoCooperation, got[1].NoCooperation, got[2].NoCooperation)
	}
}

// TestPollCreationsRefusesMalformedAnswers checks that an answer beyond the poll, a duplicate attempt and an attempt
// with no work, number or revision are unavailable, and that a limit outside the contract is refused before a call.
func TestPollCreationsRefusesMalformedAnswers(t *testing.T) {
	bad := map[string][]workbridgev1.Creation{
		"beyond the limit": {creationOf(1), creationOf(2), creationOf(3)},
		"duplicate":        {creationOf(1), creationOf(1)},
		"no work":          {{Attempt: 1, AssemblyRevisionID: "asm-1"}},
		"no attempt":       {{WorkID: "work-1", AssemblyRevisionID: "asm-1"}},
		"no revision":      {{WorkID: "work-1", Attempt: 1}},
	}
	for name, list := range bad {
		t.Run(name, func(t *testing.T) {
			c, _ := NewHostCreations(&creationPoster{creations: workbridgev1.CreationsResponse{Creations: list}}, "host-1")
			_, err := c.PollCreations(context.Background(), 2)
			if we, ok := errors.AsType[*wire.Error](err); !ok || we.Code != wire.CodeUnavailable {
				t.Fatalf("err = %v, want unavailable", err)
			}
		})
	}
	p := &creationPoster{}
	c, _ := NewHostCreations(p, "host-1")
	for _, limit := range []int{0, -1, workbridgev1.MaxCreationsPerPoll + 1} {
		if _, err := c.PollCreations(context.Background(), limit); err == nil || p.path != "" {
			t.Fatalf("limit %d: err = %v, path = %q; want a refusal before any call", limit, err, p.path)
		}
	}
}

// TestFailCreationMapsTheCodes checks the report of a failed creation: the route and body, the answer for the same
// attempt, creation_closed as ports.ErrCreationClosed, and every other failure with its wire code.
func TestFailCreationMapsTheCodes(t *testing.T) {
	ctx := context.Background()
	p := &creationPoster{fail: workbridgev1.CreationFailResponse{WorkID: "work-1", Attempt: 3, State: "failed"}}
	c, _ := NewHostCreations(p, "host-1")
	if err := c.FailCreation(ctx, "work-1", 3, workbridgev1.CreationFailWorkspaceRequired); err != nil {
		t.Fatal(err)
	}
	req := p.in.(workbridgev1.HostCreationFailRequest)
	if p.path != "/internal/v1/hosts/host-1/work:creations:fail" || p.route != hostv1.RouteClass ||
		req.WorkID != "work-1" || req.Attempt != 3 || req.Code != "workspace_required" {
		t.Fatalf("reported %q %q %+v", p.path, p.route, req)
	}
	p.fail = workbridgev1.CreationFailResponse{WorkID: "work-1", Attempt: 4}
	if we, ok := errors.AsType[*wire.Error](c.FailCreation(ctx, "work-1", 3, "x")); !ok || we.Code != wire.CodeUnavailable {
		t.Fatalf("an answer for another attempt: %v", we)
	}
	p.err = wire.NewError(workbridgev1.CodeCreationClosed, "closed")
	if err := c.FailCreation(ctx, "work-1", 3, "x"); !errors.Is(err, ports.ErrCreationClosed) {
		t.Fatalf("err = %v, want ErrCreationClosed", err)
	}
	p.err = wire.NewError(wire.CodeForbidden, "no")
	err := c.FailCreation(ctx, "work-1", 3, "x")
	if errors.Is(err, ports.ErrCreationClosed) {
		t.Fatal("forbidden was read as a closed attempt")
	}
	if we, ok := errors.AsType[*wire.Error](err); !ok || we.Code != wire.CodeForbidden {
		t.Fatalf("err = %v, want the forbidden wire error", err)
	}
}

// TestHostCreationsNeedsATransportAndAHost checks the constructor.
func TestHostCreationsNeedsATransportAndAHost(t *testing.T) {
	if _, err := NewHostCreations(nil, "host-1"); err == nil {
		t.Fatal("nil transport accepted")
	}
	if _, err := NewHostCreations(&creationPoster{}, ""); err == nil {
		t.Fatal("empty host accepted")
	}
}

// TestPollCreationsCarriesTheCapabilitiesOfCore checks that the capabilities of the answer reach the creation, that an
// answer of a Core that predates the fields decodes as not known, and that an answer with too many capabilities is
// refused.
func TestPollCreationsCarriesTheCapabilitiesOfCore(t *testing.T) {
	var old workbridgev1.Creation
	if err := json.Unmarshal([]byte(`{"workId":"work-1","attempt":1,"assemblyRevisionId":"asm-1","containerId":"c-1","leaseUntil":"x"}`), &old); err != nil {
		t.Fatal(err)
	}
	withCaps := creationOf(2)
	withCaps.WantStack = true
	withCaps.CapabilitiesKnown, withCaps.Capabilities = true, []string{"workspace.write"}
	withCaps.LoginKnown, withCaps.RequiredProviders, withCaps.LoggedInProviders = true, []string{"claude", "codex"}, []string{"claude"}
	emptyKnown := creationOf(3)
	emptyKnown.CapabilitiesKnown = true
	c, _ := NewHostCreations(&creationPoster{creations: workbridgev1.CreationsResponse{Creations: []workbridgev1.Creation{old, withCaps, emptyKnown}}}, "host-1")
	got, err := c.PollCreations(context.Background(), 4)
	if err != nil || len(got) != 3 {
		t.Fatalf("creations = %+v err = %v", got, err)
	}
	if got[0].WantStack || !got[1].WantStack {
		t.Fatalf("folder stack request was not preserved: %+v", got)
	}
	if got[0].LoginKnown || len(got[0].RequiredProviders) != 0 || len(got[0].LoggedInProviders) != 0 {
		t.Fatalf("an old answer has a login reading: %+v", got[0])
	}
	if !got[1].LoginKnown || len(got[1].RequiredProviders) != 2 || len(got[1].LoggedInProviders) != 1 || got[1].LoggedInProviders[0] != "claude" {
		t.Fatalf("the login reading was lost: %+v", got[1])
	}
	if got[0].CapabilitiesKnown || len(got[0].Capabilities) != 0 {
		t.Fatalf("an old answer is known: %+v", got[0])
	}
	if !got[1].CapabilitiesKnown || len(got[1].Capabilities) != 1 || got[1].Capabilities[0] != "workspace.write" {
		t.Fatalf("capabilities lost: %+v", got[1])
	}
	if !got[2].CapabilitiesKnown || len(got[2].Capabilities) != 0 {
		t.Fatalf("a known empty list: %+v", got[2])
	}
	tooMany := creationOf(4)
	tooMany.CapabilitiesKnown, tooMany.Capabilities = true, make([]string, workbridgev1.MaxCapabilities+1)
	bad, _ := NewHostCreations(&creationPoster{creations: workbridgev1.CreationsResponse{Creations: []workbridgev1.Creation{tooMany}}}, "host-1")
	if _, err := bad.PollCreations(context.Background(), 4); err == nil {
		t.Fatal("too many capabilities were accepted")
	}
	tooManyProviders := creationOf(5)
	tooManyProviders.LoginKnown, tooManyProviders.RequiredProviders = true, make([]string, workbridgev1.MaxCapabilities+1)
	worse, _ := NewHostCreations(&creationPoster{creations: workbridgev1.CreationsResponse{Creations: []workbridgev1.Creation{tooManyProviders}}}, "host-1")
	if _, err := worse.PollCreations(context.Background(), 4); err == nil {
		t.Fatal("too many providers were accepted")
	}
}
