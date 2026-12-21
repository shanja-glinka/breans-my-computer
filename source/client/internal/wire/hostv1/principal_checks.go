package hostv1

import (
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Limits of one principal check report (IMPL-059 B12, L3): a request carries at most
// MaxCheckPrincipals principals and each of them at most MaxCheckWindows windows.
const (
	MaxCheckPrincipals = 8
	MaxCheckWindows    = 8
)

// Statuses a host reports for a principal. "exhausted" is not one of them: the Orchestrator
// decides it from the raw windows (H3).
const (
	CheckValid   = "valid"
	CheckNoLogin = "no_login"
	CheckExpired = "expired"
	CheckError   = "error"
)

// CheckWindow is one raw limit window of a provider as the host read it: the share of the
// window already used and the moment it resets.
type CheckWindow struct {
	ID            string     `json:"id"`
	UsedPercent   float64    `json:"usedPercent"`
	ResetsAt      *time.Time `json:"resetsAt,omitempty"`
	WindowMinutes *int       `json:"windowMinutes,omitempty"`
}

// PrincipalCheck is the outcome of one check of one principal on its own host. CredentialVersion is
// the login version the check was made on (empty when there was none). Code is a safe word from a
// closed set, never the provider's text. Windows are the raw windows, at most [MaxCheckWindows];
// WindowsTruncated tells that more were read.
type PrincipalCheck struct {
	PrincipalID       string        `json:"principalId"`
	CredentialVersion string        `json:"credentialVersion"`
	Status            string        `json:"status"`
	Code              string        `json:"code,omitempty"`
	CheckedAt         time.Time     `json:"checkedAt"`
	Windows           []CheckWindow `json:"windows"`
	WindowsTruncated  bool          `json:"windowsTruncated,omitempty"`
}

// PrincipalsCheckRequest reports the checks of up to [MaxCheckPrincipals] principals of the host
// that signs it.
type PrincipalsCheckRequest struct {
	wire.Header
	Checks []PrincipalCheck `json:"checks"`
}

// CheckSkip names a check the Orchestrator did not take and why.
type CheckSkip struct {
	PrincipalID string `json:"principalId"`
	Reason      string `json:"reason"`
}

// PrincipalsCheckResponse lists the principals whose check was stored and those that were skipped,
// each with its reason. A request is refused as a whole when it is empty, has more than
// [MaxCheckPrincipals] principals or more than [MaxCheckWindows] windows in a check, names a
// principal twice or an empty one, or when the host is not a worker (personal, deleted or unknown);
// otherwise each check is either accepted or skipped with its reason.
type PrincipalsCheckResponse struct {
	wire.Header
	Accepted []string    `json:"accepted"`
	Skipped  []CheckSkip `json:"skipped"`
}
