package main

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/workapi"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// revisedAssembly answers like staticAssembly, but the revision "asm-2" has one more executor and the revision
// "asm-gone" has no executor at all.
type revisedAssembly struct{ staticAssembly }

// Assembly returns the revision with the composition the test names by its text.
func (a revisedAssembly) Assembly(ctx context.Context, workID, revision string) (workbridgev1.AssemblyResponse, error) {
	resp, err := a.staticAssembly.Assembly(ctx, workID, revision)
	if err != nil {
		return resp, err
	}
	switch revision {
	case "asm-2":
		resp.Participants = append(resp.Participants, workbridgev1.AssemblyParticipant{
			ParticipantID: "ops", AgentID: "agent-o", Roles: []string{"executor"}, DefaultRole: "executor",
		})
	case "asm-gone":
		resp.Participants = slices.DeleteFunc(resp.Participants, func(p workbridgev1.AssemblyParticipant) bool { return p.ParticipantID == "dev" })
		resp.Roles = resp.Roles[:1]
	}
	return resp, nil
}

// confirmingRegistrar confirms every registration, as Core does for a known revision.
type confirmingRegistrar struct{}

// Register confirms the registration.
func (confirmingRegistrar) Register(context.Context, work.Work) error { return nil }

// TestReregisterWithANewRevisionFromTheCLI registers a work and registers it again with a new assembly revision: the work
// takes the revision and its new participant, keeps its folder, and the second registration is a new journal entry; a
// revision without a participant who has an unfinished item is refused with the reason.
func TestReregisterWithANewRevisionFromTheCLI(t *testing.T) {
	rig := startCore(t, revisedAssembly{})
	ctx := context.Background()
	if code, out, errOut := runCLI(t, "register", "--assembly", "asm-1", "--work", "w1", "--owner", "owner", "--workspace", "proj", "--command-id", "r1"); code != exitOK {
		t.Fatalf("register: %d %s %s", code, out, errOut)
	}
	// The registration of the first revision is still queued for Core, so the work core makes the owner wait.
	code, out, _ := runCLI(t, "register", "--assembly", "asm-2", "--work", "w1", "--owner", "owner", "--command-id", "r2")
	if resp := answerOf(t, out); code != exitRefused || resp.Error == nil || resp.Error.Code != workapi.CodeRegistrationPending {
		t.Fatalf("re-register while the first registration is queued: exit %d, %+v", code, resp.Error)
	}
	deliver := workruntime.NewDeliver(rig.store, rig.store, confirmingRegistrar{}, nil, workruntime.NewRecordResult(rig.store))
	if res, err := deliver.Execute(ctx); err != nil || len(res.Failed) != 0 {
		t.Fatalf("deliver: %+v, %v", res.Failed, err)
	}
	code, out, errOut := runCLI(t, "register", "--assembly", "asm-2", "--work", "w1", "--owner", "owner", "--command-id", "r2")
	if code != exitOK {
		t.Fatalf("re-register: %d %s %s", code, out, errOut)
	}
	if resp := answerOf(t, out); resp.Receipt == nil || !resp.Receipt.Applied || resp.Receipt.Replayed {
		t.Fatalf("re-register answer: %+v", resp.Receipt)
	}
	st, err := rig.store.Load(ctx, "w1")
	if err != nil || st.Work.ConfigRevision != "asm-2" || len(st.Work.Participants) != 4 {
		t.Fatalf("work after the re-registration: %q %d participants, %v", st.Work.ConfigRevision, len(st.Work.Participants), err)
	}
	if path, mode, ok, _ := rig.store.Folder(ctx, "w1"); !ok || mode != "write" || path != filepath.Join(rig.home, "proj") {
		t.Fatalf("folder after the re-registration: %q %q %v", path, mode, ok)
	}
	if code, out, _ := runCLI(t, "register", "--assembly", "asm-2", "--work", "w1", "--owner", "owner", "--command-id", "r2"); code != exitOK || !answerOf(t, out).Receipt.Replayed {
		t.Fatalf("the same re-registration again: exit %d, %q", code, out)
	}

	if code, _, _ := runCLI(t, "send", "--work", "w1", "--item-id", "item-1", "--to", "dev", "--message-id", "m1", "--text", "build it"); code != exitOK {
		t.Fatalf("send: exit %d", code)
	}
	if res, err := deliver.Execute(ctx); err != nil || len(res.Failed) != 0 {
		t.Fatalf("deliver the second revision: %+v, %v", res.Failed, err)
	}
	code, out, _ = runCLI(t, "register", "--assembly", "asm-gone", "--work", "w1", "--owner", "owner", "--command-id", "r3")
	resp := answerOf(t, out)
	if code != exitRefused || resp.Error == nil || resp.Error.Code != "conflict" || !strings.Contains(resp.Error.Message, "dev") || !strings.Contains(resp.Error.Message, "item-1") {
		t.Fatalf("a revision without the executor: exit %d, %+v", code, resp.Error)
	}
	if st, _ := rig.store.Load(ctx, "w1"); st.Work.ConfigRevision != "asm-2" {
		t.Fatalf("the refused re-registration changed the revision to %q", st.Work.ConfigRevision)
	}
}

// TestFolderModesStayOffWithoutAHomeDirectory checks item 18 through the CLI: when the home directory is unknown a
// registration with a folder is refused with a closed reason and registers nothing, and a registration without a folder
// works.
func TestFolderModesStayOffWithoutAHomeDirectory(t *testing.T) {
	rig := startCoreAt(t, staticAssembly{}, false)
	code, stdout, stderr := runCLI(t, "register", "--assembly", "asm-1", "--work", "w1", "--owner", "owner", "--workspace", "proj")
	resp := answerOf(t, stdout)
	if code != exitRefused || resp.Error == nil || resp.Error.Code != workapi.CodeWorkspaceUnusable || !strings.Contains(resp.Error.Message, "home_unknown") {
		t.Fatalf("exit %d, answer %+v", code, resp.Error)
	}
	if strings.Contains(stdout+stderr, rig.home) {
		t.Fatal("the output names the path")
	}
	if _, err := rig.store.Load(context.Background(), "w1"); err == nil {
		t.Fatal("a work was registered with a folder while the home directory was unknown")
	}
	if code, out, errOut := runCLI(t, "register", "--assembly", "asm-1", "--work", "w2", "--owner", "owner"); code != exitOK {
		t.Fatalf("a work without a folder: %d %s %s", code, out, errOut)
	}
}

// TestPolicyForAnUnknownHomeIsClosed checks the policy builder: an empty home directory marks the policy closed, and a
// known one lists the protected directories under it.
func TestPolicyForAnUnknownHomeIsClosed(t *testing.T) {
	if pol := policyFor("", config.WorkCoreConfig{}, 7); !pol.HomeUnknown || pol.Home != "" || pol.UID != 7 {
		t.Fatalf("policy for an unknown home = %+v", pol)
	}
	pol := policyFor("/home/u", config.WorkCoreConfig{}, 7)
	if pol.HomeUnknown || pol.Home != "/home/u" || !slices.Contains(pol.Protected, "/home/u/.ssh") {
		t.Fatalf("policy for a known home = %+v", pol)
	}
}

// TestParallelRegistrationsOfOneFolderAcceptOneThroughTheSocket sends the registrations of two works for one folder at
// the same time to the real work core: exactly one is accepted, the other one is refused as overlapping, and only the
// accepted work is registered.
func TestParallelRegistrationsOfOneFolderAcceptOneThroughTheSocket(t *testing.T) {
	rig := startCore(t, staticAssembly{})
	ids := []string{"wa", "wb", "wc", "wd"}
	codes := make([]int, len(ids))
	outs := make([]string, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			var out, errOut bytes.Buffer
			codes[i] = run(context.Background(), []string{"register", "--assembly", "asm-1", "--work", id, "--owner", "owner", "--workspace", "proj", "--command-id", "r-" + id}, &out, &errOut)
			outs[i] = out.String()
		})
	}
	wg.Wait()
	accepted := 0
	for i, code := range codes {
		switch code {
		case exitOK:
			accepted++
		case exitRefused:
			if resp := answerOf(t, outs[i]); resp.Error == nil || !strings.Contains(resp.Error.Message, "overlaps_other_work") {
				t.Errorf("%s: refused with %+v", ids[i], resp.Error)
			}
		default:
			t.Errorf("%s: exit %d, %s", ids[i], code, outs[i])
		}
	}
	registered, err := rig.store.Works(context.Background())
	if err != nil || accepted != 1 || len(registered) != 1 {
		t.Fatalf("accepted=%d registered=%v err=%v, want exactly one", accepted, registered, err)
	}
}
