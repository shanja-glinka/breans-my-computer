package personalrelease

import (
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"regexp"
)

// MaxFiles caps the number of payload files in one release.
const MaxFiles = 64

// MaxFileSize caps the size of one payload file in bytes. A larger file cannot be part of a release.
const MaxFileSize = 256 << 20

// releasePattern is the release label: the first 12 hex digits of the commit that the build was made from.
var releasePattern = regexp.MustCompile(`^[0-9a-f]{12}$`)

// Manifest is the signed description of one program release. Serial orders releases of one signer: a
// client installs a candidate only when its serial is above every serial it has installed. Next is the
// keys.next announcement: ParseManifest reads and checks it, but EncodeManifest never writes it, and it
// carries no trust of its own; a client adopts a key only through a transition in the chain.
type Manifest struct {
	// Release is the 12-digit lowercase hex label of the build.
	Release string
	// Serial is the number of this signature; it is at least 1.
	Serial uint64
	// Files lists the payload files with their hashed names, sizes and sha256 digests.
	Files []File
	// Next is the keys.next announcement read from release.json, or nil when the manifest carries none.
	// EncodeManifest does not write it.
	Next *Transition
}

// File is one payload file of a release.
type File struct {
	// Name is the file name as it is stored in the release; see FinalName.
	Name string
	// SHA256 is the content digest as 64 lowercase hex digits.
	SHA256 string
	// Size is the content length in bytes, between 1 and MaxFileSize.
	Size int64
}

// manifestWire is the JSON form of release.json.
type manifestWire struct {
	Schema  int        `json:"schema"`
	Release string     `json:"release"`
	Serial  uint64     `json:"serial"`
	Files   []fileWire `json:"files"`
	Keys    *keysWire  `json:"keys,omitempty"`
}

// fileWire is the JSON form of one payload file in release.json.
type fileWire struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// keysWire is the JSON form of the optional keys object of release.json.
type keysWire struct {
	Next *transitionEntryWire `json:"next"`
}

// transitionEntryWire is the JSON form of an announced key inside release.json.
type transitionEntryWire struct {
	N   int    `json:"n"`
	Key string `json:"key"`
}

// CheckRelease returns an error unless label is a release label: 12 lowercase hex digits.
func CheckRelease(label string) error {
	if !releasePattern.MatchString(label) {
		return fmt.Errorf("%w: release label must be 12 lowercase hex digits", ErrInvalid)
	}
	return nil
}

// ParseManifest decodes release.json without checking its signature. Use Verify to accept a manifest;
// ParseManifest exists for tools that read a manifest they produced or that a verified signature covers.
func ParseManifest(raw []byte) (Manifest, error) {
	if len(raw) > MaxManifestBytes {
		return Manifest{}, fmt.Errorf("%w: release.json is larger than %d bytes", ErrInvalid, MaxManifestBytes)
	}
	var wire manifestWire
	if err := strictDecode(raw, &wire); err != nil {
		return Manifest{}, err
	}
	if wire.Schema != SchemaVersion {
		return Manifest{}, fmt.Errorf("%w: unsupported manifest schema %d", ErrInvalid, wire.Schema)
	}
	m := Manifest{Release: wire.Release, Serial: wire.Serial}
	for _, f := range wire.Files {
		m.Files = append(m.Files, File(f))
	}
	if wire.Keys != nil {
		if wire.Keys.Next == nil {
			return Manifest{}, fmt.Errorf("%w: keys object without next", ErrInvalid)
		}
		pub, err := decodeKey(wire.Keys.Next.Key)
		if err != nil {
			return Manifest{}, err
		}
		m.Next = &Transition{N: wire.Keys.Next.N, Key: pub}
	}
	if err := m.validate(); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// EncodeManifest returns the release.json bytes of m: indented JSON with a final newline. The bytes are
// the ones that the signing key signs, so a manifest must be encoded once and the same bytes written and
// signed. EncodeManifest refuses a manifest that ParseManifest would refuse, but it never writes keys.next:
// this release tool announces no keys, so Manifest.Next is left out of the bytes even when it is set.
func EncodeManifest(m Manifest) ([]byte, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	wire := manifestWire{
		Schema: SchemaVersion, Release: m.Release, Serial: m.Serial,
	}
	for _, f := range m.Files {
		wire.Files = append(wire.Files, fileWire(f))
	}
	raw, err := json.MarshalIndent(wire, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode manifest: %w", err)
	}
	return append(raw, '\n'), nil
}

// validate checks every field of the manifest: the label, a serial of at least 1, one to MaxFiles files
// with unique names, valid digests and sizes, and an announced key with index at least 2.
func (m Manifest) validate() error {
	if err := CheckRelease(m.Release); err != nil {
		return err
	}
	if m.Serial == 0 {
		return fmt.Errorf("%w: serial must be at least 1", ErrInvalid)
	}
	if len(m.Files) == 0 || len(m.Files) > MaxFiles {
		return fmt.Errorf("%w: a release holds 1 to %d files", ErrInvalid, MaxFiles)
	}
	names := make(map[string]bool, len(m.Files))
	for _, f := range m.Files {
		if err := f.validate(); err != nil {
			return err
		}
		if names[f.Name] {
			return fmt.Errorf("%w: duplicate file name", ErrInvalid)
		}
		names[f.Name] = true
	}
	if m.Next != nil {
		if err := m.Next.validate(); err != nil {
			return err
		}
	}
	return nil
}

// validate checks one payload file: its digest, its size and that its name is the name FinalName gives it.
func (f File) validate() error {
	if !validSHA256(f.SHA256) {
		return fmt.Errorf("%w: sha256 must be 64 lowercase hex digits", ErrInvalid)
	}
	if f.Size < 1 || f.Size > MaxFileSize {
		return fmt.Errorf("%w: file size must be between 1 and %d bytes", ErrInvalid, MaxFileSize)
	}
	name, err := FinalName(f.Name, f.SHA256)
	if err != nil {
		return err
	}
	if name != f.Name {
		return fmt.Errorf("%w: file name does not match its content hash", ErrInvalid)
	}
	return nil
}

// validate checks an announced or transitioned key: the index is at least 2 and the key is 32 bytes.
func (t Transition) validate() error {
	if t.N < 2 {
		return fmt.Errorf("%w: transition index must be at least 2", ErrInvalid)
	}
	if len(t.Key) != ed25519.PublicKeySize {
		return fmt.Errorf("%w: public key must be 32 bytes", ErrInvalid)
	}
	return nil
}
