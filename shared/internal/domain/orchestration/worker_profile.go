package orchestration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// BaseWorkerProfileID is the id of the base profile: the first version of every profile chain, which every
// worker inherits from (IMPL-059 B8).
const BaseWorkerProfileID = "base"

// Limits of a worker profile. The domain, the Orchestrator API and the budget of the BFF share them, and the
// host checks the resolved document against them as well.
const (
	// MaxWorkerProfileDepth is the number of versions a chain may hold, the base and the profile itself included.
	MaxWorkerProfileDepth = 16
	// MaxInstructionsBytes is the longest instructions text of a profile in UTF-8 bytes.
	MaxInstructionsBytes = 16384
	// MaxMCPServers is the number of server entries a resolved profile may hold, disabled entries included.
	MaxMCPServers = 16
	// MaxMCPTools is the number of tools one server may list.
	MaxMCPTools = 64
	// MaxProfileTools is the number of tools the enabled servers of one resolved profile may list in all.
	MaxProfileTools = 256
	// MaxMCPHeaders is the number of secret headers one HTTP server may carry.
	MaxMCPHeaders = 16
	// MaxMCPHeaderNameBytes is the longest header name of an HTTP server in bytes.
	MaxMCPHeaderNameBytes = 64
	// MaxMCPURLBytes is the longest URL of an HTTP server in bytes.
	MaxMCPURLBytes = 2048
	// MaxMCPArgs is the number of arguments one stdio server may take.
	MaxMCPArgs = 32
	// MaxMCPArgBytes is the longest argument of a stdio server in bytes.
	MaxMCPArgBytes = 1024
	// MaxProfileSecrets is the number of distinct secret references a resolved profile may hold.
	MaxProfileSecrets = 32
	// MaxSecretValueBytes is the longest plaintext value of one profile secret in bytes, the size of a header value.
	MaxSecretValueBytes = 8 << 10
	// MaxWorkerProfileActorBytes is the longest actor of a profile save in bytes, the length of a profile id.
	MaxWorkerProfileActorBytes = 128
)

// Transports an MCP server may use.
const (
	// MCPTransportHTTP is an HTTPS server that the host reaches through its local proxy.
	MCPTransportHTTP = "http"
	// MCPTransportStdio is a server started from a binary of the worker's manifest. It never runs in a read session.
	MCPTransportStdio = "stdio"
)

// Executors whose CLI keys a profile may set.
const (
	// ExecutorCodex is the Codex CLI, whose keys are passed as command-line overrides.
	ExecutorCodex = "codex"
	// ExecutorClaude is the Claude CLI, whose keys are passed in one merged settings document.
	ExecutorClaude = "claude"
)

// WorkerProfileRef names the profile a work session runs under: the profile id, the version of its own
// document and the digest of the resolved document. It carries no secret value.
type WorkerProfileRef struct {
	ID      string
	Version int64
	Digest  string
}

// SecretRef names a profile secret by its id and version. It carries no value: the value stays sealed in the
// Orchestrator and only the host that starts the session reads it, by this reference.
type SecretRef struct {
	ID      string
	Version int64
}

// WorkerProfileSecretBinding is what a sealed profile secret is bound to: the profile it belongs to and the
// secret reference. A ciphertext moved to another profile, another secret or another version does not open.
type WorkerProfileSecretBinding struct {
	ProfileID string
	Secret    SecretRef
}

// WorkerProfileVersion is one saved version of a profile. ParentID names the version it inherits from and is
// empty only for the base profile. Versions are append-only: a saved change is a new version, so a child does
// not freeze the versions of its parents.
type WorkerProfileVersion struct {
	ID        string
	ParentID  string
	Version   int64
	Overrides WorkerProfileOverrides
}

// WorkerProfileOverrides is the document one version saves. Presence decides inheritance: a nil Instructions
// inherits the inherited text and a non-nil one replaces it, an empty text included. A server entry replaces
// the inherited entry with the same name as a whole, so an entry with Enabled false disables an inherited
// server. A CLI key that is listed replaces the inherited value, false included.
type WorkerProfileOverrides struct {
	Instructions *string
	MCPServers   map[string]MCPServer
	CLI          map[string]map[string]any
}

// ResolvedWorkerProfile is the effective document of a profile after its chain is merged. It is the document
// the host receives and the one the digest covers. Its CLI values are strings or booleans, as
// [ValidateWorkerProfile] requires.
type ResolvedWorkerProfile struct {
	Instructions string
	MCPServers   map[string]MCPServer
	CLI          map[string]map[string]any
}

// MCPServer is one MCP server of a profile. An HTTP server takes an https URL and secret headers. A stdio
// server takes an absolute Command from the manifest and Args, and nothing else: it gets no environment and
// no secret. Tools lists the tools the server may offer, and ReadOnly marks an HTTP server whose tools a read
// session may offer. A disabled server carries no field besides the flag.
type MCPServer struct {
	Enabled   bool
	Transport string
	URL       string
	Headers   map[string]SecretRef
	Command   string
	Args      []string
	Tools     []string
	ReadOnly  bool
}

// MCPBinaryManifest lists the stdio binaries a worker may run: each absolute command with the lowercase hex
// SHA-256 that its binary is pinned to. The zero value lists nothing, so every stdio server is refused.
type MCPBinaryManifest struct {
	entries map[string]string
}

// NewMCPBinaryManifest builds a manifest from command to SHA-256 entries. It copies the map and refuses a
// command that is not a clean absolute path, or a digest that is not 64 lowercase hex characters, with
// [WorkerProfileBadManifest]. It does not refuse interpreters: [ValidateWorkerProfile] does, even when they are
// listed.
func NewMCPBinaryManifest(entries map[string]string) (MCPBinaryManifest, error) {
	out := make(map[string]string, len(entries))
	for command, sum := range entries {
		if !validCommandPath(command) || !validSHA256(sum) {
			return MCPBinaryManifest{}, NewWorkerProfileError(WorkerProfileBadManifest)
		}
		out[command] = sum
	}
	return MCPBinaryManifest{entries: out}, nil
}

// Lookup returns the SHA-256 the manifest pins to command, and false when command is not listed. It does not
// read the binary; the host compares the digest of the file it starts with the returned value.
func (m MCPBinaryManifest) Lookup(command string) (string, bool) {
	sum, ok := m.entries[command]
	return sum, ok
}

// CLIValueKind is the kind of value a CLI key takes.
type CLIValueKind string

// The kinds of CLI values.
const (
	// CLIValueEnum is a string that must be one of the Values of its [CLIKeyRule].
	CLIValueEnum CLIValueKind = "enum"
	// CLIValueBool is a boolean.
	CLIValueBool CLIValueKind = "bool"
)

// CLIKeyRule is one key a profile may set for an executor, with the kind of value it takes and, for an enum,
// the values it may take. The rules are the product whitelist: a key outside it is refused when a profile is
// saved and again on the host.
type CLIKeyRule struct {
	Key    string
	Kind   CLIValueKind
	Values []string
}

// CLIKeyRules returns a fresh copy of the whitelist of an executor, or nil for an executor that has none. The
// host compares its own copy with the Orchestrator's copy, so both sides must hold the same rules.
func CLIKeyRules(executor string) []CLIKeyRule {
	switch executor {
	case ExecutorCodex:
		return []CLIKeyRule{
			{Key: "model_reasoning_summary", Kind: CLIValueEnum, Values: []string{"auto", "concise", "detailed", "none"}},
			{Key: "model_verbosity", Kind: CLIValueEnum, Values: []string{"low", "medium", "high"}},
			{Key: "hide_agent_reasoning", Kind: CLIValueBool},
		}
	case ExecutorClaude:
		return []CLIKeyRule{
			{Key: "includeCoAuthoredBy", Kind: CLIValueBool},
			{Key: "respectGitignore", Kind: CLIValueBool},
		}
	}
	return nil
}

// accepts reports whether v has the kind and, for an enum, one of the values of the rule.
func (r CLIKeyRule) accepts(v any) bool {
	switch r.Kind {
	case CLIValueBool:
		_, ok := v.(bool)
		return ok
	case CLIValueEnum:
		s, ok := v.(string)
		return ok && slices.Contains(r.Values, s)
	}
	return false
}

// digestSchema versions the canonical form the digest hashes. A change to that form bumps it, so an old digest
// never equals a new one by accident.
const digestSchema = 1

// canonicalProfile is the form the digest hashes. Its fields have a fixed order, encoding/json sorts the map
// keys, and no collection is nil, so equal documents always hash alike.
type canonicalProfile struct {
	Schema       int                        `json:"schema"`
	Instructions string                     `json:"instructions"`
	MCPServers   map[string]canonicalServer `json:"mcpServers"`
	CLI          map[string]map[string]any  `json:"cli"`
}

// canonicalServer is one server of the canonical form.
type canonicalServer struct {
	Enabled   bool                       `json:"enabled"`
	Transport string                     `json:"transport"`
	URL       string                     `json:"url"`
	Headers   map[string]canonicalSecret `json:"headers"`
	Command   string                     `json:"command"`
	Args      []string                   `json:"args"`
	Tools     []string                   `json:"tools"`
	ReadOnly  bool                       `json:"readOnly"`
}

// canonicalSecret is a secret reference of the canonical form: its id and version, never a value.
type canonicalSecret struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
}

// WorkerProfileDigest returns the lowercase hex SHA-256 of the canonical JSON of the resolved document. The form
// holds the instructions, the servers and the CLI keys, and each secret as its id and version. The domain holds
// no secret value, so no value can reach the digest. Equal documents have equal digests, and a new version of a
// secret changes it.
func WorkerProfileDigest(doc ResolvedWorkerProfile) (string, error) {
	form := canonicalProfile{
		Schema:       digestSchema,
		Instructions: doc.Instructions,
		MCPServers:   make(map[string]canonicalServer, len(doc.MCPServers)),
		CLI:          make(map[string]map[string]any, len(doc.CLI)),
	}
	for name, s := range doc.MCPServers {
		headers := make(map[string]canonicalSecret, len(s.Headers))
		for header, ref := range s.Headers {
			headers[header] = canonicalSecret(ref)
		}
		form.MCPServers[name] = canonicalServer{
			Enabled:   s.Enabled,
			Transport: s.Transport,
			URL:       s.URL,
			Headers:   headers,
			Command:   s.Command,
			Args:      nonNil(s.Args),
			Tools:     nonNil(s.Tools),
			ReadOnly:  s.ReadOnly,
		}
	}
	for executor, keys := range doc.CLI {
		if keys == nil {
			keys = map[string]any{}
		}
		form.CLI[executor] = keys
	}
	raw, err := json.Marshal(form)
	if err != nil {
		return "", fmt.Errorf("worker profile digest: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// ReadModeMCPServers returns the servers a read session may run: the enabled HTTP servers marked ReadOnly, with
// their tools. Stdio servers never run in a read session. The result holds copies, so the caller may change it.
func ReadModeMCPServers(doc ResolvedWorkerProfile) map[string]MCPServer {
	out := make(map[string]MCPServer)
	for name, s := range doc.MCPServers {
		if s.Enabled && s.Transport == MCPTransportHTTP && s.ReadOnly {
			out[name] = cloneMCPServer(s)
		}
	}
	return out
}

// WorkerProfileCode is the safe code of a refused worker profile. It is the only text such an error carries.
type WorkerProfileCode string

// The codes a worker profile can be refused with.
const (
	// WorkerProfileBadChain means the chain does not start at the base profile, a parent does not name the
	// version before it, or a version has no id.
	WorkerProfileBadChain WorkerProfileCode = "bad_chain"
	// WorkerProfileCycle means a profile id appears twice in one chain.
	WorkerProfileCycle WorkerProfileCode = "cycle"
	// WorkerProfileDepth means the chain holds more than [MaxWorkerProfileDepth] versions.
	WorkerProfileDepth WorkerProfileCode = "depth"
	// WorkerProfileBadServerName means a server name is not 1 to 32 characters of a-z, 0-9, _ and -, starting with a
	// letter, or it contains a double underscore.
	WorkerProfileBadServerName WorkerProfileCode = "bad_server_name"
	// WorkerProfileReservedServerName means a server name is the product's own breans server once it is lowercased
	// and the characters - and _ are dropped.
	WorkerProfileReservedServerName WorkerProfileCode = "reserved_server_name"
	// WorkerProfileBadInstructions means the instructions are not valid UTF-8, exceed [MaxInstructionsBytes] or hold a
	// control character other than newline, tab and carriage return.
	WorkerProfileBadInstructions WorkerProfileCode = "bad_instructions"
	// WorkerProfileBadCLIKey means an executor or a CLI key is outside the whitelist, nested keys included.
	WorkerProfileBadCLIKey WorkerProfileCode = "bad_cli_key"
	// WorkerProfileBadCLIValue means a whitelisted CLI key holds a value of the wrong kind or outside its enum.
	WorkerProfileBadCLIValue WorkerProfileCode = "bad_cli_value"
	// WorkerProfileBadServer means a server mixes the fields of two transports, names an unknown transport, or
	// carries a field its transport or its disabled state does not allow.
	WorkerProfileBadServer WorkerProfileCode = "bad_server"
	// WorkerProfileLimit means a count is over its limit: servers, tools of one server or of the whole profile, headers,
	// secrets or arguments.
	WorkerProfileLimit WorkerProfileCode = "limit"
	// WorkerProfileBadTool means an enabled server lists no tool, or a tool name is malformed, holds a dot or is repeated.
	WorkerProfileBadTool WorkerProfileCode = "bad_tool"
	// WorkerProfileBadHeader means a header name is not 1 to [MaxMCPHeaderNameBytes] characters of A-Z, a-z, 0-9 and -
	// starting with a letter, is one the protocol or the transport owns, or repeats another name without regard to case.
	WorkerProfileBadHeader WorkerProfileCode = "bad_header"
	// WorkerProfileBadSecret means a secret reference has a malformed id or a version below 1, or a secret value holds a
	// byte outside visible ASCII or one of the characters <, > and &.
	WorkerProfileBadSecret WorkerProfileCode = "bad_secret"
	// WorkerProfileBadURL means an HTTP server URL is not https, has no host, carries user information, contains
	// a control character or exceeds [MaxMCPURLBytes].
	WorkerProfileBadURL WorkerProfileCode = "bad_url"
	// WorkerProfileBadCommand means a stdio command is not a clean absolute path, or an argument holds a control character.
	WorkerProfileBadCommand WorkerProfileCode = "bad_command"
	// WorkerProfileLoaderCommand means a stdio command is an interpreter, a shell or a package loader. It is refused
	// even when the manifest lists it.
	WorkerProfileLoaderCommand WorkerProfileCode = "loader_command"
	// WorkerProfileUnlistedCommand means a stdio command is not in the manifest of the worker. An empty manifest
	// lists nothing, so every stdio server is refused with this code.
	WorkerProfileUnlistedCommand WorkerProfileCode = "unlisted_command"
	// WorkerProfileBadManifest means a manifest entry is not an absolute command with a lowercase hex SHA-256.
	WorkerProfileBadManifest WorkerProfileCode = "bad_manifest"
	// WorkerProfileInUse means a worker is the parent of another live profile, so the worker cannot be deleted. The
	// refusal comes before any change.
	WorkerProfileInUse WorkerProfileCode = "worker_profile_in_use"
	// WorkerProfileVersionConflict means the expected version is not the current one, or a secret write names a
	// version other than the next one of that secret.
	WorkerProfileVersionConflict WorkerProfileCode = "worker_profile_version_conflict"
	// WorkerProfileUnavailable means the worker is personal, deleted or being deleted, or the parent a profile names
	// is not a profile that may be inherited from.
	WorkerProfileUnavailable WorkerProfileCode = "worker_profile_unavailable"
	// WorkerProfileSecretMissing means a secret reference names no stored secret of the profile's chain at that
	// version, or a secret write that no document of the save references.
	WorkerProfileSecretMissing WorkerProfileCode = "worker_profile_secret_missing"
	// WorkerProfileSecretConflict means a secret id belongs to another profile; a secret id has one owner.
	WorkerProfileSecretConflict WorkerProfileCode = "worker_profile_secret_conflict"
	// WorkerProfileDigestMismatch means the digest a host asks for is not the digest its session records (IMPL-059 B8c).
	WorkerProfileDigestMismatch WorkerProfileCode = "worker_profile_digest_mismatch"
)

// WorkerProfileError is a refused worker profile. It carries a [WorkerProfileCode] and nothing else, so it is
// safe to log and to return to a caller.
type WorkerProfileError struct{ Code WorkerProfileCode }

// Error returns the safe code.
func (e *WorkerProfileError) Error() string { return "worker profile " + string(e.Code) }

// NewWorkerProfileError builds the error of a code.
func NewWorkerProfileError(code WorkerProfileCode) error { return &WorkerProfileError{Code: code} }

// WorkerProfileCodeOf returns the code carried by err, or false when err carries none.
func WorkerProfileCodeOf(err error) (WorkerProfileCode, bool) {
	if e, ok := errors.AsType[*WorkerProfileError](err); ok {
		return e.Code, true
	}
	return "", false
}

// nonNil returns s, or an empty slice when s is nil, so the canonical form never writes null for a list.
func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
