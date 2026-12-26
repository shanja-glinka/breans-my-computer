package workruntime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/workrole"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

type commandConsentFunc func(workbridgev1.RoleCommandBody) (workbridgev1.RoleCommandResponse, error)

func (f commandConsentFunc) RoleCommand(_ context.Context, body workbridgev1.RoleCommandBody) (workbridgev1.RoleCommandResponse, error) {
	return f(body)
}

type legacyPermitStore struct {
	*memTools
	trusted bool
}

func (s *legacyPermitStore) MarkRoleToolTrusted(_ context.Context, workID, roleKey, digest string) error {
	if workID != "work" || roleKey != "reviewer" || digest != strings.Repeat("a", 64) {
		return errors.New("unexpected legacy command identity")
	}
	s.trusted = true
	return nil
}

func TestPermitUsesLocalRefusalAndCachesOnlyTrustedLegacyCommands(t *testing.T) {
	for _, tc := range []struct {
		name       string
		foreign    *bool
		localDeny  bool
		answer     workbridgev1.RoleCommandResponse
		err        error
		permission toolPermission
		calls      int
		trusted    bool
	}{
		{name: "local refusal", foreign: new(true), localDeny: true, permission: toolLocallyRefused},
		{name: "known trusted", foreign: new(false), permission: toolPermitted},
		{name: "legacy trusted", answer: workbridgev1.RoleCommandResponse{Decision: workbridgev1.RoleCommandAllowed}, permission: toolPermitted, calls: 1, trusted: true},
		{name: "legacy foreign", answer: workbridgev1.RoleCommandResponse{Foreign: true, Decision: workbridgev1.RoleCommandAllowed}, permission: toolPermitted, calls: 1},
		{name: "legacy missing route", err: workstate.ErrRoleCommandRouteMissing, permission: toolPermitted, calls: 1},
		{name: "known foreign missing route", foreign: new(true), err: workstate.ErrRoleCommandRouteMissing, permission: toolNoConsent, calls: 1},
		{name: "legacy offline", err: errors.New("connection interrupted"), permission: toolNoConsent, calls: 1},
		{name: "legacy invalid response", answer: workbridgev1.RoleCommandResponse{Decision: "unknown"}, permission: toolNoConsent, calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tool := workstate.StoredTool{WorkID: "work", RoleKey: "reviewer", OwnerID: "owner", Digest: strings.Repeat("a", 64), Foreign: tc.foreign}
			store := &legacyPermitStore{memTools: newMemTools()}
			if tc.localDeny {
				if err := store.DecideTool(ctx, tool.OwnerID, tool.Digest, false, 1); err != nil {
					t.Fatal(err)
				}
			}
			var calls int
			consent := commandConsentFunc(func(body workbridgev1.RoleCommandBody) (workbridgev1.RoleCommandResponse, error) {
				calls++
				if body.WorkID != tool.WorkID || body.RoleKey != tool.RoleKey || body.Digest != tool.Digest {
					t.Errorf("unexpected consent request: %+v", body)
				}
				return tc.answer, tc.err
			})
			first, err := permit(ctx, store, consent, tool.OwnerID, tool)
			if first != tc.permission || err != nil || calls != tc.calls || store.trusted != tc.trusted {
				t.Fatalf("permit = %q, %v, %d remote calls, trusted = %t", first, err, calls, store.trusted)
			}
			if store.trusted {
				tool.Foreign = new(false)
			}
			_, err = permit(ctx, store, consent, tool.OwnerID, tool)
			wantCalls := 2 * tc.calls
			if tc.trusted {
				wantCalls = tc.calls
			}
			if err != nil || calls != wantCalls {
				t.Fatalf("second permit: %v, %d remote calls, want %d", err, calls, wantCalls)
			}
		})
	}
}

func TestForeignRoleToolRunsOnlyWithCurrentConsent(t *testing.T) {
	rig := newTelegramGateRig(t)
	rig.store.state.Items[0].Generation, rig.store.state.Attempts[0].Generation = 1, 1
	tool := workrole.Tool{Name: "inspect", Command: "/bin/true", Purpose: "Inspect the project.", WhenToUse: "Before hand-in."}
	if err := rig.tools.ReplaceRoleTools(t.Context(), "work", map[string][]workrole.Tool{"assistant": {tool}}, workstate.RoleToolKey{RoleKey: "assistant", Name: tool.Name}); err != nil {
		t.Fatal(err)
	}
	rig.tools.owners["work"] = "owner"
	exec := &noDecisionExec{}
	rig.uc.exec, rig.uc.home = exec, t.TempDir()
	var decision string
	var offline bool
	var requests int
	rig.uc.WithRoleCommandConsent(commandConsentFunc(func(workbridgev1.RoleCommandBody) (workbridgev1.RoleCommandResponse, error) {
		requests++
		if offline {
			return workbridgev1.RoleCommandResponse{}, errors.New("offline")
		}
		return workbridgev1.RoleCommandResponse{Foreign: true, Decision: decision}, nil
	}))
	for _, tc := range []struct {
		decision string
		offline  bool
		outcome  string
		code     string
		runs     int
	}{
		{decision: workbridgev1.RoleCommandPending, outcome: toolOutcomeRefused, code: workskillv1.CodeToolRefused},
		{decision: workbridgev1.RoleCommandAllowed, outcome: toolOutcomeOK, runs: 1},
		{decision: workbridgev1.RoleCommandRefused, outcome: toolOutcomeRefused, code: workskillv1.CodeToolRefused, runs: 1},
		{offline: true, outcome: toolOutcomeNotStarted, code: workskillv1.CodeToolUnavailable, runs: 1},
	} {
		decision, offline = tc.decision, tc.offline
		out, err := rig.uc.Call(t.Context(), telegramGateBinding(), workskillv1.ToolCall{Name: tool.Name})
		if err != nil || out.Code != tc.code || exec.runs != tc.runs || requests != len(rig.tools.calls) {
			t.Fatalf("decision %q: response %+v, error %v, runs %d, requests %d, journal %+v", decision, out, err, exec.runs, requests, rig.tools.calls)
		}
		if len(rig.tools.calls) == 0 || rig.tools.calls[len(rig.tools.calls)-1].Outcome != tc.outcome {
			t.Fatalf("decision %q: journal %+v, want outcome %q", decision, rig.tools.calls, tc.outcome)
		}
	}
}

func TestLocalRefusalTakesEffectDuringTheConsentLookup(t *testing.T) {
	ctx := t.Context()
	tool := workstate.StoredTool{WorkID: "work", RoleKey: "reviewer", OwnerID: "owner", Digest: strings.Repeat("a", 64), Foreign: new(true)}
	store := newMemTools()
	decision := workbridgev1.RoleCommandAllowed
	consent := commandConsentFunc(func(workbridgev1.RoleCommandBody) (workbridgev1.RoleCommandResponse, error) {
		if decision == workbridgev1.RoleCommandAllowed {
			if err := store.DecideTool(ctx, tool.OwnerID, tool.Digest, false, 1); err != nil {
				t.Fatal(err)
			}
		}
		return workbridgev1.RoleCommandResponse{Foreign: true, Decision: decision}, nil
	})
	if got, err := permit(ctx, store, consent, tool.OwnerID, tool); err != nil || got != toolLocallyRefused {
		t.Fatalf("permit after local refusal: %q, %v", got, err)
	}
	if err := store.DecideTool(ctx, tool.OwnerID, tool.Digest, true, 2); err != nil {
		t.Fatal(err)
	}
	decision = workbridgev1.RoleCommandPending
	if got, err := permit(ctx, store, consent, tool.OwnerID, tool); err != nil || got != toolForeignPending {
		t.Fatalf("permit after lifting the local refusal: %q, %v", got, err)
	}
}
