package contextstate

import (
	"encoding/json"
	"errors"
	"path"
	"regexp"
)

// ErrNativeUnusable means native files cannot establish a compatible continuation.
var ErrNativeUnusable = errors.New("native state unusable")

// NativeBinding binds opaque files to the exact accepted account, session,
// runtime and canonical source coverage. RequesterID is the admitted tenant
// boundary; it does not replace the separate credential owner or payer.
// Coverage is an immutable origin-owned manifest, not a provider handle.
type NativeBinding struct {
	Origin, ContainerID, RequesterID, AgentID   string
	BehaviorVersion                             int64
	BehaviorDigest, ProfileDigest               string
	SessionID                                   string
	SessionGeneration                           int64
	HostID                                      string
	HostGeneration                              int64
	PrincipalID, CredentialOwnerID              string
	CredentialGeneration                        int64
	CredentialVersion                           string
	ConnectionID                                string
	ConnectionGeneration                        int64
	GrantID, PolicyID                           string
	GrantGeneration, PolicyRevision             int64
	Provider, AuthKind, Executor, Model, Effort string
	CLIVersion, BinaryDigest, Workspace         string
	CapabilityRevision                          int64
	CoveredRevisionID, SourceManifestDigest     string
	VisibilityEpoch                             int64
	NativeHandle, FileContract                  string
}

// Validate refuses incomplete passports and unsupported file layouts. Only the
// explicit synthetic fixture currently has an approved file contract. Generic
// resume capability and official CLI version probes do not grant this capability.
func (b NativeBinding) Validate() error {
	if b.Origin == "" || b.ContainerID == "" || b.RequesterID == "" || b.AgentID == "" || b.BehaviorVersion <= 0 ||
		b.BehaviorDigest == "" || b.ProfileDigest == "" || b.SessionID == "" || b.SessionGeneration <= 0 ||
		b.HostID == "" || b.HostGeneration <= 0 || b.PrincipalID == "" || b.CredentialOwnerID == "" || b.CredentialGeneration <= 0 || b.CredentialVersion == "" ||
		b.ConnectionID == "" || b.ConnectionGeneration <= 0 || b.GrantID == "" || b.GrantGeneration <= 0 || b.PolicyID == "" || b.PolicyRevision <= 0 || b.Model == "" || b.Effort == "" || b.CLIVersion == "" ||
		b.BinaryDigest == "" || b.Workspace == "" || b.CapabilityRevision <= 0 || b.CoveredRevisionID == "" ||
		b.SourceManifestDigest == "" || b.VisibilityEpoch <= 0 || !regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`).MatchString(b.NativeHandle) {
		return ErrNativeUnusable
	}
	if b.FileContract != "native-files:synthetic-transcript-v1" || b.Provider != "fake" || b.Executor != "fake" || b.AuthKind != "fake" {
		return ErrNativeUnusable
	}
	return nil
}

// NativePaths returns the complete noncredential file allowlist of the verified
// adapter contract. No HOME, credential file, index, database or workspace walk
// is authorized. Real CLI layouts stay unsupported until verified separately.
func (b NativeBinding) NativePaths() ([]string, error) {
	if err := b.Validate(); err != nil {
		return nil, err
	}
	return []string{path.Join("sessions", b.NativeHandle+".jsonl")}, nil
}

// NativeFile seals the exact byte count and digest of one allowlisted file.
type NativeFile struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Digest string `json:"digest"`
}

// NativeManifest binds the complete filesystem artifact to canonical coverage.
// It remains tentative until its origin accepts semantics; sealing is not
// permission to send a delta or to execute anything in a transcript.
type NativeManifest struct {
	Version int           `json:"version"`
	Binding NativeBinding `json:"binding"`
	Files   []NativeFile  `json:"files"`
}

// NativeReference is the trusted digest returned by capture. Restore requires
// this digest from its trusted caller, never a self-reported digest in the files.
type NativeReference struct {
	ManifestDigest string `json:"manifestDigest"`
}

// Seal validates completeness and deterministically hashes the manifest.
func (m NativeManifest) Seal() (NativeReference, error) {
	paths, err := m.Binding.NativePaths()
	if err != nil || m.Version != 1 || len(m.Files) != len(paths) {
		return NativeReference{}, ErrNativeUnusable
	}
	for i, f := range m.Files {
		if f.Path != paths[i] || f.Bytes <= 0 || !validNativeDigest(f.Digest) {
			return NativeReference{}, ErrNativeUnusable
		}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return NativeReference{}, ErrNativeUnusable
	}
	return NativeReference{ManifestDigest: Digest(raw)}, nil
}

// Valid reports whether the reference carries a SHA-256 manifest address.
func (r NativeReference) Valid() bool { return validNativeDigest(r.ManifestDigest) }

func validNativeDigest(d string) bool {
	return regexp.MustCompile(`^sha256:[0-9a-f]{64}$`).MatchString(d)
}
