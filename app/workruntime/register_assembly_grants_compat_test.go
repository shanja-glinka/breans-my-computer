package workruntime

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

func TestRegisterAssemblyReplaysPreGrantReceipts(t *testing.T) {
	for _, tc := range []struct {
		name        string
		folder      bool
		reconfigure bool
	}{
		{name: "initial"},
		{name: "initial with folder", folder: true},
		{name: "reconfiguration", folder: true, reconfigure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			uc, r, src, folders, fr := assemblyRig(t, developmentAssembly())
			history := &assemblyPolicyHistoryStore{memStore: r.st}
			uc.store, uc.register, folders.guardReader = history, NewRegisterWork(history), history
			if tc.reconfigure {
				if _, err := uc.Execute(ctx, RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "bootstrap", OwnerID: "owner", Revision: "asm-0"}); err != nil {
					t.Fatal(err)
				}
				r.confirmRegistrations(t)
				history.revisions = []string{"asm-0"}
			}
			req := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "legacy", OwnerID: "owner", Revision: "asm-1"}
			if tc.folder {
				req.Workspace = filepath.Join(fr.home, "proj")
			}
			first, err := uc.Execute(ctx, req)
			if err != nil || !first.Receipt.Applied {
				t.Fatalf("pre-grant registration: receipt=%+v err=%v", first.Receipt, err)
			}
			r.confirmRegistrations(t)
			history.revisions = append(history.revisions, "asm-1")
			before := r.st.states[testWorkID]
			pending := slices.Clone(r.box.pending)
			receiptCount := len(r.st.receipts)
			src.resp.Participants[1].RoleGrants = []workbridgev1.AssemblyRoleGrant{{
				Key: "executor", Workspace: workbridgev1.WorkspaceRead,
				Capabilities: []string{workbridgev1.CapabilityWorkspaceRead},
			}}

			got, err := uc.Execute(ctx, req)
			want := first.Receipt
			want.Replayed = true
			if err != nil || got.Receipt != want {
				t.Fatalf("exact pre-grant replay: receipt=%+v want=%+v err=%v", got.Receipt, want, err)
			}
			if r.st.receipts[receiptKey(testWorkID, req.CommandID)] != first.Receipt || len(r.st.receipts) != receiptCount {
				t.Fatal("replay rewrote the original receipt")
			}
			assertUnchanged := func() {
				t.Helper()
				if !reflect.DeepEqual(r.st.states[testWorkID], before) || !reflect.DeepEqual(r.box.pending, pending) {
					t.Fatal("compatibility replay changed stored unknown grants, state, events or outbox")
				}
			}
			assertUnchanged()

			fresh := req
			fresh.CommandID = "same-revision-new-command"
			if res, err := uc.Execute(ctx, fresh); err != nil || !res.Receipt.Applied || res.Receipt.Replayed {
				t.Fatalf("same-revision no-op: receipt=%+v err=%v", res.Receipt, err)
			}
			assertUnchanged()
			for _, change := range []func(*RegisterAssemblyRequest){
				func(r *RegisterAssemblyRequest) { r.MaxAttempts = 4 },
				func(r *RegisterAssemblyRequest) { r.OwnerID = "another-owner" },
				func(r *RegisterAssemblyRequest) { r.Revision = "asm-2" },
			} {
				changed := req
				change(&changed)
				if _, err := uc.Execute(ctx, changed); !errors.Is(err, workstate.ErrFingerprintMismatch) {
					t.Fatalf("changed original arguments %+v: %v", changed, err)
				}
			}
			assertUnchanged()
		})
	}
}

func TestRegisterAssemblyKnownGrantReceiptsRemainStrict(t *testing.T) {
	ctx := context.Background()
	asm := developmentAssembly()
	asm.Participants[1].RoleGrants = []workbridgev1.AssemblyRoleGrant{{
		Key: "executor", Workspace: workbridgev1.WorkspaceRead,
		Capabilities: []string{workbridgev1.CapabilityWorkspaceRead},
	}}
	uc, r, src, folders, _ := assemblyRig(t, asm)
	history := &assemblyPolicyHistoryStore{memStore: r.st}
	uc.store, uc.register, folders.guardReader = history, NewRegisterWork(history), history
	req := RegisterAssemblyRequest{WorkID: testWorkID, CommandID: "known", OwnerID: "owner", Revision: "asm-1"}
	first, err := uc.Execute(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	r.confirmRegistrations(t)
	history.revisions = []string{"asm-1"}
	if res, err := uc.Execute(ctx, req); err != nil || !res.Receipt.Replayed || res.Receipt.Fingerprint != first.Receipt.Fingerprint {
		t.Fatalf("known exact replay: receipt=%+v err=%v", res.Receipt, err)
	}
	before := r.st.states[testWorkID]
	for _, grants := range [][]workbridgev1.AssemblyRoleGrant{
		{{Key: "executor", Workspace: workbridgev1.WorkspaceRead, Capabilities: []string{"mcp:devops:changed", workbridgev1.CapabilityWorkspaceRead}}},
		nil,
	} {
		src.resp.Participants[1].RoleGrants = grants
		if _, err := uc.Execute(ctx, req); !errors.Is(err, workstate.ErrFingerprintMismatch) {
			t.Fatalf("changed known grants %+v: %v, want fingerprint conflict", grants, err)
		}
	}
	if !reflect.DeepEqual(r.st.states[testWorkID], before) || r.st.receipts[receiptKey(testWorkID, req.CommandID)] != first.Receipt {
		t.Fatal("known-grant refusal changed the state or original receipt")
	}
}
