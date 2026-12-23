package workleasev1

import "github.com/shanja-glinka/agent-threads/services/main/internal/wire"

// HostScopePathFormat names the signed host route that reports the current local producer scope of one provider.
const HostScopePathFormat = wire.MachinePathPrefix + "hosts/%s/work-lease:scope"

// HostScopeRequest asks the Orchestrator for the exact generations a broker instance of this host must present in sync
// and settlement for one provider login (IMPL-083 phase 4 §4.1). It grants nothing by itself.
type HostScopeRequest struct {
	wire.Header
	HostID           string `json:"hostId"`
	BrokerInstance   string `json:"brokerInstance"`
	WorkerGeneration int64  `json:"workerGeneration"`
	Provider         string `json:"provider"`
}

// Validate checks the identity fields before any store access.
func (r HostScopeRequest) Validate() error {
	if !ValidIDs(r.HostID, r.BrokerInstance, r.Provider) || r.WorkerGeneration < 1 {
		return ErrInvalid
	}
	return nil
}

// HostScopeResponse is the current scope of the provider login on the host.
type HostScopeResponse struct {
	wire.Header
	Host HostScope `json:"host"`
}

// HostAnnouncePath names the Orchestrator-to-Core route that reports the scope a host's broker was just given (IMPL-083 phase 4 L2).
const HostAnnouncePath = wire.MachinePathPrefix + "work-lease:host"

// HostAnnouncement is the local producer scope the Orchestrator has just verified for a host and handed to its broker. Core
// opens the first local route of a Work bound to that host only with this scope; the announcement grants nothing by itself.
// Core answers with the same announcement.
type HostAnnouncement struct {
	wire.Header
	Host HostScope `json:"host"`
}

// Validate requires a complete scope.
func (a HostAnnouncement) Validate() error {
	if !a.Host.Valid() {
		return ErrInvalid
	}
	return nil
}

// Matches reports whether the answer is the complete scope of the request's host, broker and worker generation.
func (a HostScopeResponse) Matches(r HostScopeRequest) bool {
	return wire.CheckVersion(a.V) == nil && a.Host.Valid() && a.Host.HostID == r.HostID &&
		a.Host.BrokerInstance == r.BrokerInstance && a.Host.WorkerGeneration == r.WorkerGeneration
}
