package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// TestVersionPrintsTheReleaseAndTheProtocol checks the answer the host worker reads before it starts serve beside
// itself (IMPL-067 B5c): the release label of the build and the version of the local protocol, as one JSON object.
func TestVersionPrintsTheReleaseAndTheProtocol(t *testing.T) {
	old := buildRelease
	buildRelease = "0123456789ab"
	t.Cleanup(func() { buildRelease = old })
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"version"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("version: exit %d, stderr %q", code, stderr.String())
	}
	var got versionAnswer
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("version answer %q: %v", stdout.String(), err)
	}
	if got.Release != "0123456789ab" || got.Protocol != workv1.Version {
		t.Fatalf("version answer = %+v, want release 0123456789ab and protocol %d", got, workv1.Version)
	}
	if !slices.Contains(got.Features, workbridgev1.CapabilityWorkDueDutyV1) || !slices.Contains(got.Features, workbridgev1.CapabilityWorkNativeDutyFenceV1) {
		t.Fatalf("version features %v omit native Work duty deadline enforcement", got.Features)
	}
	if !slices.Contains(got.Features, workbridgev1.CapabilityWorkRoleImageOutputV1) {
		t.Fatalf("version features %v omit typed Work role-tool images", got.Features)
	}
	if !slices.Contains(got.Features, workbridgev1.CapabilityWorkSourceSheetV1) {
		t.Fatalf("version features %v omit source sheet provenance", got.Features)
	}
}
