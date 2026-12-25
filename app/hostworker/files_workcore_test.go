package hostworker

import (
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workfilesv1"
)

// TestWorkCoreAnnouncesTheFilesOnlyWithItsStoreWhileItIsLive: work_files_v1 goes with a live work core and an open store of files,
// never without either, and a feature list that already names it does not announce it on its own.
func TestWorkCoreAnnouncesTheFilesOnlyWithItsStoreWhileItIsLive(t *testing.T) {
	live := func() WorkCoreState { return WorkCoreState{Enabled: true, Live: true, Files: true} }
	withStore := &Worker{}
	withStore.cfg.WorkCore = live
	withStore.cfg.WorkFiles = &WorkFileTransfer{}
	if got := withStore.withWorkCore(nil); !slices.Contains(got, workfilesv1.CapabilityWorkFilesV1) {
		t.Fatalf("a live core with a store announces %v", got)
	}
	noStore := &Worker{}
	noStore.cfg.WorkCore = live
	if got := noStore.withWorkCore([]string{workfilesv1.CapabilityWorkFilesV1}); slices.Contains(got, workfilesv1.CapabilityWorkFilesV1) {
		t.Fatalf("a computer without a store announces the files: %v", got)
	}
	oldCore := &Worker{}
	oldCore.cfg.WorkCore = func() WorkCoreState { return WorkCoreState{Enabled: true, Live: true} }
	oldCore.cfg.WorkFiles = &WorkFileTransfer{}
	if got := oldCore.withWorkCore(nil); slices.Contains(got, workfilesv1.CapabilityWorkFilesV1) {
		t.Fatalf("a live core that does not name the feature announces the files: %v", got)
	}
	idle := &Worker{}
	idle.cfg.WorkCore = func() WorkCoreState { return WorkCoreState{Enabled: true, Files: true} }
	idle.cfg.WorkFiles = &WorkFileTransfer{}
	if got := idle.withWorkCore(nil); slices.Contains(got, workfilesv1.CapabilityWorkFilesV1) {
		t.Fatalf("a core that is not live announces the files: %v", got)
	}
}
