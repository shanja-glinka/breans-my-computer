package orchestration

import (
	"maps"
	"net/url"
	"slices"
)

// WorkerLaunch is the part of a resolved worker profile that one work session launch uses (IMPL-059 B8d2b). It holds
// only what the launch needs: the instructions, the HTTP servers the session may call, and the whitelisted CLI keys of
// each executor. It carries no header value and no secret reference, so a launch cannot leak one.
type WorkerLaunch struct {
	// Mode is [WorkProfileRead] or [WorkProfileWrite]. A read launch keeps only the servers marked ReadOnly.
	Mode string
	// Instructions is the profile text; the launch appends it to the product instructions, never replaces them.
	Instructions string
	// Servers are the HTTP servers the session may call, in name order.
	Servers []WorkerLaunchServer
	// CLI holds the whitelisted keys of each executor, copied from the document.
	CLI map[string]map[string]any
}

// WorkerLaunchServer is one server of a launch: its name, the tools the session may list and call, and whether a read
// session may use it. ReadOnly also lets the CLI auto-approve its tools.
type WorkerLaunchServer struct {
	// Name is the server name of the profile, which is also the last segment of its host route.
	Name string
	// Tools lists the tool names the session may list and call on the server.
	Tools []string
	// ReadOnly reports that the administrator marked the server read-only.
	ReadOnly bool
}

// NewWorkerLaunch validates doc for a session in mode and builds its launch part. It checks the whole document with
// [ValidateWorkerProfile] and an empty binary manifest, so an enabled stdio server is refused, and it refuses a mode
// that is neither read nor write. A read launch keeps only the enabled HTTP servers marked ReadOnly. The result holds
// copies of every list and map, so the caller may keep it beside the document.
func NewWorkerLaunch(doc ResolvedWorkerProfile, mode string) (WorkerLaunch, error) {
	if mode != WorkProfileRead && mode != WorkProfileWrite {
		return WorkerLaunch{}, ErrInvalid
	}
	if err := ValidateWorkerProfile(doc, MCPBinaryManifest{}); err != nil {
		return WorkerLaunch{}, err
	}
	out := WorkerLaunch{Mode: mode, Instructions: doc.Instructions, CLI: make(map[string]map[string]any, len(doc.CLI))}
	for _, name := range slices.Sorted(maps.Keys(doc.MCPServers)) {
		s := doc.MCPServers[name]
		if !s.Enabled || s.Transport != MCPTransportHTTP || mode == WorkProfileRead && !s.ReadOnly {
			continue
		}
		if !ValidWorkerServerName(name) {
			return WorkerLaunch{}, NewWorkerProfileError(WorkerProfileBadServerName)
		}
		out.Servers = append(out.Servers, WorkerLaunchServer{Name: name, Tools: slices.Clone(s.Tools), ReadOnly: s.ReadOnly})
	}
	for executor, keys := range doc.CLI {
		out.CLI[executor] = maps.Clone(keys)
	}
	return out, nil
}

// Empty reports whether the launch changes nothing: no instructions, no server and no CLI key. A session on an empty
// launch runs exactly as a session without a profile.
func (w WorkerLaunch) Empty() bool {
	if w.Instructions != "" || len(w.Servers) > 0 {
		return false
	}
	for _, keys := range w.CLI {
		if len(keys) > 0 {
			return false
		}
	}
	return true
}

// IsEmptyWorkerProfileDigest reports whether digest is the digest of the document with no instructions, servers or CLI
// keys: the document of the base profile before any version was saved. A session that records it has no profile to run.
// An empty digest is never empty-document, so a missing reference is never mistaken for one.
func IsEmptyWorkerProfileDigest(digest string) bool {
	sum, err := WorkerProfileDigest(ResolvedWorkerProfile{})
	return err == nil && digest != "" && digest == sum
}

// WorkerRouteURL returns the host route of the external server name on the listener at address: the origin of address
// with the path [WorkerMCPPath] of name. The address is the product listener's, http://127.0.0.1:port/mcp; anything
// else, and a name that is not a valid server name, is [ErrInvalid].
func WorkerRouteURL(address, name string) (string, error) {
	if !ValidWorkerServerName(name) {
		return "", ErrInvalid
	}
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.Path != "/mcp" ||
		u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", ErrInvalid
	}
	u.Path = WorkerMCPPath(name)
	return u.String(), nil
}
