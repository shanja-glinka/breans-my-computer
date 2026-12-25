package workruntime

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// sentBody is what a bridge would put into the body of a submit: the revision, the role and the data layer of the
// snapshot frozen with the attempt.
type sentBody struct {
	Revision, Role, Context string
	Schema                  bool
}

// bridgeProbe is an executor that, like the work bridge, builds the body of every submit from the snapshot the store
// holds for the attempt, and never from the current configuration of the work.
type bridgeProbe struct {
	*fakeExecutor
	st   *memStore
	sent []sentBody
}

// Start records the body of the submit and then behaves as the fake executor does.
func (b *bridgeProbe) Start(ctx context.Context, req work.Outgoing) (workstate.ExecutionReport, error) {
	st, err := b.st.Load(ctx, req.WorkID)
	if err != nil {
		return workstate.ExecutionReport{}, err
	}
	snap, ok := st.AttemptSnapshot(req.ExecutionRequestID)
	if !ok {
		return workstate.ExecutionReport{}, errors.New("the attempt has no snapshot")
	}
	b.sent = append(b.sent, sentBody{Revision: snap.ConfigRevision, Role: snap.Role, Context: snap.Context, Schema: snap.Schema})
	return b.fakeExecutor.Start(ctx, req)
}

// secondRevision returns the assembly with a new participant, who also holds the executor role.
func secondRevision() workbridgev1.AssemblyResponse {
	resp := developmentAssembly()
	resp.Participants = append(resp.Participants, workbridgev1.AssemblyParticipant{
		ParticipantID: "ops", AgentID: "agent-o", Roles: []string{"executor"}, DefaultRole: "executor",
	})
	return resp
}

// TestReregistrationKeepsTheSnapshotOfAScheduledAttempt checks item 19 and N3 through the real path: register the
// first revision, schedule an attempt, register the second revision with the new command, and send the same attempt
// again. The body is built from the snapshot of the first revision, the work holds the second, and the second revision
// is registered with Core.
func TestReregistrationKeepsTheSnapshotOfAScheduledAttempt(t *testing.T) {
	uc, r, src, folders, fr := assemblyRig(t, developmentAssembly())
	ctx := context.Background()
	probe := &bridgeProbe{fakeExecutor: r.exec, st: r.st}
	r.deliver = NewDeliver(r.st, r.box, r.registrar, probe, r.results)
	proj := filepath.Join(fr.home, "proj")

	first := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-1", Workspace: proj}
	if res, err := uc.Execute(ctx, first); err != nil || !res.Receipt.Applied {
		t.Fatalf("register rev1: applied=%v err=%v", res.Receipt.Applied, err)
	}
	r.confirmRegistrations(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")
	r.schedule(t)
	exec := r.execOf(t, "item-1")
	frozen, ok := r.st.states[testWorkID].AttemptSnapshot(exec)
	if !ok || frozen.ConfigRevision != "asm-1" || frozen.Role != "executor" {
		t.Fatalf("snapshot of the scheduled attempt = %+v (found %v)", frozen, ok)
	}

	// The answer of the first submit is lost, so the attempt is sent again after the re-registration.
	r.exec.failStart[exec] = 1
	if res, err := r.deliver.Execute(ctx); err != nil || len(res.Failed) != 1 {
		t.Fatalf("first delivery: failed=%v err=%v", res.Failed, err)
	}

	src.mu.Lock()
	src.resp = secondRevision()
	src.mu.Unlock()
	second := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-2", OwnerID: "owner", Revision: "asm-2"}
	res, err := uc.Execute(ctx, second)
	if err != nil || !res.Receipt.Applied || res.Receipt.Replayed {
		t.Fatalf("register rev2: applied=%v replayed=%v err=%v", res.Receipt.Applied, res.Receipt.Replayed, err)
	}
	st := r.st.states[testWorkID]
	if st.Work.ConfigRevision != "asm-2" || len(st.Work.Participants) != 4 {
		t.Fatalf("the work after the re-registration = %q with %d participants", st.Work.ConfigRevision, len(st.Work.Participants))
	}
	if folders.paths[testWorkID] != proj || folders.modes[testWorkID] != workbridgev1.WorkspaceWrite {
		t.Fatalf("the folder changed to %q %q without a path in the request", folders.paths[testWorkID], folders.modes[testWorkID])
	}

	r.registrar.registered = nil
	if res, err := r.deliver.Execute(ctx); err != nil || len(res.Failed) != 0 {
		t.Fatalf("second delivery: failed=%v err=%v", res.Failed, err)
	}
	if len(probe.sent) != 2 {
		t.Fatalf("the attempt was sent %d times, want 2", len(probe.sent))
	}
	for i, body := range probe.sent {
		if body.Revision != "asm-1" || body.Role != "executor" || body.Context != frozen.Context || !body.Schema {
			t.Fatalf("send %d = revision %q role %q, want the frozen snapshot of the first revision", i, body.Revision, body.Role)
		}
		if strings.Contains(body.Context, "ops") {
			t.Fatalf("send %d carries the participant of the second revision", i)
		}
	}
	if !slices.Contains(r.registrar.registered, testWorkID) {
		t.Fatalf("the second revision was not registered with Core: %v", r.registrar.registered)
	}

	// A new attempt is scheduled with the second revision.
	r.send(t, "c2", "item-2", "ops", "and another")
	r.schedule(t)
	if snap, _ := r.st.states[testWorkID].AttemptSnapshot(r.execOf(t, "item-2")); snap.ConfigRevision != "asm-2" {
		t.Fatalf("a new attempt froze revision %q, want asm-2", snap.ConfigRevision)
	}

	// The command is idempotent: sending it again is a replay and writes nothing.
	seq := r.st.states[testWorkID].NextSeq
	again, err := uc.Execute(ctx, second)
	if err != nil || !again.Receipt.Replayed {
		t.Fatalf("repeat: replayed=%v err=%v", again.Receipt.Replayed, err)
	}
	if got := r.st.states[testWorkID].NextSeq; got != seq {
		t.Fatalf("the replay wrote events: %d -> %d", seq, got)
	}
	// The first registration is still answered from its receipt after the work moved to the second revision; Core
	// answers the first revision with its first composition.
	src.mu.Lock()
	src.resp = developmentAssembly()
	src.mu.Unlock()
	if first, err := uc.Execute(ctx, first); err != nil || !first.Receipt.Replayed {
		t.Fatalf("replay of rev1: replayed=%v err=%v", first.Receipt.Replayed, err)
	}
}

// TestReregistrationRefusesWhatWouldStrandAnUnfinishedItem checks that a revision without the participant who has an
// unfinished item is refused with the reason, and the work stays as it was.
func TestReregistrationRefusesWhatWouldStrandAnUnfinishedItem(t *testing.T) {
	uc, r, src, _, _ := assemblyRig(t, developmentAssembly())
	ctx := context.Background()
	if _, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-1"}); err != nil {
		t.Fatal(err)
	}
	r.confirmRegistrations(t)
	r.send(t, "c1", "item-1", "dev", "build the feature")

	without := developmentAssembly()
	without.Participants = slices.DeleteFunc(without.Participants, func(p workbridgev1.AssemblyParticipant) bool { return p.ParticipantID == "dev" })
	without.Roles = without.Roles[:1]
	src.mu.Lock()
	src.resp = without
	src.mu.Unlock()
	before := r.st.states[testWorkID].Work
	_, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-2", OwnerID: "owner", Revision: "asm-2"})
	if !errors.Is(err, work.ErrConflict) || !strings.Contains(err.Error(), `"dev"`) || !strings.Contains(err.Error(), "item-1") {
		t.Fatalf("err = %v, want a conflict that names the participant and the item", err)
	}
	if st := r.st.states[testWorkID]; st.Work.ConfigRevision != before.ConfigRevision || len(st.Work.Participants) != len(before.Participants) {
		t.Fatalf("the refused re-registration changed the work to %q", st.Work.ConfigRevision)
	}
}

// TestReregistrationWaitsForTheQueuedRegistration checks that a revision is not replaced while the registration of the
// current one is still queued for Core, because delivery would register the new revision only; and item 24: the repeat
// of a command that was applied before is answered from its receipt even when a later revision is queued.
func TestReregistrationWaitsForTheQueuedRegistration(t *testing.T) {
	uc, r, src, _, _ := assemblyRig(t, developmentAssembly())
	ctx := context.Background()
	first := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-1", OwnerID: "owner", Revision: "asm-1"}
	if _, err := uc.Execute(ctx, first); err != nil {
		t.Fatal(err)
	}
	src.mu.Lock()
	src.resp = secondRevision()
	src.mu.Unlock()
	second := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "register-2", OwnerID: "owner", Revision: "asm-2"}
	if _, err := uc.Execute(ctx, second); !errors.Is(err, ErrRegistrationPending) {
		t.Fatalf("err = %v, want ErrRegistrationPending", err)
	}
	if st := r.st.states[testWorkID]; st.Work.ConfigRevision != "asm-1" {
		t.Fatalf("the refused re-registration changed the revision to %q", st.Work.ConfigRevision)
	}
	r.confirmRegistrations(t)
	if res, err := uc.Execute(ctx, second); err != nil || !res.Receipt.Applied {
		t.Fatalf("after the delivery: applied=%v err=%v", res.Receipt.Applied, err)
	}

	// The second revision is registered and its request is queued. The first command repeated now is a replay.
	src.mu.Lock()
	src.resp = developmentAssembly()
	src.mu.Unlock()
	res, err := uc.Execute(ctx, first)
	if err != nil || !res.Receipt.Replayed || !res.Receipt.Applied {
		t.Fatalf("repeat of rev1 with rev2 queued: replayed=%v applied=%v err=%v", res.Receipt.Replayed, res.Receipt.Applied, err)
	}
	if st := r.st.states[testWorkID]; st.Work.ConfigRevision != "asm-2" {
		t.Fatalf("the replay changed the revision to %q", st.Work.ConfigRevision)
	}
}

// TestFolderRefusedWhenTheHomeDirectoryIsUnknown checks item 18: with no home directory the folder modes stay off, for
// the registration and for the check at every run, while a work without a folder is registered as before.
func TestFolderRefusedWhenTheHomeDirectoryIsUnknown(t *testing.T) {
	uc, r, _, folders, fr := assemblyRig(t, developmentAssembly())
	ctx := context.Background()
	uc.policy = FolderPolicy{UID: fr.policy.UID, HomeUnknown: true}
	proj := filepath.Join(fr.home, "proj")

	_, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "c1", OwnerID: "owner", Revision: "asm-1", Workspace: proj})
	var fe *FolderError
	if !errors.As(err, &fe) || fe.Reason != FolderNoHome || len(r.st.states) != 0 || len(folders.modes) != 0 {
		t.Fatalf("err=%v states=%d folders=%d, want a closed refusal and nothing stored", err, len(r.st.states), len(folders.modes))
	}
	if strings.Contains(err.Error(), proj) {
		t.Fatalf("the refusal names the path: %v", err)
	}

	folders.paths["w-old"], folders.modes["w-old"] = proj, workbridgev1.WorkspaceWrite
	folders.containers["c-old"] = "w-old"
	_, err = NewWorkspace(folders, uc.policy).Execute(ctx, WorkspaceRequest{ContainerID: "c-old"})
	if !errors.As(err, &fe) || fe.Reason != FolderNoHome {
		t.Fatalf("workspace err = %v, want the home refusal", err)
	}

	res, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "c2", OwnerID: "owner", Revision: "asm-1"})
	if err != nil || !res.Receipt.Applied {
		t.Fatalf("a work without a folder: applied=%v err=%v", res.Receipt.Applied, err)
	}
}
