package workerprofilev1

// Ref names the profile a work session runs under: the profile id, the version of its own document and the digest of the
// resolved document. It carries no secret value.
type Ref struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
	Digest  string `json:"digest"`
}

// SecretRef names a profile secret by its id and version. It never carries a value.
type SecretRef struct {
	ID      string `json:"id"`
	Version int64  `json:"version"`
}

// ProfileVersion is one saved version of a profile: its id, the id of the version it inherits from, its version number
// and the overrides it saves. The base profile has an empty ParentID.
type ProfileVersion struct {
	ID        string    `json:"id"`
	ParentID  string    `json:"parentId"`
	Version   int64     `json:"version"`
	Overrides Overrides `json:"overrides"`
}

// Overrides is the document a version saves. An absent key inherits. Instructions is a pointer, so an empty text is
// told apart from no text at all.
type Overrides struct {
	Instructions *string                   `json:"instructions,omitempty"`
	MCPServers   map[string]MCPServer      `json:"mcpServers,omitempty"`
	CLI          map[string]map[string]any `json:"cli,omitempty"`
}

// Resolved is the effective document of a profile after its chain is merged. The host receives it, and the digest of a
// session covers it.
type Resolved struct {
	Instructions string                    `json:"instructions"`
	MCPServers   map[string]MCPServer      `json:"mcpServers"`
	CLI          map[string]map[string]any `json:"cli"`
}

// MCPServer is one MCP server of a profile. The rules each field obeys are those of the domain: an HTTP server takes an
// https URL and secret headers, a stdio server takes a command and arguments, and a disabled server carries only its flag.
type MCPServer struct {
	Enabled   bool                 `json:"enabled"`
	Transport string               `json:"transport,omitempty"`
	URL       string               `json:"url,omitempty"`
	Headers   map[string]SecretRef `json:"headers,omitempty"`
	Command   string               `json:"command,omitempty"`
	Args      []string             `json:"args,omitempty"`
	Tools     []string             `json:"tools,omitempty"`
	ReadOnly  bool                 `json:"readOnly,omitempty"`
}

// BinaryManifest lists the stdio binaries of a worker: each absolute command with the lowercase hex SHA-256 that its binary
// is pinned to.
type BinaryManifest map[string]string
