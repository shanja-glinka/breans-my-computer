package workruntime

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// TestDomainAndWireBoundsAgree pins every bound of package work that the wire also defines to its wire twin. The
// domain is public and cannot import the wire, so this test is what keeps a state the domain accepts inside the
// bounds of the bridge (pkg/threadcore/work/roles.go promises it).
func TestDomainAndWireBoundsAgree(t *testing.T) {
	for name, pair := range map[string][2]int{
		"MaxRolesPerParticipant": {work.MaxRolesPerParticipant, workbridgev1.MaxRolesPerParticipant},
		"MaxRoleKeyBytes":        {work.MaxRoleKeyBytes, workbridgev1.MaxRoleKeyBytes},
		"MaxDelegatedParts":      {work.MaxDelegatedParts, workbridgev1.MaxDelegatedParts},
		"MaxDelegationDepth":     {work.MaxDelegationDepth, workbridgev1.MaxDelegationDepth},
		"MaxEvidenceItems":       {work.MaxEvidenceItems, workbridgev1.MaxEvidenceItems},
		"MaxEvidenceBytes":       {work.MaxEvidenceBytes, workbridgev1.MaxEvidenceBytes},
		"MaxContextBytes":        {work.MaxContextBytes, workbridgev1.MaxContextBytes},
		"MaxTextBytes":           {work.MaxTextBytes, workbridgev1.MaxInstructionBytes},
		"MaxDependsOn":           {work.MaxDependsOn, workbridgev1.MaxDependsOn},
		"MaxReasonBytes":         {work.MaxReasonBytes, workv1.MaxReasonBytes},
		"MaxStatusBytes":         {work.MaxStatusBytes, workbridgev1.MaxStatusBytes},
		"MaxObserveGoalBytes":    {work.MaxObserveGoalBytes, workbridgev1.MaxObserveGoalBytes},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s: domain %d, wire %d", name, pair[0], pair[1])
		}
	}
	if work.ContextBudgetBytes > workbridgev1.MaxContextBytes {
		t.Errorf("the data layer budget %d exceeds the wire bound %d", work.ContextBudgetBytes, workbridgev1.MaxContextBytes)
	}
}

// TestVerdictAndReasonWordsAgree pins the review verdict words of the domain to the wire.
func TestVerdictAndReasonWordsAgree(t *testing.T) {
	if work.VerdictApproved != workbridgev1.VerdictApproved || work.VerdictChangesRequested != workbridgev1.VerdictChangesRequested {
		t.Fatal("the review verdicts of the domain and of the wire differ")
	}
}
