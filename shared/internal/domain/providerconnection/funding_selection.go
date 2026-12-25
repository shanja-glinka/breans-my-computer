package providerconnection

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/agent"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
)

// RuntimeResolutionMatchesRequest checks that a Core runtime is the canonical
// projection of the requested model and effort. It validates value consistency
// only; it does not grant a route or entitlement.
func RuntimeResolutionMatchesRequest(executor, requestedModel, requestedEffort, effectiveModel, effectiveEffort, reason string) bool {
	if requestedModel == "" || requestedModel != strings.TrimSpace(requestedModel) || requestedEffort != strings.TrimSpace(requestedEffort) {
		return false
	}
	catalog := agent.RuntimeCatalogForRead(agent.Executor(executor), requestedModel)
	if reason == RuntimeResolutionPlatformDefault {
		requiresPersonal, err := agent.RuntimeRequiresPersonal(catalog, agent.Executor(executor), requestedModel, requestedEffort)
		if err != nil || !requiresPersonal {
			return false
		}
		defaultModel, defaultEffort, err := agent.DefaultRuntime(agent.RuntimeCatalog(), agent.Executor(executor))
		if err != nil {
			return false
		}
		if defaultModel != effectiveModel || defaultEffort != effectiveEffort {
			entry, ok := models.Known(effectiveModel)
			if !ok || entry.State != models.StateRetired || !entry.HasRole(models.ExecutorDefault) || entry.DefaultEffort != effectiveEffort {
				return false
			}
		}
		defaultRequiresPersonal, err := agent.RuntimeRequiresPersonal(agent.RuntimeCatalogForRead(agent.Executor(executor), effectiveModel), agent.Executor(executor), effectiveModel, effectiveEffort)
		return err == nil && !defaultRequiresPersonal
	}
	if reason != "" {
		return false
	}
	model, effort, err := agent.CanonicalRuntime(catalog, agent.Executor(executor), requestedModel, requestedEffort)
	return err == nil && model == effectiveModel && effort == effectiveEffort
}

// MaxFundingEntries bounds one configuration document, not spending or agents.
const MaxFundingEntries = 100

// FundingEntry configures one exact agent/runtime and explicit compaction link.
type FundingEntry struct {
	EntryID, AgentID, Executor, Model string
	ConnectionIDs                     []string
	Bounds                            Bounds
	CompactionEntryID                 string
	PersonalHostID                    string `json:",omitempty"`
	PersonalWorkerGeneration          int64  `json:",omitempty"`
	PersonalGrantID                   string `json:",omitempty"`
	// PersonalHostMaxActive is a server-derived registered scope bound.
	PersonalHostMaxActive int32 `json:",omitempty"`
}

// FundingSelection is a server-resolved allocation from an approved category.
// Empty entry/digest fields preserve the historical single-runtime mode.
type FundingSelection struct {
	FundingEntry
	EntryDigest, PlanDigest string
}

func validConnections(ids []string) bool {
	if len(ids) == 0 {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

func (p FundingPlan) validateEntries(current bool) error {
	if len(p.Entries) == 0 {
		if p.Executor == "" || p.Model == "" || !validConnections(p.ConnectionIDs) || !validFundingRuntime(p.Executor, p.Model, current) {
			return ErrInvalid
		}
		return p.Bounds.Validate()
	}
	if len(p.Entries) > MaxFundingEntries || p.Executor != "" || p.Model != "" || len(p.ConnectionIDs) != 0 || p.Bounds != (Bounds{}) {
		return ErrInvalid
	}
	ids, keys := map[string]bool{}, map[[3]string]bool{}
	for _, e := range p.Entries {
		if (e.PersonalHostID == "") != (e.PersonalWorkerGeneration == 0) || (e.PersonalHostID == "") != (e.PersonalGrantID == "") || e.PersonalWorkerGeneration < 0 {
			return ErrInvalid
		}
		key := [3]string{e.AgentID, e.Executor, e.Model}
		if e.EntryID == "" || e.AgentID == "" || e.Executor == "" || e.Model == "" || ids[e.EntryID] || keys[key] || !validConnections(e.ConnectionIDs) || e.Bounds.Validate() != nil || e.Bounds.DurationMS > math.MaxInt64/int64(time.Millisecond) {
			return ErrInvalid
		}
		if p.WorkClass == WorkCompaction && e.CompactionEntryID != "" {
			return ErrInvalid
		}
		if !validFundingRuntime(e.Executor, e.Model, current) {
			return ErrInvalid
		}
		ids[e.EntryID], keys[key] = true, true
	}
	return nil
}

func validFundingRuntime(executor, id string, current bool) bool {
	if current {
		entry, ok := models.Current(id)
		return ok && entry.Executor == executor
	}
	entry, ok := models.Known(strings.TrimSpace(id))
	return ok && entry.Executor == executor
}

func fundingDigest(v any) string {
	b, _ := json.Marshal(v) // The closed DTOs contain no unsupported JSON values.
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

func canonicalEntry(e FundingEntry) FundingEntry {
	e.ConnectionIDs = slices.Clone(e.ConnectionIDs)
	slices.Sort(e.ConnectionIDs)
	if e.Bounds.MoneyMicrounits != nil {
		v := *e.Bounds.MoneyMicrounits
		e.Bounds.MoneyMicrounits = &v
	}
	return e
}

func (p FundingPlan) digest() string {
	p.Entries = slices.Clone(p.Entries)
	for i, e := range p.Entries {
		p.Entries[i] = canonicalEntry(e)
	}
	slices.SortFunc(p.Entries, func(a, b FundingEntry) int {
		if a.EntryID < b.EntryID {
			return -1
		}
		if a.EntryID > b.EntryID {
			return 1
		}
		return 0
	})
	return fundingDigest(p)
}

func (p FundingPlan) selection(e FundingEntry) FundingSelection {
	e = canonicalEntry(e)
	return FundingSelection{FundingEntry: e, EntryDigest: fundingDigest(e), PlanDigest: p.digest()}
}

// Select prefers an exact origin-pinned agent/executor/model tuple and then checks
// for a saved runtime in the same model succession. Selection retains the stored entry and digests.
func (p FundingPlan) Select(agentID, executor, model string) (FundingSelection, error) {
	if p.Validate() != nil {
		return FundingSelection{}, ErrInvalid
	}
	if p.Disabled {
		return FundingSelection{}, ErrDenied
	}
	if p.Platform || p.Origin == OriginWork {
		// The platform decision and the owner's Work run admit the runtime the
		// agent pins; a Work run has no plan entry and no connection.
		if agentID == "" {
			return FundingSelection{}, ErrDenied
		}
		if !validFundingRuntime(executor, model, false) {
			return FundingSelection{}, ErrDenied
		}
		entry := FundingEntry{AgentID: agentID, Executor: executor, Model: model, Bounds: p.Bounds}
		return FundingSelection{FundingEntry: entry}, nil
	}
	if len(p.Entries) == 0 {
		if p.Executor != executor || (p.Model != model && !models.Inherits(p.Model, model)) {
			return FundingSelection{}, ErrDenied
		}
		entry := FundingEntry{AgentID: agentID, Executor: p.Executor, Model: p.Model, ConnectionIDs: slices.Clone(p.ConnectionIDs), Bounds: p.Bounds}
		return FundingSelection{FundingEntry: entry}, nil
	}
	for _, e := range p.Entries {
		if e.AgentID == agentID && e.Executor == executor && e.Model == model {
			return p.selection(e), nil
		}
	}
	for _, e := range p.Entries {
		if e.AgentID == agentID && e.Executor == executor && models.Inherits(e.Model, model) {
			return p.selection(e), nil
		}
	}
	return FundingSelection{}, ErrDenied
}

// SelectCompaction resolves an explicit parent link in a separate category.
// Single-runtime parent and child plans keep their historical selection.
func (p FundingPlan) SelectCompaction(parent FundingSelection, child FundingPlan) (FundingSelection, error) {
	if p.Validate() != nil || child.Validate() != nil {
		return FundingSelection{}, ErrInvalid
	}
	if p.Disabled || child.Disabled || child.WorkClass != WorkCompaction || p.OwnerID != child.OwnerID || p.Origin != child.Origin || p.ContainerID != child.ContainerID || p.ScopeKind != child.ScopeKind {
		return FundingSelection{}, ErrDenied
	}
	verified, err := p.Select(parent.AgentID, parent.Executor, parent.Model)
	if err != nil || verified.EntryID != parent.EntryID || verified.EntryDigest != parent.EntryDigest || verified.PlanDigest != parent.PlanDigest {
		return FundingSelection{}, ErrDenied
	}
	// The platform decision pairs only with itself: an explicit parent never
	// compacts on the platform, and the platform child uses the parent runtime.
	if p.Platform || child.Platform {
		if !p.Platform || !child.Platform {
			return FundingSelection{}, ErrDenied
		}
		return child.Select(parent.AgentID, parent.Executor, parent.Model)
	}
	if len(p.Entries) == 0 && len(child.Entries) == 0 {
		return child.Select(parent.AgentID, child.Executor, child.Model)
	}
	if len(p.Entries) == 0 || len(child.Entries) == 0 || verified.CompactionEntryID == "" {
		return FundingSelection{}, ErrDenied
	}
	for _, e := range child.Entries {
		if e.EntryID == verified.CompactionEntryID && e.AgentID == parent.AgentID {
			return child.selection(e), nil
		}
	}
	return FundingSelection{}, ErrDenied
}
