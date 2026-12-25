package wire

import "encoding/json"

// CLICopyStatus is the bounded personal host report for one native CLI copy; it carries no local path or credentials.
// Semantic validation against the checked-version registry belongs to the receiving use case.
type CLICopyStatus struct {
	// Executor identifies the provider CLI.
	Executor string `json:"executor"`
	// Version is the requested checked version.
	Version string `json:"version"`
	// Managed reports selection of a verified private copy.
	Managed bool `json:"managed"`
	// Reason explains a fallback to PATH without credentials or local paths.
	Reason string `json:"reason,omitempty"`
}

// DecodeProviderIssues reads the raw providers field of a program report; nil, empty or a value of any other form is no
// list (ok false only for a present, malformed value). The words are checked by the receiving use case.
func DecodeProviderIssues(raw json.RawMessage) (issues []ProviderIssue, ok bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, true
	}
	if err := json.Unmarshal(raw, &issues); err != nil {
		return nil, false
	}
	return issues, true
}

// ProviderIssue is why a personal host does not announce one executor of its set (IMPL-077 G11): a word of the closed list
// of clisupport, never a path or a command output. Semantic validation belongs to the receiving use case.
type ProviderIssue struct {
	// Executor identifies the provider CLI.
	Executor string `json:"executor"`
	// Reason is the word of the closed list.
	Reason string `json:"reason"`
	// Progress is the percent downloaded while the reason is "installing"; 0 when unknown.
	Progress int `json:"progress,omitempty"`
	// Install is where the install of the own copy stands while the reason is a sign-in one (D-181).
	Install string `json:"install,omitempty"`
	// Using is the version of the owner's own CLI that runs the turns while the program's copy is not installed (D-181).
	Using string `json:"using,omitempty"`
	// Failure is the cause word of a failed install of the own copy.
	Failure string `json:"failure,omitempty"`
}
