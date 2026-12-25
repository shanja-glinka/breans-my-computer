package personalupdate

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// DesktopInstaller installs the signed desktop tool only on an explicit owner request.
// Resolve never downloads or installs anything; all callers share the same desktop.lock.
type DesktopInstaller struct {
	Layout           Layout
	Builtin          personalrelease.KeySet
	Download         CLIDownload
	EmbeddedMetadata []byte
}

type desktopReceipt struct {
	Manifest ToolsManifest      `json:"manifest"`
	Target   string             `json:"target"`
	Files    map[string]cliFile `json:"files"`
}

func (i DesktopInstaller) metadata(ctx context.Context, version string) (ToolsManifest, error) {
	var m ToolsManifest
	release, dir, err := verifiedRelease(i.Layout, i.Builtin, version)
	if err != nil {
		return m, err
	}
	f, err := toolsPayload(release)
	if err != nil {
		return m, err
	}
	if f == nil {
		return m, ErrPayload
	}
	metadata := filepath.Join(dir, f.plain)
	if _, err := os.Lstat(metadata); errors.Is(err, os.ErrNotExist) && len(i.EmbeddedMetadata) != 0 {
		if err := i.Layout.checkReal(metadata); err != nil {
			return m, err
		}
		if err := stageFile(ctx, embeddedCLISource(i.EmbeddedMetadata), dir, *f); err != nil {
			return m, err
		}
	}
	if err := checkInstalled(i.Layout, metadata, *f); err != nil {
		return m, err
	}
	raw, err := readRegularCapped(metadata, MaxToolsManifestBytes)
	if err != nil {
		return m, err
	}
	return ParseToolsManifest(raw)
}

// Resolve returns only an already installed, verified native tool from the running signed release.
func (i DesktopInstaller) Resolve(ctx context.Context, version string) (string, error) {
	m, err := i.metadata(ctx, version)
	if err != nil {
		return "", err
	}
	return i.verify(m)
}

// Execute verifies signed metadata, serializes explicit installs, verifies SHA-512 before extraction, and publishes
// the binary and helper together by rename. Repeated requests reuse the same verified version without downloading.
func (i DesktopInstaller) Execute(ctx context.Context, version string) (string, error) {
	m, err := i.metadata(ctx, version)
	if err != nil {
		return "", err
	}
	if err := i.Layout.checkReal(i.Layout.State().Dir); err != nil {
		return "", err
	}
	lock, free, err := i.Layout.State().TryLock("desktop.lock")
	if err != nil {
		return "", err
	}
	if !free {
		return "", ErrBusy
	}
	defer func() { _ = lock.Release() }()
	final := i.directory(m)
	if err := i.checkDirs(final); err != nil {
		return "", err
	}
	if _, err := os.Lstat(final); err == nil {
		return i.verify(m)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if i.Download == nil {
		return "", errCLIDownload
	}
	if err := RegistryURL(m.Tarball); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return "", err
	}
	if err := i.checkDirs(final); err != nil {
		return "", err
	}
	partial, err := os.MkdirTemp(filepath.Dir(final), "."+m.Version+"-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(partial) }()
	if err := i.install(ctx, partial, m); err != nil {
		return "", err
	}
	if err := i.checkDirs(final); err != nil {
		return "", err
	}
	if err := os.Rename(partial, final); err != nil {
		return "", err
	}
	if err := syncDir(filepath.Dir(final)); err != nil {
		return "", err
	}
	return i.verify(m)
}

func (i DesktopInstaller) directory(m ToolsManifest) string {
	return filepath.Join(i.Layout.Home, "tools", m.Tool, m.Version)
}

func (i DesktopInstaller) checkDirs(final string) error {
	if err := i.Layout.checkReal(final); err != nil {
		return err
	}
	for _, dir := range []string{filepath.Join(i.Layout.Home, "tools"), filepath.Dir(final), final} {
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
			return ErrDamaged
		}
	}
	return nil
}

func (i DesktopInstaller) install(ctx context.Context, dir string, m ToolsManifest) error {
	body, err := i.Download(ctx, m.Tarball)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	tmp, err := createExclusive(dir, ".archive-", 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = tmp.Close() }()
	defer func() { _ = os.Remove(tmp.Name()) }()
	if n, err := io.Copy(tmp, io.LimitReader(body, MaxToolsTarballBytes+1)); err != nil {
		return err
	} else if n > MaxToolsTarballBytes {
		return errCLIArchive
	}
	target := runtime.GOOS + "-" + runtime.GOARCH
	files, err := extractDesktop(ctx, tmp, dir, m, target)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(desktopReceipt{Manifest: m, Target: target, Files: files})
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(dir, "receipt.json"), raw); err != nil {
		return err
	}
	return syncDir(dir)
}

func (i DesktopInstaller) verify(m ToolsManifest) (string, error) {
	dir := i.directory(m)
	if err := i.checkDirs(dir); err != nil {
		return "", err
	}
	if err := i.Layout.checkReal(filepath.Join(dir, "receipt.json")); err != nil {
		return "", err
	}
	raw, err := readRegularCapped(filepath.Join(dir, "receipt.json"), MaxToolsManifestBytes)
	if err != nil {
		return "", err
	}
	var r desktopReceipt
	if err := json.Unmarshal(raw, &r); err != nil {
		return "", ErrDamaged
	}
	target := runtime.GOOS + "-" + runtime.GOARCH
	if !reflect.DeepEqual(r.Manifest, m) || r.Target != target || len(r.Files) != 2 || len(m.Targets[target]) != 2 {
		return "", ErrDamaged
	}
	for _, f := range m.Targets[target] {
		file := r.Files[f.Name]
		if file.Size <= 0 || file.Size > maxCLIBinary || file.SHA256 != f.SHA256 || !file.Executable {
			return "", ErrDamaged
		}
		if err := checkInstalled(i.Layout, filepath.Join(dir, f.Name), planned{sha: f.SHA256, size: file.Size}); err != nil {
			return "", err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	if len(entries) != 3 {
		return "", ErrDamaged
	}
	return filepath.Join(dir, "agent-desktop"), nil
}
