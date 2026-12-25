package wire

import (
	"encoding/json"
	"regexp"
	"time"
)

// Bounds of the provider-logins report of a personal computer. They mirror the rules of domain/providerlogins (at most eight
// logins per executor, a label of one to 64 characters, an ID of 32 lowercase hexadecimal digits); the wire test keeps the
// two in step.
const (
	// MaxLoginExecutors is the most executors one report may list.
	MaxLoginExecutors = 8
	// MaxLoginItems is the most logins one executor may list.
	MaxLoginItems = 8
	// MaxLoginCandidates is the most candidate logins one executor may list.
	MaxLoginCandidates = 8
	// MaxLoginOps is the most owner operation results one executor may list.
	MaxLoginOps = 32
)

var (
	loginLabelPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	loginIDPattern    = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// ProviderLogins is the logins report of a personal computer's program: one entry per executor, in the order the host sent
// them. A nil value means the host does not support provider logins, not that it has none.
type ProviderLogins []ExecutorLogins

// ExecutorLogins is the list of provider logins of one executor on a personal computer, with its last switch and the recent
// owner operations on it.
type ExecutorLogins struct {
	// Executor identifies the provider CLI.
	Executor string `json:"executor"`
	// Revision is the revision of the list; the window sends it back with its next operation.
	Revision int64 `json:"revision"`
	// Items are the logins in priority order.
	Items []LoginItem `json:"items"`
	// Candidates are the logins the host found but does not use until the owner adds them.
	Candidates []LoginCandidate `json:"candidates"`
	// Current is the login whose turn completed last, when it is still in the list; the window reads it as «working» while it can run.
	Current string `json:"current,omitempty"`
	// LastSwitch is the last change of login of this executor, when there was one.
	LastSwitch *LoginSwitch `json:"lastSwitch,omitempty"`
	// Ops are the recent owner operations with their outcomes, newest last.
	Ops []LoginOp `json:"ops"`
}

// LoginItem is one login of the list with its state, whether a turn runs on it now and whether a live loop uses it.
type LoginItem struct {
	// ID is the opaque login identifier the host drew.
	ID string `json:"id"`
	// Kind is default, command or folder.
	Kind string `json:"kind"`
	// Label is what the owner sees for the login; it never carries a path.
	Label string `json:"label"`
	// Order is the priority of the login, from zero.
	Order int `json:"order"`
	// Enabled is false when the owner switched the login off.
	Enabled bool `json:"enabled"`
	// State is the health word of the login.
	State string `json:"state"`
	// Until is when a limited or failing login becomes available again, when it has a reset.
	Until *time.Time `json:"until,omitempty"`
	// Reason is a short code of the last refusal, when there was one.
	Reason string `json:"reason,omitempty"`
	// VerifiedAt identifies the start of the current run of successful use.
	// Retry eligibility and a scheduled check do not set it.
	VerifiedAt time.Time `json:"verifiedAt,omitzero"`
	// Active is true while a turn runs on the login.
	Active bool `json:"active"`
	// LiveLoop is true while a live loop uses the login.
	LiveLoop bool `json:"liveLoop"`
	// OutsidePath is true for a command login whose program lies in ~/.local/bin while the PATH of the computer's program lacks that
	// directory (IMPL-087 r3 D03): the window then names its sign-in command by ~/.local/bin. It never carries the path.
	OutsidePath bool `json:"outsidePath,omitempty"`
}

// LoginCandidate is a login the host found and has not added: its kind and the label it would have.
type LoginCandidate struct {
	// ID is the identifier the owner's add operation refers to.
	ID string `json:"id"`
	// Kind is command or folder.
	Kind string `json:"kind"`
	// Label is the label the candidate would have; it never carries a path.
	Label string `json:"label"`
}

// LoginSwitch is the last change of login of one executor: the logins it went from and to, the reason word and the time.
type LoginSwitch struct {
	// From is the login the turns used before.
	From string `json:"from"`
	// To is the login the turns use now.
	To string `json:"to"`
	// Reason is a short code, such as limit.
	Reason string `json:"reason"`
	// At is when the switch happened on the host.
	At time.Time `json:"at"`
}

// LoginOp is the recorded result of one owner operation on the list, which the window matches by its operation ID.
type LoginOp struct {
	// OperationID is the identifier the window chose for the operation.
	OperationID string `json:"operationId"`
	// Outcome is applied, stale_revision, rejected, stale_generation or failed.
	Outcome string `json:"outcome"`
	// Revision is the list revision after the operation.
	Revision int64 `json:"revision"`
}

// DecodeProviderLogins reads the raw logins field of a program report. Nil, empty or null is no list, with ok true. ok is false
// for a present value of another form, or for one beyond the bounds of this package, so that the receiver drops the field
// alone and keeps the rest of the report. The words of the closed lists are checked by the receiving use case.
func DecodeProviderLogins(raw json.RawMessage) (logins ProviderLogins, ok bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true
	}
	if ProviderLoginsFault(raw) != "" {
		return nil, false
	}
	if err := json.Unmarshal(raw, &logins); err != nil {
		return nil, false
	}
	return logins, true
}

// ProviderLoginsFault names why [DecodeProviderLogins] drops the raw logins field of a program report: "form" for a value of another form,
// otherwise the bound it breaks (for example "items" or "candidate_label"). It is empty for a list the decoder keeps, and for no list. The
// word names a rule, never a value, so a receiver may log it.
func ProviderLoginsFault(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var logins ProviderLogins
	if err := json.Unmarshal(raw, &logins); err != nil {
		return "form"
	}
	return logins.boundsFault()
}

// boundsFault names the first count, identifier or label of logins outside the report's bounds; empty when every one is inside.
func (logins ProviderLogins) boundsFault() string {
	if len(logins) > MaxLoginExecutors {
		return "executors"
	}
	for _, ex := range logins {
		switch {
		case len(ex.Items) > MaxLoginItems:
			return "items"
		case len(ex.Candidates) > MaxLoginCandidates:
			return "candidates"
		case len(ex.Ops) > MaxLoginOps:
			return "ops"
		case ex.Current != "" && !loginIDPattern.MatchString(ex.Current):
			return "current"
		}
		for _, it := range ex.Items {
			if !loginIDPattern.MatchString(it.ID) {
				return "item_id"
			}
			if !loginLabelPattern.MatchString(it.Label) {
				return "item_label"
			}
		}
		for _, c := range ex.Candidates {
			if !loginIDPattern.MatchString(c.ID) {
				return "candidate_id"
			}
			if !loginLabelPattern.MatchString(c.Label) {
				return "candidate_label"
			}
		}
	}
	return ""
}
