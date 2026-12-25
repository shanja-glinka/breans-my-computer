package workruntime

import (
	"context"
	"fmt"
	"slices"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// CapabilityCheck is the check of a creation against what Core says about this computer (IMPL-067 B5, B4 item 14):
// the capabilities it announced and the provider logins it has. Core reads them from the verified registration of the
// host and the state at Orchestrator, and hands them out with the creation. An
// assembly with a role that reads or writes a folder needs workspace.read or workspace.write, and a computer that did
// not announce it cannot build the work, so the creation fails with capability_missing instead of registering a work
// whose runs would wait for the capability. A revision that names no folder role needs nothing and is passed whatever
// Core said. When Core could not read the announcement, a creation that needs a capability waits: it is neither built
// nor failed. The capabilities of an assembly are the folder ones only: its roles name no MCP tool, so MCP capabilities
// stay checked by Core at the start of each run.
//
// The provider login is checked after the capabilities. A work may mix providers (IMPL-067 F-023, owner's decision of
// 5 November 2026), and a provider the computer has no activated login for holds only the runs of its participants
// (Core answers them provider_unavailable:<executor>), so the creation fails with provider_login_missing only when the
// computer has a login for none of the providers the roles of the assembly need: such a work could run nothing. Roles
// that need no provider need no login. Every assembly has an agent, so a creation whose login reading Core could not
// give (also a Core that predates it) waits, neither built nor failed. Only the names of providers are read; no login
// file or secret is.
type CapabilityCheck struct{}

var _ ports.CreationCheck = CapabilityCheck{}

// NewCapabilityCheck returns the check.
func NewCapabilityCheck() CapabilityCheck { return CapabilityCheck{} }

// CheckCreation returns capability_missing when a role of the assembly needs a capability that is not among the known
// capabilities of the computer, provider_login_missing when no required provider has a login there, "" when the
// computer can build the work, and an error matching ports.ErrCapabilitiesUnknown when Core did not know a reading
// that the check needs.
func (CapabilityCheck) CheckCreation(_ context.Context, asm workbridgev1.AssemblyResponse, host ports.HostCapabilities) (string, error) {
	if code, err := checkCapabilities(asm, host); err != nil || code != "" {
		return code, err
	}
	if !host.LoginKnown {
		return "", fmt.Errorf("check the provider logins: %w", ports.ErrCapabilitiesUnknown)
	}
	if len(host.Required) > 0 && !slices.ContainsFunc(host.Required, func(p string) bool { return slices.Contains(host.LoggedIn, p) }) {
		return workbridgev1.CreationFailProviderLogin, nil
	}
	return "", nil
}

// checkCapabilities compares the folder modes of the assembly, the effective ones per role and per participant
// ([assemblyFolderModes]), with the capabilities of the computer: capability_missing,
// "" when it has them all or needs none, or an error matching ports.ErrCapabilitiesUnknown when one is needed and not known.
func checkCapabilities(asm workbridgev1.AssemblyResponse, host ports.HostCapabilities) (string, error) {
	var needed []string
	for _, mode := range assemblyFolderModes(asm) {
		var name string
		switch mode {
		case workbridgev1.WorkspaceRead:
			name = workbridgev1.CapabilityWorkspaceRead
		case workbridgev1.WorkspaceWrite:
			name = workbridgev1.CapabilityWorkspaceWrite
		}
		if name != "" && !slices.Contains(needed, name) {
			needed = append(needed, name)
		}
	}
	if len(needed) == 0 {
		return "", nil
	}
	if !host.Known {
		return "", fmt.Errorf("check the assembly: %w", ports.ErrCapabilitiesUnknown)
	}
	for _, name := range needed {
		if !slices.Contains(host.Names, name) {
			return workbridgev1.CreationFailCapabilityMissing, nil
		}
	}
	return "", nil
}
