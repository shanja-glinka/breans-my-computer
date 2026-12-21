package personalupdate

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
)

// MaxCLITarballBytes bounds each compressed native package in the builder and the personal installer.
const MaxCLITarballBytes = 256 << 20

// cliFile records the content and normalized execution mode of one installed file.
type cliFile struct {
	SHA256     string `json:"sha256"`
	Size       int64  `json:"size"`
	Executable bool   `json:"executable,omitempty"`
}

// DiscoverCodexBin checks the whole tarball's SHA-512 before discovering its sole native bin/codex member.
// It reads a bounded archive without extracting files; malformed paths, links or ambiguous binaries refuse the build.
func DiscoverCodexBin(ctx context.Context, src io.ReadSeeker, integrity string) (string, error) {
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	want, err := cliIntegrity(integrity)
	if err != nil {
		return "", err
	}
	h := sha512.New()
	n, err := io.Copy(h, io.LimitReader(src, MaxCLITarballBytes+1))
	if err != nil || n > MaxCLITarballBytes || subtle.ConstantTimeCompare(h.Sum(nil), want) != 1 {
		return "", errCLIIntegrity
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	var bin string
	err = walkCLIArchive(ctx, src, func(h *tar.Header, _ io.Reader) error {
		if _, err := codexTreeRoot(h.Name); err != nil {
			return nil
		}
		if h.Typeflag != tar.TypeReg || h.Size == 0 || bin != "" {
			return errCLIArchive
		}
		bin = h.Name
		return nil
	})
	if err != nil {
		return "", err
	}
	if bin == "" {
		return "", errCLIArchive
	}
	return bin, nil
}

func codexTreeRoot(bin string) (string, error) {
	parts := strings.Split(bin, "/")
	if !safeCLIMember(bin) || len(parts) != 5 || parts[0] != "package" || parts[1] != "vendor" ||
		!validRel(parts[2]) || parts[3] != "bin" || parts[4] != "codex" {
		return "", errCLIArchive
	}
	return strings.Join(parts[:3], "/"), nil
}

func extractCLITree(ctx context.Context, src io.Reader, dir, member string) (map[string]cliFile, error) {
	root, err := codexTreeRoot(member)
	if err != nil {
		return nil, err
	}
	files := map[string]cliFile{}
	dirs := map[string]bool{dir: true}
	makeDirs := func(target string) error {
		var missing []string
		for cur := target; cur != dir && !dirs[cur]; cur = filepath.Dir(cur) {
			missing = append(missing, cur)
		}
		if len(dirs)+len(files)+len(missing) > maxCLIEntries {
			return errCLIArchive
		}
		for _, path := range slices.Backward(missing) {
			if err := os.Mkdir(path, 0o700); err != nil {
				return err
			}
			dirs[path] = true
		}
		return nil
	}
	err = walkCLIArchive(ctx, src, func(h *tar.Header, r io.Reader) error {
		name := strings.TrimSuffix(h.Name, "/")
		if !strings.HasPrefix(name, root+"/") {
			return nil
		}
		rel := strings.TrimPrefix(name, root+"/")
		if !safeCLIMember(rel) || rel == "receipt.json" {
			return errCLIArchive
		}
		target := filepath.Join(dir, filepath.FromSlash(rel))
		if err := (Layout{Home: dir}).checkReal(target); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir {
			return makeDirs(target)
		}
		if err := makeDirs(filepath.Dir(target)); err != nil {
			return err
		}
		if len(dirs)+len(files) >= maxCLIEntries {
			return errCLIArchive
		}
		file, err := writeCLIFile(r, target, h.Size, h.Mode&0o111 != 0 || name == member)
		if err != nil {
			return err
		}
		files[rel] = file
		return nil
	})
	if err != nil {
		return nil, err
	}
	if file, ok := files["bin/codex"]; !ok || file.Size == 0 {
		return nil, errCLIArchive
	}
	// Persist nested directory entries before publishing the entire version by rename.
	ordered := make([]string, 0, len(dirs))
	for path := range dirs {
		ordered = append(ordered, path)
	}
	sort.Slice(ordered, func(a, b int) bool { return len(ordered[a]) > len(ordered[b]) })
	for _, path := range ordered {
		if err := syncDir(path); err != nil {
			return nil, err
		}
	}
	return files, nil
}

func writeCLIFile(src io.Reader, target string, size int64, executable bool) (cliFile, error) {
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // validated member inside private staging; exclusive and no-follow
	if err != nil {
		return cliFile{}, err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(src, size+1))
	mode := os.FileMode(0o644)
	if executable {
		mode = 0o755
	}
	modeErr := out.Chmod(mode)
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil || modeErr != nil || syncErr != nil || closeErr != nil || n != size {
		return cliFile{}, errCLIArchive
	}
	return cliFile{SHA256: hex.EncodeToString(h.Sum(nil)), Size: size, Executable: executable}, nil
}

func verifyCLITree(l Layout, dir string, files map[string]cliFile) (string, error) {
	if len(files) == 0 || len(files) > maxCLIEntries {
		return "", ErrDamaged
	}
	var total int64
	for name, f := range files {
		if !safeCLIMember(name) || len(name) > 256 || name == "receipt.json" || f.Size < 0 || f.Size > maxCLIBinary || len(f.SHA256) != sha256.Size*2 {
			return "", ErrDamaged
		}
		total += f.Size
		if total > maxCLIArchive {
			return "", ErrDamaged
		}
	}
	if bin, ok := files["bin/codex"]; !ok || !bin.Executable || bin.Size == 0 {
		return "", ErrDamaged
	}
	seen := 0
	entries := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		entries++
		if entries > maxCLIEntries+1 {
			return ErrDamaged
		}
		if err := l.checkReal(path); err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o022 != 0 {
			return ErrDamaged
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil || !info.Mode().IsRegular() {
			return ErrDamaged
		}
		rel = filepath.ToSlash(rel)
		if rel == "receipt.json" {
			return nil
		}
		f, ok := files[rel]
		if !ok || (info.Mode().Perm()&0o100 != 0) != f.Executable {
			return ErrDamaged
		}
		matches, err := fileMatches(path, f.Size, f.SHA256)
		if err != nil || !matches {
			return ErrDamaged
		}
		seen++
		return nil
	})
	if err != nil {
		return "", err
	}
	if seen != len(files) {
		return "", ErrDamaged
	}
	return filepath.Join(dir, "bin", "codex"), nil
}
