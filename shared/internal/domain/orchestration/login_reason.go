package orchestration

import (
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
)

// LoginReason is the canonical form of a reason that names the provider logins of a personal computer, as a work session or one of its
// inputs carries it (IMPL-087 sessions v1), or "" when reason is none of them: "login_refused:<cause>" with a refusal cause of providerlogins,
// "provider_logins_exhausted" with an optional cause of a closed circle, or "provider_limit" with an optional reset in the canonical UTC form
// (2006-01-02T15:04:05Z). A detail outside these is cut to its bare word; login_refused has no bare form.
func LoginReason(reason string) string {
	switch {
	case reason == CodeLoginsExhausted || reason == codeProviderLimit:
		return reason
	case strings.HasPrefix(reason, providerlogins.RefusedPrefix):
		if providerlogins.ValidRefusal(strings.TrimPrefix(reason, providerlogins.RefusedPrefix)) {
			return reason
		}
		return ""
	case strings.HasPrefix(reason, CodeLoginsExhausted+":"):
		if providerlogins.ValidCause(strings.TrimPrefix(reason, CodeLoginsExhausted+":")) {
			return reason
		}
		return CodeLoginsExhausted
	case strings.HasPrefix(reason, codeProviderLimit+":"):
		at := strings.TrimPrefix(reason, codeProviderLimit+":")
		if t, err := time.Parse(time.RFC3339, at); err == nil && t.UTC().Format("2006-01-02T15:04:05Z") == at {
			return reason
		}
		return codeProviderLimit
	}
	return ""
}

// LoginRefusedReason is the reason of a session whose login the provider refused for cause, a refusal cause of providerlogins.
func LoginRefusedReason(cause string) string { return providerlogins.RefusedPrefix + cause }

// Technical reasons a start of a session on the provider logins of a computer is refused for before any CLI runs (IMPL-087 sessions v1).
const (
	// CodeLoginProfileUnproven means no login command proved its folders: a login command must start claude or codex by name.
	CodeLoginProfileUnproven = "login_profile_unproven"
	// CodeExecutorUnverified means the CLI to start is not what was checked (D-181).
	CodeExecutorUnverified = "executor_unverified"
	// CodeDeviceConsent means the owner's computer waits for the signature of an approved device (IMPL-125, worksessionv1.ReasonDeviceConsent).
	CodeDeviceConsent = "device_consent_required"
)

// StartRefusalReason is the canonical reason the inputs of a session whose start was refused end with, "" when reason is none of them:
// a reason of the provider logins ([LoginReason]) or one of the technical start reasons of a closed list, so the person reads the cause and
// the action instead of an ended session (Sol code review R5).
func StartRefusalReason(reason string) string {
	if r := LoginReason(reason); r != "" {
		return r
	}
	switch reason {
	case CodeLoginProfileUnproven, CodeExecutorUnverified, CodeDeviceConsent:
		return reason
	}
	return ""
}
