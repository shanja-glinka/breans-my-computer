package orchestration

import (
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ValidateSecretValue checks one plaintext secret value before it is sealed. An empty value is not a secret and is
// refused as [ErrInvalid]; a value longer than [MaxSecretValueBytes] is refused as [WorkerProfileLimit]; a value that
// holds a byte outside visible ASCII, 0x20 to 0x7E, or one of the characters <, > and &, is refused as
// [WorkerProfileBadSecret]. The three characters are excluded because encoding/json writes each one as a six-byte
// escape, so a save at every limit would exceed the 900 KiB JSON budget; a token or a key never needs them. Quotes and
// backslashes stay allowed, they cost two bytes each. The function does no I/O and never puts the value into its error.
func ValidateSecretValue(value []byte) error {
	if len(value) == 0 {
		return ErrInvalid
	}
	if len(value) > MaxSecretValueBytes {
		return NewWorkerProfileError(WorkerProfileLimit)
	}
	for _, c := range value {
		if c < 0x20 || c > 0x7e || c == '<' || c == '>' || c == '&' {
			return NewWorkerProfileError(WorkerProfileBadSecret)
		}
	}
	return nil
}

// ValidateWorkerProfile checks a resolved document against the limits, the names and the whitelist of the product,
// and against the binary manifest of the worker. It refuses the first violation with a [WorkerProfileError] that
// carries its code, and returns nil when the document is valid. Servers and CLI keys are checked in sorted order,
// so the same document always fails on the same item.
//
// A disabled server carries only its flag. An enabled HTTP server takes an https URL and secret headers and no
// command. An enabled stdio server takes an absolute command that the manifest lists, that is not an interpreter,
// a shell or a loader, and no URL and no headers, so it gets no secret. An enabled server lists at least one tool,
// and the enabled servers together list at most [MaxProfileTools]. An empty manifest refuses every stdio server.
// The function does no I/O.
func ValidateWorkerProfile(doc ResolvedWorkerProfile, manifest MCPBinaryManifest) error {
	if len(doc.Instructions) > MaxInstructionsBytes || !utf8.ValidString(doc.Instructions) || !plainInstructionText(doc.Instructions) {
		return NewWorkerProfileError(WorkerProfileBadInstructions)
	}
	if len(doc.MCPServers) > MaxMCPServers {
		return NewWorkerProfileError(WorkerProfileLimit)
	}
	if enabledToolCount(doc.MCPServers) > MaxProfileTools {
		return NewWorkerProfileError(WorkerProfileLimit)
	}
	secrets := make(map[SecretRef]struct{})
	for _, name := range slices.Sorted(maps.Keys(doc.MCPServers)) {
		if err := validateMCPServer(name, doc.MCPServers[name], manifest, secrets); err != nil {
			return err
		}
	}
	if len(secrets) > MaxProfileSecrets {
		return NewWorkerProfileError(WorkerProfileLimit)
	}
	return validateCLIKeys(doc.CLI)
}

// ValidateWorkerProfileOverrides checks the CLI keys of one raw version before it is merged. It refuses an executor
// outside the whitelist even when its key set is empty, because the merge skips an empty key set and such an executor
// would otherwise be stored unchecked; the keys and values of the other executors are checked as [ValidateWorkerProfile]
// checks them. The function does no I/O.
func ValidateWorkerProfileOverrides(o WorkerProfileOverrides) error {
	return validateCLIKeys(o.CLI)
}

// ValidWorkerProfileActor admits the actor of a profile save: 1 to [MaxWorkerProfileActorBytes] characters of the
// identifier alphabet of [ValidHostID], lower-case letters, digits, - and _. The actor is the administrator who saves,
// and the check uses the grammar of the other identifiers, so one alphabet covers ids and actors. The function does no
// I/O.
func ValidWorkerProfileActor(actor string) bool {
	return len(actor) <= MaxWorkerProfileActorBytes && ValidHostID(actor)
}

// validateMCPServer checks one server entry and records the secret references of an enabled HTTP server in secrets.
func validateMCPServer(name string, s MCPServer, manifest MCPBinaryManifest, secrets map[SecretRef]struct{}) error {
	if !validServerName(name) {
		return NewWorkerProfileError(WorkerProfileBadServerName)
	}
	if strings.NewReplacer("-", "", "_", "").Replace(strings.ToLower(name)) == "breans" {
		return NewWorkerProfileError(WorkerProfileReservedServerName)
	}
	if !s.Enabled {
		if s.Transport != "" || s.URL != "" || len(s.Headers) > 0 || s.Command != "" || len(s.Args) > 0 ||
			len(s.Tools) > 0 || s.ReadOnly {
			return NewWorkerProfileError(WorkerProfileBadServer)
		}
		return nil
	}
	if len(s.Tools) == 0 {
		return NewWorkerProfileError(WorkerProfileBadTool)
	}
	if err := validateTools(s.Tools); err != nil {
		return err
	}
	switch s.Transport {
	case MCPTransportHTTP:
		if s.Command != "" || len(s.Args) > 0 {
			return NewWorkerProfileError(WorkerProfileBadServer)
		}
		if !validMCPURL(s.URL) {
			return NewWorkerProfileError(WorkerProfileBadURL)
		}
		return validateHeaders(s.Headers, secrets)
	case MCPTransportStdio:
		if s.URL != "" || len(s.Headers) > 0 {
			return NewWorkerProfileError(WorkerProfileBadServer)
		}
		return validateStdio(s, manifest)
	}
	return NewWorkerProfileError(WorkerProfileBadServer)
}

// validateTools checks the tool list of a server: its size, the shape of each name and that no name repeats.
func validateTools(tools []string) error {
	if len(tools) > MaxMCPTools {
		return NewWorkerProfileError(WorkerProfileLimit)
	}
	seen := make(map[string]struct{}, len(tools))
	for _, tool := range tools {
		if !validToolName(tool) {
			return NewWorkerProfileError(WorkerProfileBadTool)
		}
		if _, dup := seen[tool]; dup {
			return NewWorkerProfileError(WorkerProfileBadTool)
		}
		seen[tool] = struct{}{}
	}
	return nil
}

// validateHeaders checks the secret headers of an HTTP server: their number, their names and their references. A
// header name must be unique without regard to case, because HTTP header names are case-insensitive, and a name the
// protocol or the transport owns is refused whatever its case.
func validateHeaders(headers map[string]SecretRef, secrets map[SecretRef]struct{}) error {
	if len(headers) > MaxMCPHeaders {
		return NewWorkerProfileError(WorkerProfileLimit)
	}
	lower := make(map[string]struct{}, len(headers))
	for _, name := range slices.Sorted(maps.Keys(headers)) {
		if !validHeaderName(name) {
			return NewWorkerProfileError(WorkerProfileBadHeader)
		}
		key := strings.ToLower(name)
		if forbiddenHeader(key) {
			return NewWorkerProfileError(WorkerProfileBadHeader)
		}
		if _, dup := lower[key]; dup {
			return NewWorkerProfileError(WorkerProfileBadHeader)
		}
		lower[key] = struct{}{}
		ref := headers[name]
		if !validSecretID(ref.ID) || ref.Version < 1 {
			return NewWorkerProfileError(WorkerProfileBadSecret)
		}
		secrets[ref] = struct{}{}
	}
	if len(secrets) > MaxProfileSecrets {
		return NewWorkerProfileError(WorkerProfileLimit)
	}
	return nil
}

// validateStdio checks a stdio server: its command must be a clean absolute path, not a loader, and listed in the
// manifest; its arguments must be printable and within their limits. The manifest pins a digest for the command,
// and the host compares it with the binary it starts; the domain checks only that the command is listed.
func validateStdio(s MCPServer, manifest MCPBinaryManifest) error {
	if !validCommandPath(s.Command) {
		return NewWorkerProfileError(WorkerProfileBadCommand)
	}
	if loaderCommand(s.Command) {
		return NewWorkerProfileError(WorkerProfileLoaderCommand)
	}
	if _, ok := manifest.Lookup(s.Command); !ok {
		return NewWorkerProfileError(WorkerProfileUnlistedCommand)
	}
	if len(s.Args) > MaxMCPArgs {
		return NewWorkerProfileError(WorkerProfileLimit)
	}
	for _, arg := range s.Args {
		if len(arg) > MaxMCPArgBytes {
			return NewWorkerProfileError(WorkerProfileLimit)
		}
		if hasControl(arg) {
			return NewWorkerProfileError(WorkerProfileBadCommand)
		}
	}
	return nil
}

// validateCLIKeys checks every CLI key against the whitelist of its executor, in sorted order. An executor without
// rules, a key outside its rules and a value of the wrong kind are each refused with their own code.
func validateCLIKeys(cli map[string]map[string]any) error {
	for _, executor := range slices.Sorted(maps.Keys(cli)) {
		rules := CLIKeyRules(executor)
		if rules == nil {
			return NewWorkerProfileError(WorkerProfileBadCLIKey)
		}
		keys := cli[executor]
		for _, key := range slices.Sorted(maps.Keys(keys)) {
			i := slices.IndexFunc(rules, func(r CLIKeyRule) bool { return r.Key == key })
			if i < 0 {
				return NewWorkerProfileError(WorkerProfileBadCLIKey)
			}
			if !rules[i].accepts(keys[key]) {
				return NewWorkerProfileError(WorkerProfileBadCLIValue)
			}
		}
	}
	return nil
}

// loaderCommand reports whether the base name of command is an interpreter, a shell, a package runner, a downloader,
// a privilege or wrapper program, or a dynamic loader. Such a program runs what it is given, so no manifest can make
// it safe, and it is refused even when the manifest lists it.
func loaderCommand(command string) bool {
	base := strings.ToLower(path.Base(command))
	for _, prefix := range []string{"python", "pip", "ld-", "ld.so"} {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	switch base {
	case "ld", "sh", "bash", "zsh", "dash", "ksh", "mksh", "fish", "csh", "tcsh", "busybox", "env", "nohup",
		"xargs", "sudo", "su", "doas", "exec", "timeout", "nice", "stdbuf", "setsid", "chroot", "nsenter", "unshare",
		"time", "node", "nodejs", "npm", "npx", "yarn", "pnpm", "bun", "bunx", "deno", "uv", "uvx", "pipx", "perl",
		"ruby", "php", "lua", "java", "curl", "wget", "ssh", "scp", "nc", "ncat", "socat":
		return true
	}
	return false
}

// validCommandPath reports whether command is a clean absolute path: it starts at the root, names a file, has no
// dot segments and no double or trailing slash, and holds no control character.
func validCommandPath(command string) bool {
	return len(command) > 1 && path.IsAbs(command) && path.Clean(command) == command &&
		!strings.HasSuffix(command, "/") && !hasControl(command)
}

// validSHA256 reports whether s is a lowercase hex SHA-256 digest: 64 characters from 0-9 and a-f.
func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !isDigit(c) && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// validMCPURL reports whether raw is an https URL with a host, no user information and no control character, within
// [MaxMCPURLBytes].
func validMCPURL(raw string) bool {
	if raw == "" || len(raw) > MaxMCPURLBytes || hasControl(raw) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return u.Scheme == "https" && u.Host != "" && u.User == nil && u.Opaque == ""
}

// validServerName reports whether name is 1 to 32 characters of a-z, 0-9, _ and -, starting with a letter, and holds no
// double underscore: the CLIs name a tool of a server mcp__<server>__<tool>, so the separator must stay unambiguous.
func validServerName(name string) bool {
	if name == "" || len(name) > 32 || !isLowerLetter(name[0]) || strings.Contains(name, "__") {
		return false
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if !isLowerLetter(c) && !isDigit(c) && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// validToolName reports whether name is 1 to 64 characters of A-Z, a-z, 0-9, _ and -. A dot is refused for now, until
// the name normalisation of the pinned Claude CLI is verified on proxy_euro.
func validToolName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if !isLowerLetter(c) && !isUpperLetter(c) && !isDigit(c) && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// validHeaderName reports whether name is 1 to [MaxMCPHeaderNameBytes] characters of A-Z, a-z, 0-9 and -, starting with
// a letter. The rule is narrower than the HTTP token grammar on purpose: real header names for MCP authentication never
// need the other token characters, and encoding/json writes some of them as six-byte escapes, which would let a save at
// every limit exceed the 900 KiB JSON budget.
func validHeaderName(name string) bool {
	if name == "" || len(name) > MaxMCPHeaderNameBytes || (!isLowerLetter(name[0]) && !isUpperLetter(name[0])) {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if !isLowerLetter(c) && !isUpperLetter(c) && !isDigit(c) && c != '-' {
			return false
		}
	}
	return true
}

// forbiddenHeader reports whether lower, a header name in lower case, belongs to the protocol or the transport: the
// host, the message framing, the connection upgrade and trailer fields, the MCP session headers, and every proxy-*
// header, which a proxy in the path reads. A profile may not set them, so a secret never reaches a field the host or a
// proxy owns.
func forbiddenHeader(lower string) bool {
	switch lower {
	case "host", "content-length", "content-type", "accept", "transfer-encoding", "connection", "upgrade", "te",
		"trailer", "mcp-session-id", "mcp-protocol-version":
		return true
	}
	return strings.HasPrefix(lower, "proxy-")
}

// plainInstructionText reports whether text holds no control character other than newline, tab and carriage return.
// The Unicode control characters count, the C0 and DEL ones and the C1 range included; invalid UTF-8 is checked apart.
func plainInstructionText(text string) bool {
	for _, r := range text {
		if unicode.IsControl(r) && r != '\n' && r != '\t' && r != '\r' {
			return false
		}
	}
	return true
}

// enabledToolCount returns the number of tools the enabled servers of a document list in all. A disabled server
// carries no tool, so a tool it names is refused by the server check rather than counted here.
func enabledToolCount(servers map[string]MCPServer) int {
	total := 0
	for _, s := range servers {
		if s.Enabled {
			total += len(s.Tools)
		}
	}
	return total
}

// validSecretID reports whether id is 1 to 64 characters of a-z, 0-9, _ and -, starting with a letter or a digit.
func validSecretID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if i == 0 && !isLowerLetter(c) && !isDigit(c) {
			return false
		}
		if !isLowerLetter(c) && !isDigit(c) && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// hasControl reports whether s holds a control character, DEL included.
func hasControl(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

// isLowerLetter reports whether c is a-z.
func isLowerLetter(c byte) bool { return c >= 'a' && c <= 'z' }

// isUpperLetter reports whether c is A-Z.
func isUpperLetter(c byte) bool { return c >= 'A' && c <= 'Z' }

// isDigit reports whether c is 0-9.
func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// cloneMCPServer returns a copy of s whose maps and slices are not shared with s.
func cloneMCPServer(s MCPServer) MCPServer {
	out := s
	out.Headers = maps.Clone(s.Headers)
	out.Args = slices.Clone(s.Args)
	out.Tools = slices.Clone(s.Tools)
	return out
}
