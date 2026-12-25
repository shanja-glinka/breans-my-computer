package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestSchemaKindOfTheCooperatorFollowsTheAnnouncementOfCore (IMPL-071, D-143): coop2 only for the cooperator of a work whose Core announced the
// resources; every other participant and every other work keep the kind they had.
func TestSchemaKindOfTheCooperatorFollowsTheAnnouncementOfCore(t *testing.T) {
	cases := []struct {
		coop, resources, schema bool
		kind                    work.ParticipantKind
		want                    string
	}{
		{true, true, true, work.ParticipantCooperator, work.SchemaKindCoop2},
		{true, false, true, work.ParticipantCooperator, work.SchemaKindCoop1},
		{true, true, true, work.ParticipantMember, work.SchemaKindV2},
		{true, true, true, work.ParticipantAmbient, work.SchemaKindAmbient1},
		{false, true, true, work.ParticipantCooperator, ""},
		{true, true, false, work.ParticipantCooperator, ""},
	}
	for _, c := range cases {
		if got := work.SchemaKindWith(c.coop, c.resources, c.schema, c.kind); got != c.want {
			t.Errorf("coop=%v resources=%v schema=%v kind=%v: %q, want %q", c.coop, c.resources, c.schema, c.kind, got, c.want)
		}
	}
}

// TestReleaseBoxIsOnlyInCoop2 (IMPL-071, D-143): coop1 and every older kind refuse the action, coop2 takes it, and a coop2 turn that asks while a task
// is open ends as an invalid output with the one code the next turn shows, leaving the copy as it was.
func TestReleaseBoxIsOnlyInCoop2(t *testing.T) {
	for _, kind := range []string{"", work.SchemaKindV1, work.SchemaKindV2, work.SchemaKindCoop1, work.SchemaKindAmbient1} {
		if err := allowedBySchema(kind, workbridgev1.Action{Action: workbridgev1.ActionReleaseBox}); err == nil {
			t.Errorf("schema %q takes release_box", kind)
		}
	}
	if err := allowedBySchema(work.SchemaKindCoop2, workbridgev1.Action{Action: workbridgev1.ActionReleaseBox}); err != nil {
		t.Errorf("coop2 refuses release_box: %v", err)
	}
	if _, err := parseAction(action(t, workbridgev1.Action{Action: workbridgev1.ActionReleaseBox})); err != nil {
		t.Errorf("release_box has nothing else to name: %v", err)
	}

	r, exec := cooperatorRig(t)
	st := r.st.states[testWorkID]
	for i := range st.Attempts {
		if st.Attempts[i].ExecutionRequestID == exec {
			st.Attempts[i].Snapshot.SchemaKind = work.SchemaKindCoop2
		}
	}
	st.Resource = &work.Resource{Kind: work.ResourceBox, Generation: 1, State: work.ResourceActive, Facts: work.BoxFacts{Path: "/box", Branch: "box/x"}}
	r.st.states[testWorkID] = st
	if _, err := r.report(t, exec, action(t, workbridgev1.Action{Action: workbridgev1.ActionReleaseBox})); err != nil {
		t.Fatal(err)
	}
	if got := r.st.states[testWorkID].Resource; got.State != work.ResourceActive || got.Last.ID != "" {
		t.Fatalf("a refused action leaves the copy: %+v", got)
	}
	if att := r.attemptOf(t, exec); att.RefusalCode != work.CodeCopyNotReleased {
		t.Fatalf("the code of the refusal = %q, want %q", att.RefusalCode, work.CodeCopyNotReleased)
	}
}
