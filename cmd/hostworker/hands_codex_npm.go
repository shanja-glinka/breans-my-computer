package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// codexHandsBinary keeps the npm entry point for inventory but proves and pins the
// native program for both the probe and the session. A copy of bin/codex.js alone
// loses its npm dependencies when placed in the private launch directory.
func (p *handsProbe) codexHandsBinary(selected ports.Binary) (ports.Binary, error) {
	entry := selected.Path
	if !strings.HasSuffix(entry, "/node_modules/@openai/codex/bin/codex.js") {
		return selected, nil
	}
	platform := runtime.GOOS + "-" + runtime.GOARCH
	target := personalupdate.CodexVendorTarget(platform)
	root := filepath.Dir(filepath.Dir(entry))
	version, ok := installedCodexVersion(filepath.Join(root, "package.json"), "@openai/codex")
	if target == "" || !ok {
		return ports.Binary{}, errCodexPackage
	}
	suffix := strings.Replace(platform, "amd64", "x64", 1)
	name := "codex-" + suffix
	// npm can put the platform package under the wrapper or alongside it.
	for _, packageDir := range []string{filepath.Join(root, "node_modules", "@openai", name), filepath.Join(filepath.Dir(root), name)} {
		if _, err := os.Lstat(packageDir); errors.Is(err, os.ErrNotExist) {
			continue
		}
		native := filepath.Join(packageDir, "vendor", target)
		path := filepath.Join(native, "bin", "codex")
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil || resolved != path {
			return ports.Binary{}, errCodexPackage
		}
		if v, ok := installedCodexVersion(filepath.Join(packageDir, "package.json"), "@openai/codex"); !ok || v != version+"-"+suffix {
			return ports.Binary{}, errCodexPackage
		}
		if v, ok := installedCodexVersion(filepath.Join(native, codexPackageFile), ""); !ok || v != version {
			return ports.Binary{}, errCodexPackage
		}
		return p.runner.Resolve(path)
	}
	return ports.Binary{}, errCodexPackage
}

var errCodexPackage = errors.New("cannot identify the native executable of this Codex npm package")

// codexPackageMatches checks the pinned program's own answer even during an
// interrupted npm upgrade. Standalone executables have no npm package to check.
func codexPackageMatches(path, version string) bool {
	root := filepath.Dir(filepath.Dir(path))
	vendor := filepath.Dir(root)
	platformPackage := filepath.Dir(vendor)
	if filepath.Base(vendor) != "vendor" || !strings.HasPrefix(filepath.Base(platformPackage), "codex-") ||
		!strings.HasSuffix(filepath.Dir(platformPackage), "/node_modules/@openai") {
		return true
	}
	declared, ok := installedCodexVersion(filepath.Join(root, codexPackageFile), "")
	return ok && declared == version
}

func installedCodexVersion(path, name string) (string, bool) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return "", false
	}
	defer func() { _ = root.Close() }()
	base := filepath.Base(path)
	info, err := root.Lstat(base)
	if err != nil || !info.Mode().IsRegular() || info.Size() > personalupdate.MaxCLIManifestBytes {
		return "", false
	}
	file, err := root.Open(base)
	if err != nil {
		return "", false
	}
	defer func() { _ = file.Close() }()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		return "", false
	}
	raw, err := io.ReadAll(io.LimitReader(file, personalupdate.MaxCLIManifestBytes+1))
	var pkg struct{ Name, Version string }
	if err != nil || len(raw) > personalupdate.MaxCLIManifestBytes || json.Unmarshal(raw, &pkg) != nil || pkg.Version == "" || name != "" && pkg.Name != name {
		return "", false
	}
	return pkg.Version, true
}
