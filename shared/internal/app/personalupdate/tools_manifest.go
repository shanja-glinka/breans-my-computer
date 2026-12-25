package personalupdate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// MaxToolsManifestBytes bounds the separate signed desktop metadata payload.
const MaxToolsManifestBytes = 64 << 10

// ToolsManifest pins a desktop archive and an explicit native member map for each supported platform.
// It is a separate payload; the release manifest and its signature format stay unchanged.
type ToolsManifest struct {
	Schema    int                              `json:"schema"`
	Tool      string                           `json:"tool"`
	Version   string                           `json:"version"`
	Tarball   string                           `json:"tarball"`
	Integrity string                           `json:"integrity"`
	Targets   map[string]map[string]ToolMember `json:"targets"`
}

// ToolMember names an installed native file and its SHA-256 from the archive sidecar.
type ToolMember struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// DesktopMembers returns the only allowed native members, including the adjacent platform helper.
// Windows is excluded until the personal host supports it (IMPL-074).
func DesktopMembers(target string) map[string]string {
	platform, arch, ok := strings.Cut(target, "-")
	if !ok || (platform != "darwin" && platform != "linux") || (arch != "arm64" && arch != "amd64") {
		return nil
	}
	npmArch := strings.ReplaceAll(arch, "amd64", "x64")
	helper := "agent-desktop-macos-helper"
	if platform == "linux" {
		helper = "agent-desktop-linux-clipboard-owner"
	}
	return map[string]string{
		"package/bin/agent-desktop-" + platform + "-" + npmArch:  "agent-desktop",
		"package/bin/" + helper + "-" + platform + "-" + npmArch: helper,
	}
}

// ParseToolsManifest validates all platforms before metadata can be used, without contacting the network.
func ParseToolsManifest(raw []byte) (ToolsManifest, error) {
	var m ToolsManifest
	if len(raw) > MaxToolsManifestBytes {
		return m, ErrPayload
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return m, fmt.Errorf("tools metadata: %w", err)
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return m, ErrPayload
	}
	if m.Schema != 1 || m.Tool != clisupport.DesktopTool || m.Version != clisupport.DesktopVersion ||
		m.Tarball != "https://registry.npmjs.org/agent-desktop/-/agent-desktop-"+m.Version+".tgz" || len(m.Targets) != 4 {
		return m, ErrPayload
	}
	if err := RegistryURL(m.Tarball); err != nil {
		return m, err
	}
	if _, err := cliIntegrity(m.Integrity); err != nil {
		return m, err
	}
	for _, target := range []string{"darwin-arm64", "darwin-amd64", "linux-arm64", "linux-amd64"} {
		members := m.Targets[target]
		if len(members) != 2 {
			return m, ErrPayload
		}
		for member, name := range DesktopMembers(target) {
			f := members[member]
			hash, err := hex.DecodeString(f.SHA256)
			if f.Name != name || err != nil || len(hash) != sha256.Size || strings.ToLower(f.SHA256) != f.SHA256 {
				return m, ErrPayload
			}
		}
	}
	return m, nil
}

func toolsPayload(m personalrelease.Manifest) (*planned, error) {
	var found *planned
	for _, f := range m.Files {
		if strings.HasPrefix(f.Name, "tools-") && hashSuffix.MatchString(strings.TrimPrefix(f.Name, "tools-")) {
			if found != nil || f.Size <= 0 || f.Size > MaxToolsManifestBytes {
				return nil, ErrPayload
			}
			found = &planned{name: f.Name, plain: "tools.json", sha: f.SHA256, size: f.Size}
		}
	}
	return found, nil
}
