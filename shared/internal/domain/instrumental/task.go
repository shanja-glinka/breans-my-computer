// Package instrumental owns resumable, explicitly authorized tool tasks.
package instrumental

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
)

// Task failures distinguish refusal, integrity failure and unresolved effects.
var (
	ErrInvalid            = errors.New("invalid instrumental task")
	ErrDenied             = errors.New("instrumental capability denied")
	ErrIntegrity          = errors.New("instrumental workspace integrity failure")
	ErrConflict           = errors.New("instrumental task version conflict")
	ErrUnknown            = errors.New("instrumental effect requires reconciliation")
	ErrUnsupported        = errors.New("instrumental isolation unsupported")
	ErrNotFound           = errors.New("instrumental task not found")
	ErrWaitingChildren    = errors.New("instrumental task waiting for accepted children")
	ErrAwaitingAcceptance = errors.New("instrumental result awaits domain acceptance")
	ErrNotStarted         = errors.New("instrumental process not started")
)

// Action identifies a separately checked current capability.
type Action string

// Actions never imply authority to enable tools on ordinary conversation turns.
const (
	ActionWorkspace Action = "workspace"
	ActionProcess   Action = "process"
	ActionNetwork   Action = "network"
	ActionModel     Action = "model"
	ActionEffect    Action = "effect"
	ActionChildren  Action = "children"
	ActionAccept    Action = "accept"
)

// Bounds is the accepted hard resource envelope, independent of provider quota.
type Bounds struct {
	MaxFiles          int   `json:"maxFiles"`
	MaxWorkspaceBytes int64 `json:"maxWorkspaceBytes"`
	MaxOutputBytes    int64 `json:"maxOutputBytes"`
	TimeoutMS         int64 `json:"timeoutMs"`
	MaxRSSMB          int64 `json:"maxRssMb"`
	MaxProcesses      int   `json:"maxProcesses"`
	MaxChildren       int   `json:"maxChildren"`
	MaxDepth          int   `json:"maxDepth"`
}

// Valid requires concrete limits; zero never means unlimited.
func (b Bounds) Valid() bool {
	return b.MaxFiles > 0 && b.MaxFiles <= 4096 && b.MaxWorkspaceBytes > 0 && b.MaxWorkspaceBytes <= 64<<20 &&
		b.MaxOutputBytes > 0 && b.MaxOutputBytes <= 4<<20 && b.TimeoutMS > 0 && b.TimeoutMS <= 3600000 &&
		b.MaxRSSMB > 0 && b.MaxRSSMB <= 32768 && b.MaxProcesses > 0 && b.MaxProcesses <= 128 &&
		b.MaxChildren >= 0 && b.MaxChildren <= 64 && b.MaxDepth >= 0 && b.MaxDepth <= 8
}

// Allows checks every dimension without creating another quota allowance.
func (b Bounds) Allows(child Bounds) bool {
	return b.Contains(child) && child.MaxDepth < b.MaxDepth
}

// Contains checks an inclusive administrative grant envelope; child execution
// additionally consumes one depth level through Allows.
func (b Bounds) Contains(child Bounds) bool {
	return b.Valid() && child.Valid() && child.MaxFiles <= b.MaxFiles && child.MaxWorkspaceBytes <= b.MaxWorkspaceBytes &&
		child.MaxOutputBytes <= b.MaxOutputBytes && child.TimeoutMS <= b.TimeoutMS && child.MaxRSSMB <= b.MaxRSSMB &&
		child.MaxProcesses <= b.MaxProcesses && child.MaxChildren <= b.MaxChildren && child.MaxDepth <= b.MaxDepth
}

// Scope binds task data and deployment-approved tools to one owner and project.
// Paths are relative workspace subtrees; destinations and tools are exact IDs.
type Scope struct {
	OwnerID            string   `json:"ownerId"`
	ProjectID          string   `json:"projectId"`
	Paths              []string `json:"paths"`
	Tools              []string `json:"tools"`
	Destinations       []string `json:"destinations"`
	EffectDestinations []string `json:"effectDestinations,omitempty"`
}

// SafePath rejects absolute, escaping, credential and control paths.
func SafePath(p string) bool {
	if p == "" || len(p) > 1024 || strings.ContainsAny(p, "\\\x00\r\n") || strings.HasPrefix(p, "/") || path.Clean(p) != p || p == "." || strings.HasPrefix(p, "../") {
		return false
	}
	for part := range strings.SplitSeq(p, "/") {
		lower := strings.ToLower(part)
		if part == ".." || part == "." || strings.HasPrefix(lower, ".env") || slices.Contains([]string{".git", ".ssh", ".aws", ".codex", ".claude", ".config", "credentials", "auth.json", "id_rsa", "id_ed25519"}, lower) {
			return false
		}
	}
	return true
}

// Valid requires a finite, explicit filesystem and tool scope.
func (s Scope) Valid() bool {
	if s.OwnerID == "" || s.ProjectID == "" || len(s.Paths) == 0 || len(s.Paths) > 64 || len(s.Tools) > 64 || len(s.Destinations) > 64 || len(s.EffectDestinations) > 64 {
		return false
	}
	for _, p := range s.Paths {
		if !SafePath(p) {
			return false
		}
	}
	for _, items := range [][]string{s.Paths, s.Tools, s.Destinations, s.EffectDestinations} {
		seen := map[string]bool{}
		for _, item := range items {
			if item == "" || len(item) > 256 || seen[item] {
				return false
			}
			seen[item] = true
		}
	}
	return true
}

// ContainsPath checks a relative path against the accepted subtree allowlist.
func (s Scope) ContainsPath(p string) bool {
	if !SafePath(p) {
		return false
	}
	for _, prefix := range s.Paths {
		if p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return false
}

// Allows permits a child only to narrow all identity and resource scopes.
func (s Scope) Allows(child Scope) bool {
	if !s.Valid() || !child.Valid() || child.OwnerID != s.OwnerID || child.ProjectID != s.ProjectID {
		return false
	}
	for _, p := range child.Paths {
		if !s.ContainsPath(p) {
			return false
		}
	}
	for _, item := range child.Tools {
		if !slices.Contains(s.Tools, item) {
			return false
		}
	}
	for _, item := range child.Destinations {
		if !slices.Contains(s.Destinations, item) {
			return false
		}
	}
	for _, item := range child.EffectDestinations {
		if !slices.Contains(s.EffectDestinations, item) {
			return false
		}
	}
	return true
}

// File is an immutable bounded artifact with authenticated content bytes.
type File struct {
	Path       string `json:"path"`
	Digest     string `json:"digest"`
	Data       []byte `json:"data"`
	Executable bool   `json:"executable"`
}

// Snapshot is a complete scoped workspace revision, never an arbitrary archive.
type Snapshot struct {
	TaskID           string `json:"taskId"`
	OwnerID          string `json:"ownerId"`
	ProjectID        string `json:"projectId"`
	BaselineRevision string `json:"baselineRevision"`
	ParentDigest     string `json:"parentDigest,omitempty"`
	Files            []File `json:"files"`
	Digest           string `json:"digest"`
}

// Digest computes the SHA-256 identifier of immutable bytes.
func Digest(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }

// Seal canonicalizes paths and authenticates the complete revision.
func (s *Snapshot) Seal() error {
	slices.SortFunc(s.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	s.Digest = ""
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	s.Digest = Digest(raw)
	return nil
}

// Validate checks identity, revision, file hashes, scope and aggregate bounds.
func (s Snapshot) Validate(task Task) error {
	if s.TaskID != task.ID || s.OwnerID != task.Scope.OwnerID || s.ProjectID != task.Scope.ProjectID || s.BaselineRevision != task.BaselineRevision || len(s.Files) > task.Bounds.MaxFiles || s.Digest == "" {
		return ErrIntegrity
	}
	var total int64
	last := ""
	for _, f := range s.Files {
		if !task.Scope.ContainsPath(f.Path) || f.Path <= last || f.Digest != Digest(f.Data) || int64(len(f.Data)) > task.Bounds.MaxWorkspaceBytes-total {
			return ErrIntegrity
		}
		total += int64(len(f.Data))
		last = f.Path
	}
	expected := s.Digest
	if err := s.Seal(); err != nil || s.Digest != expected {
		return ErrIntegrity
	}
	return nil
}

// Change records a bounded addition, deletion or modification between revisions.
type Change struct{ Path, BeforeDigest, AfterDigest string }

// Diff compares real file manifests, preserving deletion and content identities.
func (s Snapshot) Diff(next Snapshot) []Change {
	before, after := map[string]string{}, map[string]string{}
	for _, f := range s.Files {
		before[f.Path] = f.Digest
	}
	for _, f := range next.Files {
		after[f.Path] = f.Digest
	}
	var changes []Change
	for p, hash := range before {
		if hash != after[p] {
			changes = append(changes, Change{p, hash, after[p]})
		}
		delete(after, p)
	}
	for p, hash := range after {
		changes = append(changes, Change{p, "", hash})
	}
	slices.SortFunc(changes, func(a, b Change) int { return strings.Compare(a.Path, b.Path) })
	return changes
}

// Task is the accepted immutable authority and resumable workspace baseline.
type Task struct {
	ID               string   `json:"id"`
	ParentID         string   `json:"parentId,omitempty"`
	RootID           string   `json:"rootId"`
	Version          int64    `json:"version"`
	ConnectionID     string   `json:"connectionId"`
	CLIGrantID       string   `json:"cliGrantId"`
	BaselineRevision string   `json:"baselineRevision"`
	Intent           string   `json:"intent"`
	Scope            Scope    `json:"scope"`
	Bounds           Bounds   `json:"bounds"`
	Workspace        Snapshot `json:"workspace"`
	Run              Run      `json:"run"`
}

// Run is the immutable accepted deployment tool and its bounded stdin payload.
// It never carries executable names, argv, host paths or a credential HOME.
type Run struct {
	Tool          string          `json:"tool"`
	Input         json.RawMessage `json:"input"`
	ModelDispatch bool            `json:"modelDispatch"`
}

// Validate refuses unbounded tasks and unverifiable accepted workspaces.
func (t Task) Validate() error {
	if t.ID == "" || t.RootID == "" || t.Version < 1 || t.ConnectionID == "" || t.CLIGrantID == "" || t.BaselineRevision == "" || t.Intent == "" || len(t.Intent) > 65536 || !t.Scope.Valid() || !t.Bounds.Valid() {
		return ErrInvalid
	}
	return t.Workspace.Validate(t)
}

// ChildAllowed requires an independent mutable session and a narrower envelope.
func (t Task) ChildAllowed(child Task) bool {
	return child.Validate() == nil && child.ParentID == t.ID && child.RootID == t.RootID && child.ID != t.ID && child.ConnectionID == t.ConnectionID && child.CLIGrantID == t.CLIGrantID && t.Scope.Allows(child.Scope) && t.Bounds.Allows(child.Bounds)
}

// SessionKey gives each task its own mutable session, including every child.
func (t Task) SessionKey() string {
	return "instrumental:" + t.Scope.OwnerID + ":" + t.Scope.ProjectID + ":" + t.ID
}

// DefinitionDigest binds the immutable accepted intent without its mutable
// workspace checkpoint, so restoring another revision does not change authority.
func (t Task) DefinitionDigest() string {
	t.Workspace = Snapshot{}
	raw, _ := json.Marshal(t)
	return Digest(raw)
}

// StopProof binds a durable runtime journal record and exact captured revision
// to one fenced host attempt. Only a trusted isolated executor creates it after
// proving every process stopped; a caller's boolean is insufficient evidence.
type StopProof struct {
	TaskID          string `json:"taskId"`
	AttemptID       string `json:"attemptId"`
	HostID          string `json:"hostId"`
	Fence           int64  `json:"fence"`
	WorkspaceDigest string `json:"workspaceDigest"`
	RuntimeDigest   string `json:"runtimeDigest"`
	JournalDigest   string `json:"journalDigest"`
}

// Valid checks a fully bound stopped-runtime checkpoint.
func (s StopProof) Valid() bool {
	return s.TaskID != "" && s.AttemptID != "" && s.HostID != "" && s.Fence > 0 &&
		validDigest(s.WorkspaceDigest) && validDigest(s.RuntimeDigest) && validDigest(s.JournalDigest)
}

func validDigest(value string) bool {
	raw, err := hex.DecodeString(value)
	return err == nil && len(raw) == sha256.Size && value == strings.ToLower(value)
}
