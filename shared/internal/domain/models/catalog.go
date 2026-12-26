package models

import (
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// State records whether a model can be selected for a new runtime.
type State string

const (
	// StateCurrent marks models available for new selections.
	StateCurrent State = "current"
	// StateRetired marks identifiers retained for reading existing data.
	StateRetired State = "retired"
)

// Purpose is a named use of a model in the product.
type Purpose string

const (
	// Frontier marks models eligible to cooperate in newly created works.
	Frontier Purpose = "frontier"
	// ComputerAllowed marks models selectable for a computer cooperator.
	ComputerAllowed Purpose = "computer_cooperator_allowed"
	// ComputerDefault picks the computer cooperator model per executor.
	ComputerDefault Purpose = "computer_cooperator_default"
	// ExecutorDefault picks the ordinary default model per executor.
	ExecutorDefault Purpose = "executor_default"
	// AmbientDefault picks the default model of the ambient.
	AmbientDefault Purpose = "ambient_default"
	// AmbientAllowed marks the models accepted by the ambient preflight of the server.
	AmbientAllowed Purpose = "ambient_allowed"
	// CooperatorDefault picks the default model of the pool cooperator.
	CooperatorDefault Purpose = "cooperator_default"
	// PersonaExtraction picks the model for the registered extraction protocol.
	PersonaExtraction Purpose = "persona_extraction"
	// BundledCatalog picks the model verified in the bundled Codex catalog.
	BundledCatalog Purpose = "bundled_catalog"
)

// ComputerEffort is the fixed reasoning effort for computer cooperation (D-153).
const ComputerEffort = "medium"

// TokenRates records USD per million tokens scaled by 10000.
type TokenRates struct {
	Input, Read, Write, Write1h, Output int64
}

// Tariff describes standard rates and, when recorded, a long-context tier.
type Tariff struct {
	Standard  TokenRates `json:"standard"`
	Long      TokenRates `json:"long"`
	Threshold int64      `json:"threshold"`
}

// Entry describes a model and its product roles. On retired entries Roles
// records the roles held before retirement; only current entries hold roles today.
type Entry struct {
	ID            string    `json:"id"`
	Executor      string    `json:"executor"`
	Labels        []string  `json:"labels"`
	Efforts       []string  `json:"efforts"`
	DefaultEffort string    `json:"defaultEffort"`
	MaxEffort     string    `json:"maxEffort"`
	Tariff        Tariff    `json:"tariff"`
	Roles         []Purpose `json:"roles,omitempty"`
	State         State     `json:"state"`
	Successor     string    `json:"successor,omitempty"`
}

func (m Entry) clone() Entry {
	m.Labels = slices.Clone(m.Labels)
	m.Efforts = slices.Clone(m.Efforts)
	m.Roles = slices.Clone(m.Roles)
	return m
}

// HasRole reports whether the entry records purpose.
func (m Entry) HasRole(purpose Purpose) bool { return slices.Contains(m.Roles, purpose) }

// EffortLevels returns recorded provider levels, or the known effort vocabulary for a historical entry with no recording.
func (m Entry) EffortLevels() []string {
	if m.State == StateRetired && len(m.Efforts) == 0 {
		return effortLevels()
	}
	return slices.Clone(m.Efforts)
}

// All returns independent copies of every current and retired registry entry.
func All() []Entry {
	result := make([]Entry, 0, len(catalog))
	for _, m := range catalog {
		result = append(result, m.clone())
	}
	return result
}

// Current returns the named model only when it is available for new selections.
func Current(id string) (Entry, bool) {
	m, ok := lookup(id)
	if !ok || m.State != StateCurrent {
		return Entry{}, false
	}
	return m.clone(), true
}

// Known returns the named current or retired entry without replacing its ID.
func Known(id string) (Entry, bool) {
	m, ok := lookup(id)
	return m.clone(), ok
}

func lookup(id string) (Entry, bool) {
	for _, m := range catalog {
		if m.ID == id {
			return m, true
		}
	}
	return Entry{}, false
}

// Resolve returns the current successor of id, or an empty string when unknown.
func Resolve(id string) string {
	for range catalog {
		m, ok := lookup(id)
		if !ok {
			return ""
		}
		if m.State == StateCurrent {
			return id
		}
		id = m.Successor
	}
	return ""
}

// Inherits reports whether the requested current model is the successor of the approved retired model.
func Inherits(approved, requested string) bool {
	entry, ok := lookup(approved)
	return ok && entry.State == StateRetired && approved != requested && requested != "" && Resolve(approved) == requested
}

// RuntimeForRun maps a retired model and its effort to the current runtime when a new run is formed.
// Unknown and empty models remain subject to the caller's existing validation.
func RuntimeForRun(model, effort string) (runModel, runEffort string) {
	if successor := Resolve(model); successor != "" && successor != model {
		return successor, EffortFor(model, effort)
	}
	return model, effort
}

// RuntimeForChoice is [RuntimeForRun] for a runtime a client or a package names: surrounding space is dropped, and an effort the retired
// model never had stays as it was sent, for the caller's validation to refuse.
func RuntimeForChoice(model, effort string) (runModel, runEffort string) {
	model, effort = strings.TrimSpace(model), strings.TrimSpace(effort)
	runModel, runEffort = RuntimeForRun(model, effort)
	if entry, ok := lookup(model); ok && effort != "" && !slices.Contains(entry.EffortLevels(), effort) {
		runEffort = effort
	}
	return runModel, runEffort
}

// Same reports whether two known identifiers resolve to the same current model.
func Same(a, b string) bool {
	resolved := Resolve(a)
	return resolved != "" && resolved == Resolve(b)
}

// Role returns the first current holder of purpose for executor, or the zero
// entry when absent. An empty executor permits either executor.
func Role(purpose Purpose, executor string) Entry {
	for _, m := range catalog {
		if m.State == StateCurrent && (executor == "" || executor == m.Executor) && m.HasRole(purpose) {
			return m.clone()
		}
	}
	return Entry{}
}

// Counterpart selects the model and effort for a role moving to another executor.
func Counterpart(model, effort, executor string, reviews bool) (modelID, reasoningEffort string, ok bool) {
	if executor == "" {
		return "", "", false
	}
	source, _ := Current(Resolve(model))
	purpose := ExecutorDefault
	switch {
	case reviews || source.HasRole(Frontier):
		purpose = Frontier
	case source.HasRole(ComputerDefault):
		purpose = ComputerDefault
	}
	target := Role(purpose, executor)
	if target.ID == "" && purpose != ExecutorDefault {
		target = Role(ExecutorDefault, executor)
	}
	if target.ID == "" {
		return "", "", false
	}
	return target.ID, EffortFor(target.ID, effort), true
}

// Holders returns all current holders of purpose in catalog order.
func Holders(purpose Purpose) []Entry {
	var result []Entry
	for _, m := range catalog {
		if m.State == StateCurrent && m.HasRole(purpose) {
			result = append(result, m.clone())
		}
	}
	return result
}

// Label gives the display label of a known model and preserves unknown identifiers.
func Label(id string) string {
	if m, ok := lookup(id); ok {
		return m.Labels[0]
	}
	return id
}

// Display names a stored model for people (D-160 item 11): the registry label of a known model and, when the model is
// retired, the label of the current model it runs on. Both are empty for an unknown or empty identifier.
func Display(id string) (label, executesOn string) {
	if _, ok := lookup(id); !ok {
		return "", ""
	}
	label = Label(id)
	if current := Resolve(id); current != "" && current != id {
		executesOn = Label(current)
	}
	return label, executesOn
}

// EffortFor maps an effort chosen for a model to the current model that runs it: a level the current model supports stays (D-159 item 3),
// also one above the base cap that a personal computer allows (D-151), and another one becomes the nearest supported level below it. The
// base cap is [BaseEffortFor]. An unspecified effort stays unspecified. Unknown levels use the model default.
func EffortFor(id, effort string) string {
	m, ok := lookup(Resolve(id))
	effort = strings.TrimSpace(effort)
	if !ok || effort == "" || len(m.Efforts) == 0 {
		return ""
	}
	if !slices.Contains(effortLevels(), effort) {
		effort = m.DefaultEffort
	}
	return m.nearestEffort(effort)
}

// BaseEffortFor is [EffortFor] within the base cap of the current model (D-74): the settings of the platform itself never exceed it.
func BaseEffortFor(id, effort string) string {
	m, ok := lookup(Resolve(id))
	effort = EffortFor(id, effort)
	if !ok || effort == "" {
		return effort
	}
	if orchv1.EffortAbove(effort, m.MaxEffort) {
		effort = m.MaxEffort
	}
	return m.nearestEffort(effort)
}

// nearestEffort is the highest supported effort at or below effort.
func (m Entry) nearestEffort(effort string) string {
	for _, candidate := range slices.Backward(m.Efforts) {
		if !orchv1.EffortAbove(candidate, effort) {
			return candidate
		}
	}
	return m.Efforts[0]
}

// TariffModel accepts a concrete model reported for a reserved Claude alias
// only within the alias's family, including historical provider snapshots.
func TariffModel(reserved, reported string) string {
	for _, m := range catalog {
		if len(m.Labels) < 2 || !slices.Contains(m.Labels[1:], reserved) {
			continue
		}
		family, _, _ := strings.Cut(m.ID, "-")
		series, _, _ := strings.Cut(strings.TrimPrefix(m.ID, family+"-"), "-")
		if strings.HasPrefix(reported, family+"-"+series+"-") {
			return reported
		}
	}
	return reserved
}
