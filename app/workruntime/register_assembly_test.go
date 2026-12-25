package workruntime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// fakeAssemblies answers the assembly fetch with a fixed response, and keeps the work and the revision of every fetch.
type fakeAssemblies struct {
	mu    sync.Mutex
	resp  workbridgev1.AssemblyResponse
	err   error
	calls int
	asked []assemblyAsk
}

// assemblyAsk is one fetch of the assembly source: the work the computer named and the revision it asked for.
type assemblyAsk struct{ workID, revision string }

// Assembly returns the response, or the error.
func (f *fakeAssemblies) Assembly(_ context.Context, workID, revision string) (workbridgev1.AssemblyResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.asked = append(f.asked, assemblyAsk{workID: workID, revision: revision})
	if f.err != nil {
		return workbridgev1.AssemblyResponse{}, f.err
	}
	resp := f.resp
	if resp.Revision == "" {
		resp.Revision = revision
	}
	return resp, nil
}

// developmentAssembly is an assembly of three participants whose executor writes in the folder and whose reviewer reads.
func developmentAssembly() workbridgev1.AssemblyResponse {
	return workbridgev1.AssemblyResponse{
		Header: wire.V1(), RepresentativeID: "lead", MaxReviewRounds: 2,
		Participants: []workbridgev1.AssemblyParticipant{
			{ParticipantID: "lead", AgentID: "agent-l", Roles: []string{"coordinator"}, DefaultRole: "coordinator"},
			{ParticipantID: "dev", AgentID: "agent-d", Roles: []string{"executor"}, DefaultRole: "executor"},
			{ParticipantID: "rev", AgentID: "agent-r", Roles: []string{"reviewer"}, DefaultRole: "reviewer"},
		},
		Roles: []workbridgev1.AssemblyRole{
			{Key: "coordinator", Workspace: workbridgev1.WorkspaceNone, Duty: true},
			{Key: "executor", Workspace: workbridgev1.WorkspaceWrite, ReviewBy: "reviewer"},
			{Key: "reviewer", Workspace: workbridgev1.WorkspaceRead},
		},
	}
}

// assemblyRig wires RegisterAssembly over the rig of the package, a fake source and a fake folder store.
func assemblyRig(t *testing.T, resp workbridgev1.AssemblyResponse) (*RegisterAssembly, *rig, *fakeAssemblies, *memFolders, folderRig) {
	t.Helper()
	r := newRig()
	src := &fakeAssemblies{resp: resp}
	folders := newMemFolders()
	folders.store = r.st
	fr := newFolderRig(t)
	return NewRegisterAssembly(src, r.reg, r.st, folders, fr.policy), r, src, folders, fr
}

func TestRegisterAssemblyCopiesEffectiveParticipantRoleGrants(t *testing.T) {
	asm := developmentAssembly()
	asm.Participants[1].RoleGrants = []workbridgev1.AssemblyRoleGrant{{
		Key: "executor", Workspace: workbridgev1.WorkspaceRead,
		Capabilities: []string{"mcp:devops:status", workbridgev1.CapabilityWorkspaceRead},
	}}
	w, _, err := workOfAssembly(asm, RegisterAssemblyRequest{WorkID: testWorkID, OwnerID: "owner", Revision: "asm-9"})
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Participants[1].RoleGrants) != 1 || w.Participants[1].RoleGrants[0].Workspace != workbridgev1.WorkspaceRead ||
		!reflect.DeepEqual(w.Participants[1].RoleGrants[0].Capabilities, asm.Participants[1].RoleGrants[0].Capabilities) {
		t.Fatalf("participant grant not copied: %+v", w.Participants[1].RoleGrants)
	}
	if w.Participants[1].RoleGrants[0].Capabilities == nil || w.Participants[0].RoleGrants != nil {
		t.Fatalf("known and unknown grant metadata collapsed: %+v", w.Participants)
	}
	asm.Participants[1].RoleGrants[0].Capabilities[0] = "mcp:devops:changed"
	if got := w.Participants[1].RoleGrants[0].Capabilities[0]; got != "mcp:devops:status" {
		t.Fatalf("work configuration shares assembly grant input: %q", got)
	}
	if work.MaxRoleGrantCapabilities != workbridgev1.MaxCapabilities || work.MaxRoleGrantCapabilityBytes != workbridgev1.MaxCapabilityBytes {
		t.Fatalf("domain grant bounds = %d/%d, wire bounds = %d/%d", work.MaxRoleGrantCapabilities, work.MaxRoleGrantCapabilityBytes, workbridgev1.MaxCapabilities, workbridgev1.MaxCapabilityBytes)
	}
}

// TestRegisterAssemblyBuildsTheWorkAndKeepsThePathLocal checks item 5 and the rule that the folder path reaches no
// state, receipt or journal text: the work has the roles, the default roles, the policy and the revision of the
// assembly, and the folder is stored with its real path and the widest mode of the roles.
func TestRegisterAssemblyBuildsTheWorkAndKeepsThePathLocal(t *testing.T) {
	uc, r, src, folders, fr := assemblyRig(t, developmentAssembly())
	ctx := context.Background()
	proj := filepath.Join(fr.home, "proj")
	link := filepath.Join(fr.root, "alias")
	if err := os.Symlink(proj, link); err != nil {
		t.Fatal(err)
	}
	req := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-9", Workspace: link}
	res, err := uc.Execute(ctx, req)
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("register: applied=%v err=%v", res.Receipt.Applied, err)
	}
	st := r.st.states[testWorkID]
	want := work.Work{
		ID: testWorkID, OwnerID: "owner", RepresentativeID: "lead", ConfigRevision: "asm-9",
		Participants: []work.Participant{
			{ID: "lead", AgentID: "agent-l", Roles: []string{"coordinator"}, DefaultRole: "coordinator"},
			{ID: "dev", AgentID: "agent-d", Roles: []string{"executor"}, DefaultRole: "executor"},
			{ID: "rev", AgentID: "agent-r", Roles: []string{"reviewer"}, DefaultRole: "reviewer"},
		},
		Limits: work.Limits{MaxParallelPerParticipant: DefaultMaxParallelPerParticipant, MaxAttempts: DefaultMaxAttempts, MaxReviewRounds: 2},
		Roles:  []work.RoleSpec{{Key: "coordinator", Duty: true}, {Key: "executor", ReviewBy: "reviewer"}, {Key: "reviewer"}},
	}
	if !reflect.DeepEqual(st.Work, want) {
		t.Fatalf("work = %+v\nwant %+v", st.Work, want)
	}
	if folders.paths[testWorkID] != proj || folders.modes[testWorkID] != workbridgev1.WorkspaceWrite {
		t.Fatalf("folder = %q %q, want the real path and write", folders.paths[testWorkID], folders.modes[testWorkID])
	}
	for what, v := range map[string]any{"state": st, "receipt": res.Receipt, "outbox": r.box.pending} {
		raw, _ := json.Marshal(v)
		if strings.Contains(string(raw), fr.root) {
			t.Errorf("the %s names the folder path: %s", what, raw)
		}
	}

	again, err := uc.Execute(ctx, req)
	if err != nil || !again.Receipt.Replayed || src.calls != 2 {
		t.Fatalf("repeat: replayed=%v calls=%d err=%v", again.Receipt.Replayed, src.calls, err)
	}
}

// TestRegisterAssemblyStoresTheFolderWithTheRegistration checks that the folder of a new work is stored with its
// registration, so the delivery of the registration, which reads the mode, never sees a work without its folder.
func TestRegisterAssemblyStoresTheFolderWithTheRegistration(t *testing.T) {
	uc, r, _, folders, fr := assemblyRig(t, developmentAssembly())
	if _, err := uc.Execute(context.Background(), RegisterAssemblyRequest{
		WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-9", Workspace: filepath.Join(fr.home, "proj"),
	}); err != nil {
		t.Fatal(err)
	}
	_, registered := r.st.states[testWorkID]
	if !registered || folders.modes[testWorkID] != workbridgev1.WorkspaceWrite || len(r.box.pending) != 1 {
		t.Fatalf("registered=%v mode=%q outbox=%d, want the registration, its folder and one request", registered, folders.modes[testWorkID], len(r.box.pending))
	}
}

// TestRegisterAssemblyRefusals checks that a refused folder, a failed fetch, an answer for another revision and a
// conflicting registration register nothing and leave the folder store as it was.
func TestRegisterAssemblyRefusals(t *testing.T) {
	ctx := context.Background()
	t.Run("home directory", func(t *testing.T) {
		uc, r, _, folders, fr := assemblyRig(t, developmentAssembly())
		_, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "c1", OwnerID: "o", Revision: "a", Workspace: fr.home})
		var fe *FolderError
		if !errors.As(err, &fe) || fe.Reason != FolderHome || len(r.st.states) != 0 || len(folders.modes) != 0 {
			t.Fatalf("err=%v states=%d folders=%d", err, len(r.st.states), len(folders.modes))
		}
	})
	t.Run("fetch fails", func(t *testing.T) {
		uc, r, src, _, _ := assemblyRig(t, developmentAssembly())
		src.err = errors.New("core unreachable")
		if _, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "c1", OwnerID: "o", Revision: "a"}); err == nil || len(r.st.states) != 0 {
			t.Fatalf("err=%v states=%d", err, len(r.st.states))
		}
	})
	t.Run("another revision", func(t *testing.T) {
		resp := developmentAssembly()
		resp.Revision = "other"
		uc, r, _, _, _ := assemblyRig(t, resp)
		if _, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "c1", OwnerID: "o", Revision: "a"}); err == nil || len(r.st.states) != 0 {
			t.Fatalf("err=%v states=%d", err, len(r.st.states))
		}
	})
	t.Run("unknown folder mode", func(t *testing.T) {
		resp := developmentAssembly()
		resp.Roles[1].Workspace = "root"
		uc, r, _, _, _ := assemblyRig(t, resp)
		if _, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "c1", OwnerID: "o", Revision: "a"}); err == nil || len(r.st.states) != 0 {
			t.Fatalf("err=%v states=%d", err, len(r.st.states))
		}
	})
	t.Run("work registered with another configuration", func(t *testing.T) {
		uc, r, _, folders, fr := assemblyRig(t, developmentAssembly())
		same := testWork()
		same.ConfigRevision = "asm-9"
		if res, err := r.reg.Execute(ctx, RegisterWorkRequest{CommandID: "register-1", Origin: threadcore.OriginSystem, Work: same}); err != nil || !res.Receipt.Applied {
			t.Fatalf("register: %v", err)
		}
		before := r.st.states[testWorkID].Work
		_, err := uc.Execute(ctx, RegisterAssemblyRequest{
			WorkID: testWorkID, CommandID: "c2", OwnerID: "owner", Revision: "asm-9", Workspace: filepath.Join(fr.home, "proj"),
		})
		if !errors.Is(err, work.ErrConflict) || !reflect.DeepEqual(r.st.states[testWorkID].Work, before) || len(folders.modes) != 0 {
			t.Fatalf("err=%v folders=%d", err, len(folders.modes))
		}
	})
}

// TestRegisterAssemblyModeFollowsTheRoles checks that the folder mode is the widest the roles ask for, and that a path is
// ignored when no role uses a folder.
func TestRegisterAssemblyModeFollowsTheRoles(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		modes []string
		want  string
	}{
		"read":  {[]string{"none", "read"}, workbridgev1.WorkspaceRead},
		"write": {[]string{"read", "write", "none"}, workbridgev1.WorkspaceWrite},
		"none":  {[]string{"none", ""}, workbridgev1.WorkspaceNone},
	} {
		t.Run(name, func(t *testing.T) {
			resp := developmentAssembly()
			for i := range resp.Roles {
				resp.Roles[i].Workspace = c.modes[i%len(c.modes)]
			}
			uc, _, _, folders, fr := assemblyRig(t, resp)
			if _, err := uc.Execute(ctx, RegisterAssemblyRequest{
				WorkID: testWorkID, CommandID: "c1", OwnerID: "owner", Revision: "a", Workspace: filepath.Join(fr.home, "proj"),
			}); err != nil {
				t.Fatal(err)
			}
			if folders.modes[testWorkID] != "" && c.want == workbridgev1.WorkspaceNone && folders.paths[testWorkID] != "" {
				t.Fatalf("a path was kept for a work without a folder mode")
			}
			if got := folders.modes[testWorkID]; got != c.want {
				t.Fatalf("mode = %q, want %q", got, c.want)
			}
		})
	}
}

type assemblyPolicyHistoryStore struct {
	*memStore
	history   []workstate.ServicePolicyRegistration
	revisions []string
}

func (s *assemblyPolicyHistoryStore) RegistrationReplayLimits(_ context.Context, workID, commandID string) (workstate.Receipt, []work.Limits, error) {
	return s.receipts[receiptKey(workID, commandID)], []work.Limits{{}}, nil
}

func (s *assemblyPolicyHistoryStore) PolicyRegistrationHistory(context.Context, string) ([]workstate.ServicePolicyRegistration, error) {
	return append([]workstate.ServicePolicyRegistration(nil), s.history...), nil
}

func (s *assemblyPolicyHistoryStore) WorkConfigRevisions(context.Context, string) ([]string, error) {
	return append([]string(nil), s.revisions...), nil
}

func TestRegisterAssemblyKeepsLegacyReceiptAndRejectsHistoricalPolicyRevision(t *testing.T) {
	ctx := context.Background()
	uc, r, src, _, fr := assemblyRig(t, developmentAssembly())
	workspace := filepath.Join(fr.home, "proj")
	first := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-asm-0", OwnerID: "owner", Revision: "asm-0", Workspace: workspace}
	firstResult, err := uc.Execute(ctx, first)
	if err != nil || !firstResult.Receipt.Applied {
		t.Fatalf("register asm-0: %+v err=%v", firstResult.Receipt, err)
	}

	// The folder receipt keeps the pre-policy fingerprint shape: embedded registration input, folder token and mode.
	asm := developmentAssembly()
	asm.Revision = "asm-0"
	w, mode, err := workOfAssembly(asm, first)
	if err != nil {
		t.Fatal(err)
	}
	legacyInput := work.RegisterWorkInput{CommandRef: first.CommandID, Origin: threadcore.OriginHuman, Work: w}
	legacyPayload := struct {
		work.RegisterWorkInput
		FolderToken string
		FolderMode  string
	}{
		RegisterWorkInput: legacyInput,
		FolderToken:       "token:" + workspace,
		FolderMode:        mode,
	}
	legacyFingerprint, err := fingerprint("RegisterWork", legacyPayload)
	if err != nil || firstResult.Receipt.Fingerprint != legacyFingerprint {
		t.Fatalf("folder registration fingerprint changed: got %q want legacy %q err=%v", firstResult.Receipt.Fingerprint, legacyFingerprint, err)
	}
	r.confirmRegistrations(t)

	second := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-asm-1", OwnerID: "owner", Revision: "asm-1"}
	src.mu.Lock()
	src.resp = secondRevision()
	src.mu.Unlock()
	if _, err := uc.Execute(ctx, second); err != nil {
		t.Fatalf("register asm-1: %v", err)
	}
	r.confirmRegistrations(t)

	current, err := r.st.Load(ctx, testWorkID)
	if err != nil {
		t.Fatal(err)
	}
	policyWork := current.Work
	policyWork.ConfigRevision = "policy-120"
	policyWork.Limits.CooperatorTurnsPerHour = 120
	if _, err := r.reg.Execute(ctx, RegisterWorkRequest{CommandID: "register-policy-120", Origin: threadcore.OriginHuman, Work: policyWork, Reconfigure: true}); err != nil {
		t.Fatalf("apply confirmed policy state: %v", err)
	}
	r.confirmRegistrations(t)
	// A real matching policy ACK updates this field atomically; the assembly harness has no policy adapter.
	confirmed := r.st.states[testWorkID]
	confirmed.Work.Limits.CooperatorTurnsPerHour = 120
	r.st.states[testWorkID] = confirmed

	policyStore := &assemblyPolicyHistoryStore{
		memStore:  r.st,
		revisions: []string{"asm-0", "asm-1", "policy-120"},
	}
	uc.store = policyStore
	uc.register = NewRegisterWork(policyStore)
	uc.folders.(*memFolders).guardReader = policyStore
	src.mu.Lock()
	src.resp = developmentAssembly()
	src.resp.Participants[1].RoleGrants = []workbridgev1.AssemblyRoleGrant{{
		Key: "executor", Workspace: workbridgev1.WorkspaceRead,
		Capabilities: []string{workbridgev1.CapabilityWorkspaceRead},
	}}
	src.mu.Unlock()

	// A historical receipt remains an exact replay even though both the acknowledged cap and grant encoding changed.
	replay, err := uc.Execute(ctx, first)
	if err != nil || !replay.Receipt.Replayed || replay.Receipt.Fingerprint != legacyFingerprint {
		t.Fatalf("exact historical command replay: receipt=%+v err=%v", replay.Receipt, err)
	}
	changed := first
	changed.MaxAttempts = 4
	if _, err := uc.Execute(ctx, changed); !errors.Is(err, workstate.ErrFingerprintMismatch) {
		t.Fatalf("changed arguments under the old command id = %v, want fingerprint conflict", err)
	}

	before := r.st.states[testWorkID]
	staleNewCommand := first
	staleNewCommand.CommandID = "register-asm-0-again"
	// Simulate Core ACK arriving after command preparation but before the transactional folder guard runs.
	uc.folders.(*memFolders).beforeApply = func() {
		policyStore.history = []workstate.ServicePolicyRegistration{{
			Revision: "policy-120",
			Change:   workstate.ServicePolicyChange{PreviousRevision: "asm-1", PreviousPolicyDigest: "sha256:" + strings.Repeat("a", 64), CooperatorTurnsPerHour: 120},
			Digest:   "sha256:" + strings.Repeat("b", 64),
		}}
	}
	if _, err := uc.Execute(ctx, staleNewCommand); !errors.Is(err, ErrHistoricalPolicyRevision) {
		t.Fatalf("new command reactivated a revision before the policy update: %v", err)
	}
	after := r.st.states[testWorkID]
	if after.Work.ConfigRevision != "policy-120" || after.Work.Limits.CooperatorTurnsPerHour != 120 || !reflect.DeepEqual(after, before) {
		t.Fatal("historical command refusal changed current policy state or history")
	}
}

func TestSameCurrentAssemblyPreparationCannotRaceConfirmedPolicy(t *testing.T) {
	ctx := context.Background()
	uc, r, _, folders, _ := assemblyRig(t, developmentAssembly())
	first := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "first", OwnerID: "owner", Revision: "asm-1"}
	if _, err := uc.Execute(ctx, first); err != nil {
		t.Fatal(err)
	}
	r.confirmRegistrations(t)
	history := &assemblyPolicyHistoryStore{memStore: r.st, revisions: []string{"asm-1"}}
	uc.store, uc.register, folders.guardReader = history, NewRegisterWork(history), history
	var expected work.State
	folders.beforeApply = func() {
		current := r.st.states[testWorkID].Work
		current.ConfigRevision = "policy-120"
		if _, err := r.reg.Execute(ctx, RegisterWorkRequest{CommandID: "policy-during-preparation", Origin: threadcore.OriginHuman, Work: current, Reconfigure: true}); err != nil {
			t.Fatal(err)
		}
		r.confirmRegistrations(t)
		expected = r.st.states[testWorkID]
		expected.Work.Limits.CooperatorTurnsPerHour = 120
		r.st.states[testWorkID] = expected
		history.revisions = append(history.revisions, "policy-120")
		history.history = []workstate.ServicePolicyRegistration{{Revision: "policy-120", Digest: "sha256:" + strings.Repeat("b", 64)}}
	}
	first.CommandID = "same-current-prepared-before-policy"
	if _, err := uc.Execute(ctx, first); !errors.Is(err, ErrHistoricalPolicyRevision) {
		t.Fatalf("same-current preparation raced policy ACK: %v", err)
	}
	if !reflect.DeepEqual(r.st.states[testWorkID], expected) {
		t.Fatal("racing historical assembly changed the confirmed policy state")
	}
	if _, found := r.st.receipts[receiptKey(testWorkID, first.CommandID)]; found {
		t.Fatal("transaction guard refusal wrote a command receipt")
	}
}

func TestLegacyEmptyRevisionHistoryCannotOvertakeQueuedRegistration(t *testing.T) {
	ctx := context.Background()
	uc, r, _, folders, _ := assemblyRig(t, developmentAssembly())
	req := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "first", OwnerID: "owner", Revision: "asm-1"}
	if _, err := uc.Execute(ctx, req); err != nil {
		t.Fatal(err)
	}
	before := r.st.states[testWorkID]
	// Supported old journals have no projection payload, so their configuration history is empty even for an
	// existing Work. Its undelivered registration must still hold a new revision.
	history := &assemblyPolicyHistoryStore{memStore: r.st}
	uc.store, uc.register, folders.guardReader = history, NewRegisterWork(history), history
	req.CommandID, req.Revision = "overtake-old-registration", "asm-2"
	if _, err := uc.Execute(ctx, req); !errors.Is(err, ErrRegistrationPending) {
		t.Fatalf("empty legacy history bypassed queued registration guard: %v", err)
	}
	if !reflect.DeepEqual(r.st.states[testWorkID], before) {
		t.Fatal("queued legacy registration was replaced")
	}
	if _, found := r.st.receipts[receiptKey(testWorkID, req.CommandID)]; found {
		t.Fatal("refused legacy reconfiguration wrote a receipt")
	}
}
