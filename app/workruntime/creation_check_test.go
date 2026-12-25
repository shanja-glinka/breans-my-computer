package workruntime

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// TestCapabilityCheck checks the roles of a revision against the capabilities and the provider logins Core handed out
// with the creation.
func TestCapabilityCheck(t *testing.T) {
	// host builds a reading with the capabilities known and the login reading as given.
	host := func(caps []string, loginKnown bool, required, loggedIn []string) ports.HostCapabilities {
		return ports.HostCapabilities{Known: true, Names: caps, LoginKnown: loginKnown, Required: required, LoggedIn: loggedIn}
	}
	both := []string{"workspace.read", "workspace.write"}
	cases := []struct {
		name    string
		asm     workbridgev1.AssemblyResponse
		host    ports.HostCapabilities
		want    string
		unknown bool
	}{
		{"no folder role, login known, no provider", chatAssembly(), host(nil, true, nil, nil), "", false},
		{"no folder role, capabilities unknown", chatAssembly(), ports.HostCapabilities{LoginKnown: true}, "", false},
		{"known with both", developmentAssembly(), host(both, true, []string{"claude"}, []string{"claude"}), "", false},
		{"write missing", developmentAssembly(), host([]string{"workspace.read"}, true, nil, nil), workbridgev1.CreationFailCapabilityMissing, false},
		{"read missing", developmentAssembly(), host([]string{"workspace.write"}, true, nil, nil), workbridgev1.CreationFailCapabilityMissing, false},
		{"known and empty", developmentAssembly(), host([]string{}, true, nil, nil), workbridgev1.CreationFailCapabilityMissing, false},
		{"capabilities unknown waits", developmentAssembly(), ports.HostCapabilities{LoginKnown: true}, "", true},
		{"login unknown waits", chatAssembly(), host(nil, false, []string{"claude"}, []string{"claude"}), "", true},
		{"login unknown waits even with nothing required", chatAssembly(), host(nil, false, nil, nil), "", true},
		// A mixed team is built when the computer has a login for one of its providers: the runs of the other wait (F-023).
		{"one of two providers logged in", chatAssembly(), host(nil, true, []string{"claude", "codex"}, []string{"claude"}), "", false},
		{"none of two providers logged in", chatAssembly(), host(nil, true, []string{"claude", "codex"}, []string{"extra"}), workbridgev1.CreationFailProviderLogin, false},
		{"nobody logged in", chatAssembly(), host(nil, true, []string{"codex"}, nil), workbridgev1.CreationFailProviderLogin, false},
		{"all logged in", chatAssembly(), host(nil, true, []string{"claude", "codex"}, []string{"codex", "claude", "extra"}), "", false},
		{"capability missing wins over login", developmentAssembly(), host([]string{"workspace.read"}, true, []string{"codex"}, nil), workbridgev1.CreationFailCapabilityMissing, false},
	}
	// The team of a pool (K25): the answer carries the effective modes, so a writing role whose holders only read needs
	// the read capability alone, and one whose holders have no skills needs none.
	team := func(role, grant string) workbridgev1.AssemblyResponse {
		return workbridgev1.AssemblyResponse{
			Roles: []workbridgev1.AssemblyRole{{Key: "implementer", Workspace: role}},
			Participants: []workbridgev1.AssemblyParticipant{{
				ParticipantID: "a1", AgentID: "a1", Roles: []string{"implementer"}, DefaultRole: "implementer",
				RoleGrants: []workbridgev1.AssemblyRoleGrant{{Key: "implementer", Workspace: grant}},
			}},
		}
	}
	cases = append(cases, []struct {
		name    string
		asm     workbridgev1.AssemblyResponse
		host    ports.HostCapabilities
		want    string
		unknown bool
	}{
		{"team reads under a writing role: read is enough", team("read", "read"), host([]string{"workspace.read"}, true, nil, nil), "", false},
		{"team reads: write alone does not cover read", team("read", "read"), host([]string{"workspace.write"}, true, nil, nil), workbridgev1.CreationFailCapabilityMissing, false},
		{"team without folder skills needs nothing", team("none", "none"), host([]string{}, true, nil, nil), "", false},
		{"a grant wider than its role is still needed", team("read", "write"), host([]string{"workspace.read"}, true, nil, nil), workbridgev1.CreationFailCapabilityMissing, false},
	}...)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, err := NewCapabilityCheck().CheckCreation(context.Background(), tc.asm, tc.host)
			if code != tc.want || errors.Is(err, ports.ErrCapabilitiesUnknown) != tc.unknown || (err != nil) != tc.unknown {
				t.Fatalf("code %q err %v; want %q unknown=%v", code, err, tc.want, tc.unknown)
			}
		})
	}
}

// TestCreationUsesTheCapabilitiesOfTheCreation checks the check inside the creation: a known list without the capability
// is failed with capability_missing and nothing is built even though the folder was chosen; an unknown list waits with
// no report; a known list with the capability builds the work.
func TestCreationUsesTheCapabilitiesOfTheCreation(t *testing.T) {
	c := newCreationRig(t, developmentAssembly())
	uc := NewCreateFromRevision(c.src, NewRegisterAssembly(c.src, c.reg, c.st, c.folders, c.fr.policy), c.folders, NewCapabilityCheck())
	c.proc = NewProcessCreation(c.memo, c.memo, c.st, uc, c.creation, c.reporter)
	if err := c.folders.SetFolder(context.Background(), testWorkID, filepath.Join(c.fr.home, "proj"), workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	attempt := func(n int64, known bool, names ...string) ports.WorkCreation {
		cr := creationAttempt(n)
		cr.CapabilitiesKnown, cr.Capabilities = known, names
		cr.LoginKnown = true
		return cr
	}
	if res := c.run(t, attempt(1, true, "workspace.read")); res.Outcome != CreationFailed || res.Code != workbridgev1.CreationFailCapabilityMissing {
		t.Fatalf("known without the capability: %+v", res)
	}
	if len(c.st.states) != 0 || len(c.box.pending) != 0 || len(c.reporter.failures) != 1 {
		t.Fatalf("built %d works, %d requests, %d reports", len(c.st.states), len(c.box.pending), len(c.reporter.failures))
	}
	if _, err := c.proc.Execute(context.Background(), attempt(2, false), "owner"); !errors.Is(err, ports.ErrCapabilitiesUnknown) {
		t.Fatalf("unknown capabilities: err %v", err)
	}
	if len(c.st.states) != 0 || len(c.reporter.failures) != 1 {
		t.Fatalf("unknown capabilities built %d works or reported (%d reports)", len(c.st.states), len(c.reporter.failures))
	}
	if res := c.run(t, attempt(2, true, "workspace.read", "workspace.write")); res.Outcome != CreationBuilt {
		t.Fatalf("known with the capability: %+v", res)
	}
}

// TestAssemblyFolderModesOfATeamDecideTheWorkFolder checks that the folder a work asks for is the widest effective mode
// of the roles and of the participants' grants: a team that only reads asks for read, one without skills for none.
func TestAssemblyFolderModesOfATeamDecideTheWorkFolder(t *testing.T) {
	mk := func(role, grant string) workbridgev1.AssemblyResponse {
		return workbridgev1.AssemblyResponse{
			RepresentativeID: "a1",
			Roles:            []workbridgev1.AssemblyRole{{Key: "implementer", Workspace: role}},
			Participants: []workbridgev1.AssemblyParticipant{{
				ParticipantID: "a1", AgentID: "a1", Roles: []string{"implementer"}, DefaultRole: "implementer",
				RoleGrants: []workbridgev1.AssemblyRoleGrant{{Key: "implementer", Workspace: grant}},
			}},
		}
	}
	for _, tc := range []struct{ role, grant, want string }{
		{"read", "read", workbridgev1.WorkspaceRead},
		{"none", "none", workbridgev1.WorkspaceNone},
		{"read", "write", workbridgev1.WorkspaceWrite},
	} {
		_, mode, err := workOfAssembly(mk(tc.role, tc.grant), RegisterAssemblyRequest{WorkID: "w", OwnerID: "o", Revision: "r"})
		if err != nil || mode != tc.want {
			t.Errorf("role %s grant %s: mode %q, %v; want %q", tc.role, tc.grant, mode, err, tc.want)
		}
	}
	if _, _, err := workOfAssembly(mk("none", "admin"), RegisterAssemblyRequest{WorkID: "w", OwnerID: "o", Revision: "r"}); err == nil {
		t.Error("an unknown mode in a participant grant must be refused")
	}
}
