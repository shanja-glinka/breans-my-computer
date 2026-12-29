package roletoolrun_test

import (
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	orchv1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/roletoolrun"
)

func TestPersonalRoleFingerprintMatchesCanonicalCheckFlags(t *testing.T) {
	for _, tc := range []struct {
		name         string
		checksResult bool
		checksBatch  bool
	}{
		{name: "result check", checksResult: true},
		{name: "batch check", checksBatch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frozen := orchv1.PersonalRoleTool{
				Name: "verify", Purpose: "Verify the result.", WhenToUse: "Before completion.", Command: "test -f result.txt",
				ChecksResult: tc.checksResult, ChecksBatch: tc.checksBatch,
			}
			got, err := roletoolrun.PersonalRoleFingerprint(frozen)
			if err != nil {
				t.Fatalf("personal role fingerprint: %v", err)
			}
			canonical := workrole.Tool{
				Name: frozen.Name, Purpose: frozen.Purpose, WhenToUse: frozen.WhenToUse, Command: frozen.Command,
				ChecksResult: tc.checksResult, ChecksBatch: tc.checksBatch,
			}
			if want := canonical.Fingerprint(); got != want {
				t.Fatalf("reconstructed fingerprint = %s, canonical fingerprint = %s", got, want)
			}
		})
	}
}

func TestPersonalRoleImageOutputVersionChangesOwnerFingerprint(t *testing.T) {
	legacy := orchv1.PersonalRoleTool{Name: "observe", Purpose: "Capture a view.", WhenToUse: "When visual context is needed.", Command: "capture"}
	imageTool := legacy
	imageTool.ImageOutputVersion = orchv1.PersonalRoleImageOutputVersionPNGBase64V1
	legacyFingerprint, err := roletoolrun.PersonalRoleFingerprint(legacy)
	if err != nil {
		t.Fatal(err)
	}
	imageFingerprint, err := roletoolrun.PersonalRoleFingerprint(imageTool)
	if err != nil {
		t.Fatal(err)
	}
	if legacyFingerprint == imageFingerprint {
		t.Fatal("image output contract did not change the owner's tool fingerprint")
	}
	canonical := workrole.Tool{Name: imageTool.Name, Command: imageTool.Command, ImageOutputVersion: imageTool.ImageOutputVersion}
	if imageFingerprint != canonical.Fingerprint() {
		t.Fatalf("image fingerprint = %s, canonical = %s", imageFingerprint, canonical.Fingerprint())
	}
}

func TestVariableFingerprintMatchesFrozenCommand(t *testing.T) {
	tool := orchv1.PersonalRoleTool{Name: "request", Purpose: "Read", WhenToUse: "Read", Command: "client", Variables: []string{"REPORT_TOKEN"}}
	got, err := roletoolrun.PersonalRoleFingerprint(tool)
	canonical := workrole.Tool{Name: tool.Name, Command: tool.Command, Variables: tool.Variables}
	if err != nil || got != canonical.Fingerprint() {
		t.Fatalf("fingerprint mismatch: %v", err)
	}
	if _, err := (roletoolrun.Executor{}).RunPersonalRole(t.Context(), t.TempDir(), tool, nil); err == nil {
		t.Fatal("unguarded call accepted")
	}
}
