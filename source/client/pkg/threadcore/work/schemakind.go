package work

// Versions of the action schema a structured attempt is sent with (K83, K95, K117). The version is chosen once, when the
// attempt is scheduled, from what the work knows about its Core, and frozen with the attempt.
const (
	// SchemaKindV1 is the action schema of before cooperation. An attempt of a work without Work.Coop has it, and it
	// is stored as the empty kind, so a snapshot of before the kinds existed reads the same.
	SchemaKindV1 = "v1"

	// SchemaKindV2 is the action schema of a member of a work whose Core announced cooperation: the actions of v1, the
	// continue, wait, answer and accept_request actions, and the messages of the turn.
	SchemaKindV2 = "v2"

	// SchemaKindCoop1 is the schema of the cooperator of a work (IMPL-067 10D–10E).
	SchemaKindCoop1 = "coop1"

	// SchemaKindCoop2 is coop1 and the action release_box, for the cooperator of a work whose Core announced work_resources_v1 (IMPL-071, D-143).
	SchemaKindCoop2 = "coop2"

	// SchemaKindCoop3 is coop2 and the actions note_decision and revise_decisions, for the cooperator of a work whose Core announced work_resources_v1
	// and work_decisions_v1 (IMPL-071, D-147). coop2 stays as it was.
	SchemaKindCoop3 = "coop3"

	// SchemaKindV3 is v2 and the handoff (IMPL-072, D-148): a member of a work whose Core announced work_handoff_v1 leaves one with continue and
	// wait, and may leave one with submit. v2 stays as it was.
	SchemaKindV3 = "v3"

	// SchemaKindCoop4 is coop3 and the handoff, for the cooperator of a work whose Core announced work_resources_v1, work_decisions_v1 and
	// work_handoff_v1 (IMPL-072, D-148): every action of its turn may leave one, and continue and wait must. coop3 stays as it was.
	SchemaKindCoop4 = "coop4"

	// SchemaKindAmbient1 is the schema of the ambient of a work (IMPL-067 10F).
	SchemaKindAmbient1 = "ambient1"
)

// SchemaKindFor returns the kind of the action schema an attempt is sent with. An attempt without the action schema has
// none. The structured attempt of a work whose Core did not announce cooperation (coop false) has the schema of before
// it, written as the empty kind. Otherwise the kind follows the participant: a member v2, the cooperator coop1 and the
// ambient ambient1. The answer depends on the work and the participant only, so it is the same on every run.
func SchemaKindFor(coop, schema bool, kind ParticipantKind) string {
	return SchemaKindWith(coop, false, schema, kind)
}

// SchemaKindWith is SchemaKindFor for a work that knows whether its Core announced work_resources_v1 (resources): the cooperator of such a work
// has coop2, which adds the action release_box to coop1 (IMPL-071, D-143). The members and the ambient are not changed by it.
func SchemaKindWith(coop, resources, schema bool, kind ParticipantKind) string {
	return SchemaKindWithDecisions(coop, resources, false, schema, kind)
}

// SchemaKindWithDecisions is SchemaKindWith for a work that also knows whether its Core announced work_decisions_v1 (decisions): the cooperator of a
// work whose Core announced both has coop3, which adds the actions note_decision and revise_decisions to coop2 (IMPL-071, D-147). A Core that
// announced the journal and not the resource is not a Core this build knows, so such a work keeps what it had.
func SchemaKindWithDecisions(coop, resources, decisions, schema bool, kind ParticipantKind) string {
	return SchemaKindWithHandoff(coop, resources, decisions, false, schema, kind)
}

// SchemaKindWithHandoff is SchemaKindWithDecisions for a work that also knows whether its Core announced work_handoff_v1 (handoff): a member of such
// a work has v3 and its cooperator coop4 when the Core announced the resource and the journal as well (IMPL-072, D-148). A Core that announced the
// handoff without the journal is not a Core this build knows, so its cooperator keeps what it had; its members, whose schema needs neither, get v3.
func SchemaKindWithHandoff(coop, resources, decisions, handoff, schema bool, kind ParticipantKind) string {
	if !schema || !coop {
		return ""
	}
	switch kind {
	case ParticipantCooperator:
		if resources && decisions && handoff {
			return SchemaKindCoop4
		}
		if resources && decisions {
			return SchemaKindCoop3
		}
		if resources {
			return SchemaKindCoop2
		}
		return SchemaKindCoop1
	case ParticipantAmbient:
		return SchemaKindAmbient1
	default:
		if handoff {
			return SchemaKindV3
		}
		return SchemaKindV2
	}
}
