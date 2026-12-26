package personalupdate

import (
	"bytes"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// MaxCLIManifestBytes bounds the signed CLI metadata read by the builder and personal program.
const MaxCLIManifestBytes = 64 << 10

// CLIManifest is the separate CLI payload of a signed release; it does not extend the release manifest schema.
type CLIManifest struct {
	// Schema is the CLI payload version, currently one.
	Schema int `json:"schema"`
	// CLI pins both supported executors.
	CLI map[string]CLISpec `json:"cli"`
}

// CLISpec pins an executor's install version and native npm packages by GOOS-GOARCH.
type CLISpec struct {
	// Version is the exact version the release build resolved: the newest stable one inside the supported range of
	// clisupport (D-172 item 2). The installer takes it from this signed list, never from the registry.
	Version string `json:"version"`
	// Targets maps GOOS-GOARCH to its native npm package.
	Targets map[string]CLITarget `json:"targets"`
}

// CLITarget names the npm tarball, its SHA-512 integrity and the executable member to select.
// Claude installs that member alone; Codex retains its enclosing vendor platform tree.
type CLITarget struct {
	// Package is the scoped npm package name, after resolving any npm alias.
	Package string `json:"package"`
	// Version is the exact native package version, including a platform suffix when npm uses one.
	Version string `json:"version"`
	// Tarball is the HTTPS URL on registry.npmjs.org.
	Tarball string `json:"tarball"`
	// Integrity is the registry's SHA-512 integrity string.
	Integrity string `json:"integrity"`
	// Bin is the regular executable member discovered inside the tarball.
	Bin string `json:"bin"`
}

// ParseCLIManifest strictly decodes bounded CLI metadata and checks every platform before it can be used or shipped.
func ParseCLIManifest(raw []byte) (CLIManifest, error) {
	var m CLIManifest
	if len(raw) > MaxCLIManifestBytes {
		return m, errors.New("слишком большой список CLI")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return m, fmt.Errorf("список CLI: %w", err)
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return m, errors.New("лишние данные в списке CLI")
	}
	if m.Schema != 1 || len(m.CLI) != 2 {
		return m, errors.New("неподдерживаемая схема списка CLI")
	}
	for _, executor := range []string{clisupport.Claude, clisupport.Codex} {
		s := m.CLI[executor]
		if !clisupport.IsRunnable(executor, s.Version) || len(s.Targets) != 4 {
			return m, fmt.Errorf("список CLI не соответствует реестру %s", executor)
		}
		for _, target := range []string{"darwin-arm64", "darwin-amd64", "linux-amd64", "linux-arm64"} {
			t := s.Targets[target]
			if t.Version != s.Version && !strings.HasPrefix(t.Version, s.Version+"-") {
				return m, fmt.Errorf("версия пакета %s %s отличается от реестра", executor, target)
			}
			if err := validateCLITarget(t); err != nil {
				return m, fmt.Errorf("%s %s: %w", executor, target, err)
			}
			if executor == clisupport.Codex {
				root, err := codexTreeRoot(t.Bin)
				if err != nil || root != "package/vendor/"+CodexVendorTarget(target) {
					return m, fmt.Errorf("неверный bin/codex для %s", target)
				}
			}
		}
	}
	return m, nil
}

// CodexVendorTarget names the native tree of a supported Codex installation for GOOS-GOARCH.
// Both the release archive and the owner's npm installation use this layout.
func CodexVendorTarget(platform string) string {
	return map[string]string{
		"darwin-arm64": "aarch64-apple-darwin", "darwin-amd64": "x86_64-apple-darwin",
		"linux-amd64": "x86_64-unknown-linux-musl", "linux-arm64": "aarch64-unknown-linux-musl",
	}[platform]
}

// RegistryURL refuses every origin except the public npm HTTPS registry, including redirect destinations.
func RegistryURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "registry.npmjs.org" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" || u.RawPath != "" ||
		!strings.HasPrefix(u.Path, "/") || path.Clean(u.Path) != u.Path || strings.Contains(u.Path, "\\") {
		return errors.New("разрешён только HTTPS registry.npmjs.org")
	}
	return nil
}

func validateCLITarget(t CLITarget) error {
	if !strings.HasPrefix(t.Package, "@") || strings.Count(t.Package, "/") != 1 ||
		!validRel(strings.TrimPrefix(t.Package, "@")) || t.Version == "" || len(t.Version) > 100 || !validRel(t.Version) || strings.Contains(t.Version, "/") {
		return errors.New("неверный пакет CLI")
	}
	if err := RegistryURL(t.Tarball); err != nil {
		return err
	}
	if !strings.HasSuffix(t.Tarball, ".tgz") || !safeCLIMember(t.Bin) || !strings.HasPrefix(t.Bin, "package/") || len(t.Bin) > 256 {
		return errors.New("неверный путь CLI в пакете")
	}
	_, err := cliIntegrity(t.Integrity)
	return err
}

// CLIMirrorFile is the name of a package's archive on the mirror of the product server (D-180): the SHA-512 of the archive in hex
// and ".tgz", so the name itself says which bytes the file must hold. It is the one place that builds the name: the installer asks for
// it and the build step that fills the mirror writes it.
func CLIMirrorFile(integrity string) (string, error) {
	digest, err := cliIntegrity(integrity)
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(digest) + ".tgz", nil
}

func cliIntegrity(text string) ([]byte, error) {
	if !strings.HasPrefix(text, "sha512-") {
		return nil, errors.New("нет SHA-512 integrity пакета CLI")
	}
	digest, err := base64.StdEncoding.Strict().DecodeString(strings.TrimPrefix(text, "sha512-"))
	if err != nil || len(digest) != sha512.Size {
		return nil, errors.New("неверный SHA-512 integrity пакета CLI")
	}
	return digest, nil
}

func safeCLIMember(name string) bool {
	return name != "" && name != "." && !strings.HasPrefix(name, "/") &&
		!strings.Contains(name, "\\") && !strings.Contains(name, ":") &&
		path.Clean(name) == name && !strings.HasPrefix(name, "../") && name != ".."
}

// CLIManualCommand is the explicit manual recovery command: npm installs the newest stable version of the supported
// range of the registry (D-172), the same choice a release build makes. The range is quoted for the shell.
func CLIManualCommand(executor string) string { return clisupport.ManualInstallCommand(executor) }
