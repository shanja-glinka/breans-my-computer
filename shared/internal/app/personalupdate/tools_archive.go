package personalupdate

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"maps"
	"path/filepath"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
)

// MaxToolsTarballBytes bounds the single archive containing all desktop platforms.
const MaxToolsTarballBytes = 256 << 20

func verifyToolsArchive(src io.ReadSeeker, integrity string) error {
	want, err := cliIntegrity(integrity)
	if err != nil {
		return err
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha512.New()
	n, err := io.Copy(h, io.LimitReader(src, MaxToolsTarballBytes+1))
	if err != nil {
		return err
	}
	if n > MaxToolsTarballBytes || subtle.ConstantTimeCompare(want, h.Sum(nil)) != 1 {
		return errCLIIntegrity
	}
	_, err = src.Seek(0, io.SeekStart)
	return err
}

// DiscoverDesktop verifies integrity before reading the archive and derives every member hash from its sidecar.
// It verifies the corresponding native content too; no archive code is executed or extracted by the builder.
func DiscoverDesktop(ctx context.Context, src io.ReadSeeker, integrity, tarball string) (ToolsManifest, error) {
	m := ToolsManifest{Schema: 1, Tool: clisupport.DesktopTool, Version: clisupport.DesktopVersion, Tarball: tarball, Integrity: integrity, Targets: map[string]map[string]ToolMember{}}
	if err := RegistryURL(tarball); err != nil {
		return m, err
	}
	if err := verifyToolsArchive(src, integrity); err != nil {
		return m, err
	}
	wanted := map[string]string{}
	for _, target := range []string{"darwin-arm64", "darwin-amd64", "linux-arm64", "linux-amd64"} {
		maps.Copy(wanted, DesktopMembers(target))
	}
	hashes, sidecars := map[string]string{}, map[string]string{}
	err := walkCLIArchive(ctx, src, func(h *tar.Header, r io.Reader) error {
		if _, ok := wanted[h.Name]; ok {
			if h.Typeflag != tar.TypeReg || h.Size <= 0 {
				return errCLIArchive
			}
			hash := sha256.New()
			if _, err := io.Copy(hash, r); err != nil {
				return err
			}
			hashes[h.Name] = hex.EncodeToString(hash.Sum(nil))
		} else if member, ok := strings.CutSuffix(h.Name, ".sha256"); ok && wanted[member] != "" {
			if h.Typeflag != tar.TypeReg || h.Size > 256 {
				return errCLIArchive
			}
			raw, err := io.ReadAll(r)
			if err != nil {
				return err
			}
			sidecars[member] = strings.TrimSpace(string(raw))
		}
		return nil
	})
	if err != nil {
		return m, err
	}
	for _, target := range []string{"darwin-arm64", "darwin-amd64", "linux-arm64", "linux-amd64"} {
		members := map[string]ToolMember{}
		for member, name := range DesktopMembers(target) {
			if hashes[member] == "" || hashes[member] != sidecars[member] {
				return m, errCLIIntegrity
			}
			members[member] = ToolMember{Name: name, SHA256: sidecars[member]}
		}
		m.Targets[target] = members
	}
	return m, nil
}

func extractDesktop(ctx context.Context, src io.ReadSeeker, dir string, m ToolsManifest, target string) (map[string]cliFile, error) {
	// This pass always happens after verification of the entire compressed stream.
	if err := verifyToolsArchive(src, m.Integrity); err != nil {
		return nil, err
	}
	members := m.Targets[target]
	files, sidecars := map[string]cliFile{}, map[string]string{}
	err := walkCLIArchive(ctx, src, func(h *tar.Header, r io.Reader) error {
		if f, ok := members[h.Name]; ok {
			if h.Typeflag != tar.TypeReg || h.Size <= 0 {
				return errCLIArchive
			}
			file, err := writeCLIFile(r, filepath.Join(dir, f.Name), h.Size, true)
			if err != nil {
				return err
			}
			if file.SHA256 != f.SHA256 {
				return errCLIIntegrity
			}
			files[f.Name] = file
		} else if member, ok := strings.CutSuffix(h.Name, ".sha256"); ok && members[member].Name != "" {
			if h.Typeflag != tar.TypeReg || h.Size > 256 {
				return errCLIArchive
			}
			raw, err := io.ReadAll(r)
			if err != nil {
				return err
			}
			sidecars[member] = strings.TrimSpace(string(raw))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for member, f := range members {
		if files[f.Name].Size <= 0 || sidecars[member] != f.SHA256 {
			return nil, errCLIIntegrity
		}
	}
	return files, nil
}
