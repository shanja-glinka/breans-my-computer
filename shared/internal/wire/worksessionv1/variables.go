package worksessionv1

import (
	"math"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// FrameVariables carries a signed registry change or an owner read on the computer link.
const FrameVariables = "variables"

// VariablesPath is the authenticated Core to Orchestrator registry relay.
const VariablesPath = wire.MachinePathPrefix + "work-sessions:variables"

const (
	// VariablesStatus reads the current public key and metadata.
	VariablesStatus = "status"
	// VariablesChallenge asks for a single-use challenge for an approved device.
	VariablesChallenge = "challenge"
	// VariablesSet creates or replaces one encrypted value.
	VariablesSet = "set"
	// VariablesRemove deletes one variable under the same signature policy.
	VariablesRemove = "remove"
	// MaxVariables bounds a full registry report.
	MaxVariables = 64
)

// Variable is the complete public metadata of one entry.
type Variable struct {
	Name      string   `json:"name"`
	Purpose   string   `json:"purpose"`
	Kind      string   `json:"kind"`
	Addresses []string `json:"addresses"`
	Revision  int      `json:"revision"`
	CreatedAt string   `json:"createdAt"`
	UpdatedAt string   `json:"updatedAt"`
}

// VariablesRequest carries only sealed values. Both changes use the next registry revision.
type VariablesRequest struct {
	Op        string   `json:"op"`
	DeviceID  string   `json:"deviceId,omitempty"`
	Name      string   `json:"name,omitempty"`
	Purpose   string   `json:"purpose,omitempty"`
	Kind      string   `json:"kind,omitempty"`
	Addresses []string `json:"addresses,omitempty"`
	Revision  int      `json:"revision,omitempty"`
	KeyID     string   `json:"keyId,omitempty"`
	Sealed    string   `json:"sealed,omitempty"`
	Challenge string   `json:"challenge,omitempty"`
	Signature string   `json:"signature,omitempty"`
}

// VariablesReply carries a snapshot and, only on the live link, the key and device state.
type VariablesReply struct {
	Refusal   string     `json:"refusal,omitempty"`
	Device    string     `json:"device"`
	PublicKey string     `json:"publicKey,omitempty"`
	KeyID     string     `json:"keyId,omitempty"`
	Challenge string     `json:"challenge,omitempty"`
	Revision  int        `json:"revision"`
	Variables []Variable `json:"variables"`
}

// VariablesCall targets one computer of the authenticated owner.
type VariablesCall struct {
	wire.Header
	OwnerID string           `json:"ownerId"`
	HostID  string           `json:"hostId"`
	Request VariablesRequest `json:"request"`
}

// VariablesResponse uses the same reach states as DevicesResponse.
type VariablesResponse struct {
	wire.Header
	Reach string         `json:"reach"`
	Reply VariablesReply `json:"reply"`
}

var (
	variableName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,63}$`)
	dnsLabel     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// ValidVariableName rejects process controls, loader options and proxy overrides.
func ValidVariableName(name string) bool {
	if !variableName.MatchString(name) || strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "DYLD_") || strings.HasPrefix(name, "LC_") {
		return false
	}
	switch name {
	case "_", "PATH", "HOME", "SHELL", "TMP", "TEMP", "TMPDIR", "IFS", "ENV", "BASH_ENV", "PWD", "OLDPWD", "LANG", "GCONV_PATH", "LOCPATH", "NLSPATH", "CDPATH", "SHELLOPTS", "BASHOPTS", "PS4",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "NODE_OPTIONS", "NODE_USE_ENV_PROXY", "PERL5OPT", "RUBYOPT", "PYTHONPATH", "PYTHONHOME", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "SSL_CERT_FILE", "SSL_CERT_DIR", "GODEBUG", "GOROOT", "GOMAXPROCS":
		return false
	}
	return true
}

// Valid checks the fields set by a person. The registry assigns timestamps and verifies the revision separately.
func (v Variable) Valid() bool {
	return ValidVariableName(v.Name) && (v.Kind == "secret" || v.Kind == "token" || v.Kind == "password") &&
		strings.TrimSpace(v.Purpose) != "" && utf8.ValidString(v.Purpose) && utf8.RuneCountInString(v.Purpose) <= 160 &&
		strings.IndexFunc(v.Purpose, unicode.IsControl) < 0 && ValidVariableAddresses(v.Addresses)
}

// ValidVariableAddresses accepts no network, an explicit unrestricted choice, or exact DNS names.
func ValidVariableAddresses(addresses []string) bool {
	if len(addresses) > 16 {
		return false
	}
	seen := map[string]bool{}
	for _, host := range addresses {
		if host == "*" {
			return len(addresses) == 1
		}
		if seen[host] || len(host) > 253 || !strings.Contains(host, ".") || !strings.ContainsAny(host[strings.LastIndexByte(host, '.')+1:], "abcdefghijklmnopqrstuvwxyz") {
			return false
		}
		seen[host] = true
		for label := range strings.SplitSeq(host, ".") {
			if !dnsLabel.MatchString(label) {
				return false
			}
		}
	}
	return true
}

// FrameVariableReport publishes a metadata snapshot after reconnect or a local CLI change.
const FrameVariableReport = "variable_report"

// VariablesCached reads only the stored metadata, without waking the computer.
const VariablesCached = "cached"

// VariableReport is the only registry data the server persists.
type VariableReport struct {
	Revision  int        `json:"revision"`
	Variables []Variable `json:"variables"`
}

// Valid rejects a partial, malformed or ambiguous snapshot before it enters the cache.
func (r VariableReport) Valid() bool {
	if r.Revision < 0 || r.Revision > math.MaxInt32 || len(r.Variables) > MaxVariables {
		return false
	}
	seen := map[string]bool{}
	for _, v := range r.Variables {
		if !v.Valid() || seen[v.Name] || v.Revision < 1 || v.Revision > r.Revision {
			return false
		}
		if _, err := time.Parse(time.RFC3339, v.CreatedAt); err != nil {
			return false
		}
		if _, err := time.Parse(time.RFC3339, v.UpdatedAt); err != nil {
			return false
		}
		seen[v.Name] = true
	}
	return true
}

// FrameRegistryReady announces the device and registry relay independently of terminal support.
const FrameRegistryReady = "registry_ready"

// FrameVariableCancel cancels one pending change. The computer still answers
// the original command, but only after its local write has committed or stopped.
const FrameVariableCancel = "variable_cancel"
