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

// The first versions whose journal records of a refused turn were recorded and verified: samples S3, S4, S6 of Claude and S8 of Codex.
const (
	claudeRefusalFrom = "2.1.337"
	codexRefusalFrom  = "0.175.0"
)

// RefusalEvidence reports whether a journal of executor written by version records a refused turn in the shape the host reads: the first
// version with a recorded sample and every later one of its major version (D-218 item 4), so that raising the supported minimum does not
// blind the host. The reader still requires the exact record (an API error entry of Claude, the error of a Codex task_complete): a later
// version with another shape marks no login and its journal is followed as before. The shape was recorded again on Claude 2.1.355 and
// Codex 0.179.0 (projects/ops/cli-versions, the refused-status argument).
func RefusalEvidence(executor, version string) bool {
	first := ""
	switch executor {
	case Claude:
		first = claudeRefusalFrom
	case Codex:
		first = codexRefusalFrom
	}
	at := compare(version, first)
	return at == same || at == newer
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
