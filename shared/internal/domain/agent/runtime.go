package agent

import (
	"fmt"
	"slices"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

// MaxEffort is the highest reasoning effort the product accepts and
// dispatches for any executor (D-74): provider levels above it stay listed
// in the catalogue but are refused on every write path and never reach a
// provider CLI. The limit is part of the job contract shared with the
// Orchestrator ([orchv1.MaxEffort]).
const MaxEffort = orchv1.MaxEffort

// EffortAboveMax reports whether effort ranks above [MaxEffort]. An empty
// effort (the executor default) and a level outside the known ranking are
// not above it: the catalogue, not this policy, rejects unknown levels.
func EffortAboveMax(effort string) bool { return orchv1.EffortAboveMax(effort) }

// ClampEffort returns effort, or [MaxEffort] when effort ranks above it. It
// is the dispatch-side guard for work stored before D-74; write paths
// refuse such a value instead ([ValidateEffortPolicy]).
func ClampEffort(effort string) string { return orchv1.ClampEffort(effort) }

// ValidateEffortPolicy returns a [user.ValidationError] on field "effort"
// when effort ranks above [MaxEffort] (D-74).
func ValidateEffortPolicy(effort string) error {
	if EffortAboveMax(effort) {
		return newValidationError("effort", fmt.Sprintf("must be at most %q", MaxEffort))
	}
	return nil
}

// RuntimeModel describes one model an executor accepts and the reasoning
// efforts the provider CLI knows for it. An empty Efforts slice means the
// model has no explicit effort parameter. MaxEffort is the highest of
// Efforts the product allows (D-74); higher levels are listed so the
// interface can show them as locked, and are refused on write.
type RuntimeModel struct {
	ID            string
	Label         string
	Efforts       []string
	DefaultEffort string
	MaxEffort     string
	// Frontier marks a frontier model for catalogue consumers that need that distinction. It does not restrict which supported
	// model an owner may choose for the cooperator of a work.
	Frontier bool
}

// RuntimeExecutor describes the model catalogue of one executor.
type RuntimeExecutor struct {
	Executor     Executor
	Models       []RuntimeModel
	DefaultModel string
	// PersonalRuntimeAvailable is filled by the owner-bound app query, not by
	// the static provider catalogue.
	PersonalRuntimeAvailable bool
	// PersonalRuntimeReason explains why the actor cannot select personal-only
	// runtime options. Empty means the owner has an enrolled computer for this executor.
	PersonalRuntimeReason string
}

// RuntimeReasonPersonalComputerRequired explains that a personal computer
// enrollment is required for frontier models and effort above high.
const RuntimeReasonPersonalComputerRequired = "personal_computer_required"

// RuntimeReasonPersonalComputerUnreadable explains that the owner's computers could not be read for this listing: the
// personal-only options stay closed, and the editor sends the owner to «My computer», where each computer says what is wrong.
const RuntimeReasonPersonalComputerUnreadable = "personal_computer_unreadable"

// NormalizeRuntime trims optional model and effort fields.
func NormalizeRuntime(model, effort string) (normalizedModel, normalizedEffort string) {
	return strings.TrimSpace(model), strings.TrimSpace(effort)
}

// BehaviorRuntime holds the runtime fields of a pinned behavior.
type BehaviorRuntime struct {
	Model, Effort string
}

// ForDigest returns the originally published runtime for a digest of this behavior.
func (b Behavior) ForDigest() Behavior {
	if b.RuntimeBeforeSuccession != nil {
		b.Model, b.Effort = b.RuntimeBeforeSuccession.Model, b.RuntimeBeforeSuccession.Effort
	}
	return b
}

// ValidateRuntime checks model and effort against a catalogue supplied by
// the runner, which is the single runtime authority, and refuses an effort
// above [MaxEffort] or above the model's own MaxEffort (D-74).
func ValidateRuntime(catalog []RuntimeExecutor, executor Executor, rawModel, rawEffort string) (model, effort string, err error) {
	model, effort = NormalizeRuntime(rawModel, rawEffort)
	runtime, ok := runtimeFor(catalog, executor)
	if !ok {
		return "", "", newValidationError("executor", fmt.Sprintf("unknown value %q", executor))
	}
	if model == "" {
		model = runtime.DefaultModel
	}
	selected, ok := modelFor(runtime, model)
	if !ok {
		return "", "", newValidationError("model", fmt.Sprintf("is not supported by %s", executor))
	}
	if effort == "" {
		return model, "", nil
	}
	if !slices.Contains(selected.Efforts, effort) {
		return "", "", newValidationError("effort", fmt.Sprintf("is not supported by %s/%s", executor, model))
	}
	if err := ValidateEffortPolicy(effort); err != nil {
		return "", "", err
	}
	if selected.MaxEffort != "" && orchv1.EffortAbove(effort, selected.MaxEffort) {
		return "", "", newValidationError("effort", fmt.Sprintf("must be at most %q for %s/%s", selected.MaxEffort, executor, model))
	}
	return model, effort, nil
}

// ValidateKnownRuntime reads a historical runtime without rewriting its model ID.
func ValidateKnownRuntime(executor Executor, id, effort string) error {
	id, effort = NormalizeRuntime(id, effort)
	entry, ok := models.Known(id)
	if id != "" && (!ok || entry.Executor != string(executor)) {
		return newValidationError("model", fmt.Sprintf("is not known for %s", executor))
	}
	if id == "" || entry.State == models.StateCurrent {
		_, _, err := ValidateRuntime(RuntimeCatalog(), executor, id, effort)
		return err
	}
	if effort != "" && !slices.Contains(entry.EffortLevels(), effort) {
		return newValidationError("effort", fmt.Sprintf("is not supported by %s/%s", executor, id))
	}
	return ValidateEffortPolicy(effort)
}

func runtimeFor(catalog []RuntimeExecutor, executor Executor) (RuntimeExecutor, bool) {
	for _, entry := range catalog {
		if entry.Executor == executor {
			return entry, true
		}
	}
	return RuntimeExecutor{}, false
}

func modelFor(executor RuntimeExecutor, model string) (RuntimeModel, bool) {
	for _, entry := range executor.Models {
		if entry.ID == model {
			return entry, true
		}
	}
	return RuntimeModel{}, false
}

// IsFrontier reports whether the catalogue names model for executor and marks it frontier (owner decision of 9 November 2026,
// IMPL-069): the models the cooperator of a work may be chosen from at its creation. An unknown executor or model is not frontier.
func IsFrontier(executor Executor, model string) bool {
	return IsFrontierIn(RuntimeCatalog(), executor, model)
}

// IsFrontierIn is [IsFrontier] against a catalogue supplied by the caller.
func IsFrontierIn(catalog []RuntimeExecutor, executor Executor, model string) bool {
	runtime, ok := runtimeFor(catalog, executor)
	if !ok {
		return false
	}
	selected, ok := modelFor(runtime, strings.TrimSpace(model))
	return ok && selected.Frontier
}

// FrontierExecutor returns the executor whose catalogue lists model as a frontier model, or false when no executor does. Model
// ids are unique across the catalogue, so the answer is the executor a cooperator chosen with model must run on.
func FrontierExecutor(model string) (Executor, bool) {
	model = strings.TrimSpace(model)
	for _, entry := range RuntimeCatalog() {
		if IsFrontierIn([]RuntimeExecutor{entry}, entry.Executor, model) {
			return entry.Executor, true
		}
	}
	return "", false
}

// RuntimeExecutorForModel returns the executor that supports model in the runtime catalogue, or false for an unknown model.
// Model ids are unique across the catalogue, so the result identifies the executor a chosen cooperator runtime needs.
func RuntimeExecutorForModel(model string) (Executor, bool) {
	model = strings.TrimSpace(model)
	if model == "" {
		return "", false
	}
	for _, entry := range RuntimeCatalog() {
		if _, ok := modelFor(entry, model); ok {
			return entry.Executor, true
		}
	}
	return "", false
}

// ValidateCooperatorRuntime checks the runtime an owner chose for the cooperator of a work at its creation (IMPL-069): the
// model and effort must be supported by the catalogue and effort policy. It returns the executor the model runs on with the
// normalised model and effort; an empty effort is the provider's own default. The error is a validation error that names the
// field ("model" or "effort").
func ValidateCooperatorRuntime(rawModel, rawEffort string) (executor Executor, model, effort string, err error) {
	model, effort = NormalizeRuntime(rawModel, rawEffort)
	if model == "" {
		return "", "", "", newValidationError("model", "is required")
	}
	executor, ok := RuntimeExecutorForModel(model)
	if !ok {
		return "", "", "", newValidationError("model", fmt.Sprintf("%q is not a supported model", model))
	}
	model, effort, err = ValidateRuntime(RuntimeCatalog(), executor, model, effort)
	if err != nil {
		return "", "", "", err
	}
	return executor, model, effort, nil
}
