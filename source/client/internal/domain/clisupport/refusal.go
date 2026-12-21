package clisupport

import "strings"

// RefusalKind is what the provider refused a turn of an interactive session for, as its journal records it (IMPL-087 sessions v1).
type RefusalKind string

const (
	// RefusalNeedsLogin means the provider refused the login itself: the owner signs in again.
	RefusalNeedsLogin RefusalKind = "needs_login"
	// RefusalNeedsBilling means the provider refused the login for its payment.
	RefusalNeedsBilling RefusalKind = "needs_billing"
	// RefusalLimited means the provider refused the login at its usage limit.
	RefusalLimited RefusalKind = "limited"
)

// RefusalEvidence reports whether a journal of executor written by version records a refused turn in the shape the host reads: only the
// versions with a recorded sample. The reader still requires the exact record (an API error entry of Claude, the error of a Codex
// task_complete); outside these versions no refusal is read and the journal is followed as before.
//
// The versions are those whose journal records of a refused turn were recorded and verified: samples S3, S4, S6 of Claude 2.1.337 and S8 of
// Codex 0.175.0. Any other version has no proven shape, and its journal never marks a login.
func RefusalEvidence(executor, version string) bool {
	switch executor {
	case Claude:
		return version == "2.1.337"
	case Codex:
		return version == "0.175.0"
	}
	return false
}

// ClaudeErrorKind maps the error word of an assistant entry of Claude Code to the refusal it names. The words of a lost login and of the
// billing name their kind; rate_limit is the limit of the login. Every other word (overloaded, server_error, invalid_request, unknown,
// model_not_found) is no refusal of the login.
func ClaudeErrorKind(word string) RefusalKind {
	switch word {
	case "authentication_failed", "oauth_org_not_allowed", "account_on_hold", "verification_required":
		return RefusalNeedsLogin
	case "billing_error":
		return RefusalNeedsBilling
	case "rate_limit":
		return RefusalLimited
	}
	return ""
}

// CodexErrorKind maps the variant name of the codex_error_info of a Codex task_complete and the HTTP status it carries to the refusal they
// name: 401 and 403 a lost login, 402 the billing, 429 or a usage-limit variant the limit. A server error (5xx), an overload and anything
// else is no refusal of the login.
func CodexErrorKind(variant string, status int) RefusalKind {
	if strings.HasPrefix(variant, "usage_limit") {
		return RefusalLimited
	}
	switch status {
	case 401, 403:
		return RefusalNeedsLogin
	case 402:
		return RefusalNeedsBilling
	case 429:
		return RefusalLimited
	}
	return ""
}
