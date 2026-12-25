package agent

import (
	"fmt"
	"slices"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/persona"
)

// RuntimeAuthorization is the current authority for a private agent's
// extended runtime. A personal computer owned by the payer is required; an
// administrator's computer or a system-funded route does not qualify.
type RuntimeAuthorization struct {
	AgentOwnerID              string
	PayerID                   string
	Visibility                Visibility
	PersonalComputerAvailable bool
	PersonalRoute             bool
}

// AllowsPersonalRuntime reports whether this save or execution is eligible for
// a frontier model or provider effort above [MaxEffort]. The editor may use an
// active enrollment; dispatch must set [RuntimeAuthorization.PersonalRoute]
// only after resolving the actual personal route.
func (a RuntimeAuthorization) AllowsPersonalRuntime() bool {
	return a.AgentOwnerID != "" && a.AgentOwnerID == a.PayerID && a.Visibility == VisibilityPrivate && (a.PersonalComputerAvailable || a.PersonalRoute)
}

// RuntimeRequiresPersonal reports whether the supported runtime choice is
// restricted to an authorized private personal route. It validates the model
// and effort against the supplied provider catalogue before classifying it.
func RuntimeRequiresPersonal(catalog []RuntimeExecutor, executor Executor, rawModel, rawEffort string) (bool, error) {
	_, effort, selected, err := runtimeSelection(catalog, executor, rawModel, rawEffort)
	if err != nil {
		return false, err
	}
	if effort == "" {
		effort = selected.DefaultEffort
	}
	return selected.Frontier || EffortAboveMax(effort), nil
}

// ResolveAgentRuntime returns the canonical provider runtime after applying
// the selected model's catalogue default and checking current personal-route
// authority. The returned effort is explicit so a CLI cannot inherit a
// machine-local default that differs from the signed Core decision.
func ResolveAgentRuntime(catalog []RuntimeExecutor, executor Executor, rawModel, rawEffort string, authorization RuntimeAuthorization) (model, effort string, err error) {
	model, effort, err = CanonicalRuntime(catalog, executor, rawModel, rawEffort)
	if err != nil {
		return "", "", err
	}
	return ValidateAgentRuntime(catalog, executor, model, effort, authorization)
}

// CanonicalRuntime resolves model aliases and the model's provider default
// effort without deciding whether the caller is entitled to use it.
func CanonicalRuntime(catalog []RuntimeExecutor, executor Executor, rawModel, rawEffort string) (model, effort string, err error) {
	model, effort, selected, err := runtimeSelection(catalog, executor, rawModel, rawEffort)
	if err != nil {
		return "", "", err
	}
	if effort == "" {
		effort = selected.DefaultEffort
	}
	return model, effort, nil
}

// ValidateAgentRuntime validates an agent's runtime against its provider
// catalogue and current execution authority. Frontier models and supported
// efforts above [MaxEffort] require a private agent whose owner is also the
// payer, running on that payer's personal route. Standard catalogue choices
// keep the existing system-funded policy.
func ValidateAgentRuntime(catalog []RuntimeExecutor, executor Executor, rawModel, rawEffort string, authorization RuntimeAuthorization) (model, effort string, err error) {
	model, effort, selected, err := runtimeSelection(catalog, executor, rawModel, rawEffort)
	if err != nil {
		return "", "", err
	}
	requiresPersonal := selected.Frontier || EffortAboveMax(effort)
	if requiresPersonal && !authorization.AllowsPersonalRuntime() {
		field := "model"
		if EffortAboveMax(effort) {
			field = "effort"
		}
		return "", "", newValidationError(field, "requires the private agent owner's personal computer")
	}
	if !requiresPersonal {
		return ValidateRuntime(catalog, executor, model, effort)
	}
	return model, effort, nil
}

// DefaultRuntime returns the server-owned default model and that model's
// provider default effort. An empty default effort remains empty so the CLI
// applies its own default; this function never guesses a medium effort.
func DefaultRuntime(catalog []RuntimeExecutor, executor Executor) (model, effort string, err error) {
	runtime, ok := runtimeFor(catalog, executor)
	if !ok {
		return "", "", newValidationError("executor", fmt.Sprintf("unknown value %q", executor))
	}
	model = runtime.DefaultModel
	selected, ok := modelFor(runtime, model)
	if model == "" || !ok {
		return "", "", newValidationError("model", fmt.Sprintf("has no default for %s", executor))
	}
	return model, selected.DefaultEffort, nil
}

// NewAuthorizedBehavior creates a behaviour whose runtime has already passed
// the current personal-runtime policy. [NewBehavior] keeps its global effort
// ceiling; this constructor uses that ceiling for structural validation, then
// stores the provider-supported effort that was authorized here.
func NewAuthorizedBehavior(catalog []RuntimeExecutor, authorization RuntimeAuthorization, agentID string, version int, executor Executor, rawModel, rawEffort, role, systemPrompt string, traits persona.Traits, now time.Time) (Behavior, error) {
	model, effort, err := ValidateAgentRuntime(catalog, executor, rawModel, rawEffort, authorization)
	if err != nil {
		return Behavior{}, err
	}
	validatedEffort := effort
	if EffortAboveMax(validatedEffort) {
		validatedEffort = MaxEffort
	}
	behavior, err := NewBehavior(agentID, version, executor, model, validatedEffort, role, systemPrompt, now)
	if err != nil {
		return Behavior{}, err
	}
	behavior.Model, behavior.Effort = model, effort
	return behavior.WithTraits(traits)
}

// NewRuntimePreservingBehavior creates a new behavior version using the
// current behavior's already-selected runtime. The current entitlement is
// revalidated before the structure-only constructor receives a capped effort;
// the validated provider effort is restored on the returned behavior.
func NewRuntimePreservingBehavior(catalog []RuntimeExecutor, authorization RuntimeAuthorization, current Behavior, version int, role, systemPrompt string, traits persona.Traits, now time.Time) (Behavior, error) {
	model, effort, err := ValidateAgentRuntime(catalog, current.Executor, current.Model, current.Effort, authorization)
	if err != nil {
		return Behavior{}, err
	}
	structuralEffort := effort
	if EffortAboveMax(structuralEffort) {
		structuralEffort = MaxEffort
	}
	behavior, err := NewBehavior(current.AgentID, version, current.Executor, model, structuralEffort, role, systemPrompt, now)
	if err != nil {
		return Behavior{}, err
	}
	behavior.Model, behavior.Effort = model, effort
	return behavior.WithTraits(traits)
}

func runtimeSelection(catalog []RuntimeExecutor, executor Executor, rawModel, rawEffort string) (model, effort string, selected RuntimeModel, err error) {
	model, effort = NormalizeRuntime(rawModel, rawEffort)
	runtime, ok := runtimeFor(catalog, executor)
	if !ok {
		return "", "", RuntimeModel{}, newValidationError("executor", fmt.Sprintf("unknown value %q", executor))
	}
	if model == "" {
		model = runtime.DefaultModel
	}
	selected, ok = modelFor(runtime, model)
	if !ok {
		return "", "", RuntimeModel{}, newValidationError("model", fmt.Sprintf("is not supported by %s", executor))
	}
	if effort != "" && !slices.Contains(selected.Efforts, effort) {
		return "", "", RuntimeModel{}, newValidationError("effort", fmt.Sprintf("is not supported by %s/%s", executor, model))
	}
	return model, effort, selected, nil
}
