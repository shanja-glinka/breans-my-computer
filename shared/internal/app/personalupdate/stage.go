package personalupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// hashSuffix matches the 16 hex digits that a hashed payload name ends with.
var hashSuffix = regexp.MustCompile(`^[0-9a-f]{16}$`)

// planned is one payload file that a version directory needs: its name in the release, its plain name in the
// directory, and the content that the manifest promises.
type planned struct {
	name  string
	plain string
	sha   string
	size  int64
}

// SpeechProgram is the installed name of the speech command in a version directory.
const SpeechProgram = "breans-speech"

// optionalPrograms keeps releases built before either command installable.
func optionalPrograms() []string { return []string{"workcore", SpeechProgram} }

// plan selects the payload files of one platform from the manifest: hostworker and hostpair for goos/goarch, and the
// scripts breans.sh and shim.sh. A release
// without one of them is ErrPayload, because it cannot be run. The
// optional programs of the platform (workcore and breans-speech) and the CLI metadata are added when the release has them.
func plan(m personalrelease.Manifest, goos, goarch string) ([]planned, error) {
	var out []planned
	for _, plain := range []string{"hostworker", "hostpair"} {
		found := platformFile(m, plain, goos, goarch)
		if found == nil {
			return nil, fmt.Errorf("%w: the release has no %s for %s/%s", ErrPayload, plain, goos, goarch)
		}
		out = append(out, *found)
	}
	var workcore *planned
	for _, plain := range optionalPrograms() {
		if found := platformFile(m, plain, goos, goarch); found != nil {
			out = append(out, *found)
			if plain == "workcore" {
				workcore = found
			}
		}
	}
	guide, err := workcoreGuidePayload(m)
	if err != nil {
		return nil, err
	}
	if guide != nil {
		if workcore == nil {
			return nil, fmt.Errorf("%w: release includes WORKCORE.md without workcore for %s/%s", ErrPayload, goos, goarch)
		}
		out = append(out, *guide)
	}
	for _, name := range []string{"breans.sh", "shim.sh"} {
		var found *planned
		for _, f := range m.Files {
			if f.Name == name {
				found = &planned{name: f.Name, plain: name, sha: f.SHA256, size: f.Size}
				break
			}
		}
		if found == nil {
			return nil, fmt.Errorf("%w: the release has no %s", ErrPayload, name)
		}
		out = append(out, *found)
	}
	cli, err := cliPayload(m)
	if err != nil {
		return nil, err
	}
	if cli != nil {
		out = append(out, *cli)
	}
	tools, err := toolsPayload(m)
	if err != nil {
		return nil, err
	}
	if tools != nil {
		out = append(out, *tools)
	}
	return out, nil
}

// workcoreGuidePayload maps the optional, content-addressed guide to the plain name beside workcore. Historical releases
// have no guide and remain valid; a new release pairs the guide with the work core of this platform in plan.
func workcoreGuidePayload(m personalrelease.Manifest) (*planned, error) {
	const prefix = "workcore-guide-"
	var found *planned
	for _, f := range m.Files {
		if !strings.HasPrefix(f.Name, prefix) {
			continue
		}
		if !hashSuffix.MatchString(strings.TrimPrefix(f.Name, prefix)) || found != nil {
			return nil, fmt.Errorf("%w: malformed or ambiguous WORKCORE.md payload", ErrPayload)
		}
		found = &planned{name: f.Name, plain: "WORKCORE.md", sha: f.SHA256, size: f.Size}
	}
	return found, nil
}

// cliPayload maps the optional content-addressed CLI list to its installed name. Old releases need no list.
func cliPayload(m personalrelease.Manifest) (*planned, error) {
	var found *planned
	for _, f := range m.Files {
		if strings.HasPrefix(f.Name, "cli-") && hashSuffix.MatchString(strings.TrimPrefix(f.Name, "cli-")) {
			if found != nil || f.Size > MaxCLIManifestBytes {
				return nil, fmt.Errorf("%w: ambiguous or oversized CLI list", ErrPayload)
			}
			found = &planned{name: f.Name, plain: "cli.json", sha: f.SHA256, size: f.Size}
		}
	}
	return found, nil
}

// platformFile returns the first file of the manifest that is the program plain for goos/goarch under its hashed name, or
// nil when the release has none.
func platformFile(m personalrelease.Manifest, plain, goos, goarch string) *planned {
	base := plain
	if plain == SpeechProgram {
		base = "speech"
	}
	prefix := base + "-" + goos + "-" + goarch + "-"
	for _, f := range m.Files {
		if strings.HasPrefix(f.Name, prefix) && hashSuffix.MatchString(f.Name[len(prefix):]) {
			return &planned{name: f.Name, plain: plain, sha: f.SHA256, size: f.Size}
		}
	}
	return nil
}

// Stage downloads the payload of a verified release for this platform into <version>.partial, checks every file
// against the manifest, fsyncs, renames the directory to its final name and writes the complete marker last. The
// release.json and its signature are stored beside the payload, so a retry needs no new manifest. A candidate that
// is already complete is returned as it is, except that a planned file it lacks is added after the files it has are
// checked (completeMissing). Stage writes nothing outside versions/, and it refuses a symbolic link
// anywhere on the way to the version directory (ErrLink): nothing is removed or written through a link.
func Stage(ctx context.Context, l Layout, src Source, m personalrelease.Manifest, raw, sig []byte, hook Hook) (string, error) {
	return stageFor(ctx, l, src, m, raw, sig, hook, runtime.GOOS, runtime.GOARCH)
}

// stageFor is Stage for an explicit platform; tests use it to stage the platform they build.
func stageFor(ctx context.Context, l Layout, src Source, m personalrelease.Manifest, raw, sig []byte, hook Hook, goos, goarch string) (string, error) {
	final := l.Version(m.Release, m.Serial)
	if err := l.checkReal(final); err != nil {
		return "", err
	}
	if regularFile(filepath.Join(final, completeName)) {
		return final, completeMissing(ctx, l, src, m, raw, final, goos, goarch)
	}
	files, err := plan(m, goos, goarch)
	if err != nil {
		return "", err
	}
	// The directory holds no complete marker, so nothing can run it; a leftover from a crash is removed.
	if err := os.RemoveAll(final); err != nil {
		return "", fmt.Errorf("remove incomplete version: %w", err)
	}
	partial := final + ".partial"
	if err := l.checkReal(partial); err != nil {
		return "", err
	}
	if err := os.MkdirAll(partial, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", filepath.Base(partial), err)
	}
	// Checked again after the creation: a link that appeared between the check and the creation is refused too.
	if err := l.checkReal(partial); err != nil {
		return "", err
	}
	if err := writeFileAtomic(filepath.Join(partial, "release.json"), raw); err != nil {
		return "", err
	}
	if err := writeFileAtomic(filepath.Join(partial, "release.json.sig"), sig); err != nil {
		return "", err
	}
	for _, f := range files {
		if err := stageFile(ctx, src, partial, f); err != nil {
			return "", err
		}
		if err := call(hook, "stage.file"); err != nil {
			return "", err
		}
	}
	if err := syncDir(partial); err != nil {
		return "", err
	}
	if err := os.Rename(partial, final); err != nil {
		return "", fmt.Errorf("rename version: %w", err)
	}
	if err := syncDir(l.Versions()); err != nil {
		return "", err
	}
	if err := call(hook, "stage.renamed"); err != nil {
		return "", err
	}
	if err := writeFileAtomic(filepath.Join(final, completeName), []byte(versionName(m.Release, m.Serial)+"\n")); err != nil {
		return "", err
	}
	if err := call(hook, "stage.complete"); err != nil {
		return "", err
	}
	return final, nil
}

// completeMissing adds to a complete version directory the planned files that it lacks. Only the separately
// verified speech command may also be replaced atomically. An older program may have staged the release
// before it knew the work core (IMPL-067 B5c); the install command run again for the same release adds it. Each added
// file is checked against the manifest and placed by a rename, as in a new staging. Before anything is added, the files
// that are there are checked against the same manifest (checkInstalled: a regular file, not a link, of the size and
// digest of the release), and the stored release.json must be the verified one: a version that differs is ErrDamaged or
// ErrLink, nothing is added to it, and it is installed anew (README, «Local Work core»).
func completeMissing(ctx context.Context, l Layout, src Source, m personalrelease.Manifest, raw []byte, final, goos, goarch string) error {
	stored, err := readRegularCapped(filepath.Join(final, "release.json"), personalrelease.MaxManifestBytes)
	if err != nil || !bytes.Equal(stored, raw) {
		return fmt.Errorf("%w: the release stored in %s is not the verified one", ErrDamaged, filepath.Base(final))
	}
	files, err := plan(m, goos, goarch)
	if err != nil {
		return err
	}
	var missing []planned
	for _, f := range files {
		target := filepath.Join(final, f.plain)
		if _, err := os.Lstat(target); errors.Is(err, fs.ErrNotExist) {
			missing = append(missing, f)
			continue
		}
		if err := checkInstalled(l, target, f); err != nil {
			if f.plain != SpeechProgram || !repairableSpeech(target, err) {
				return err
			}
			missing = append(missing, f)
		}
	}
	for _, f := range missing {
		if err := l.checkReal(filepath.Join(final, f.plain)); err != nil {
			return err
		}
		if err := stageFile(ctx, src, final, f); err != nil {
			return err
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return syncDir(final)
}

// stageFile makes dir/<plain> hold the content that the manifest promises. A file that already matches is kept, so a
// retry downloads only what is missing or wrong. Any download or check failure is ErrPayload and leaves no file behind.
func stageFile(ctx context.Context, src Source, dir string, f planned) error {
	target := filepath.Join(dir, f.plain)
	if ok, err := fileMatches(target, f.size, f.sha); err == nil && ok {
		if f.plain != SpeechProgram {
			return nil
		}
		if info, err := os.Lstat(target); err == nil && info.Mode().Perm()&0o122 == 0o100 {
			return nil
		}
	}
	rc, err := src.Open(ctx, f.name)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return fmt.Errorf("%w: download %s: %w", ErrPayload, f.name, err)
	}
	defer func() { _ = rc.Close() }()
	// The bytes go to a new file with a random name (O_EXCL, O_NOFOLLOW), so no link under a guessed name can receive
	// them; the final rename replaces whatever sits at the target, a link included, without writing through it.
	mode := fs.FileMode(0o755)
	if f.plain == "WORKCORE.md" {
		mode = 0o644
	}
	out, err := createExclusive(dir, "."+f.plain+".part-", mode)
	if err != nil {
		return fmt.Errorf("create %s: %w", f.plain, err)
	}
	tmp := out.Name()
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(rc, f.size+1))
	syncErr := out.Sync()
	closeErr := out.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil || n != f.size || hex.EncodeToString(h.Sum(nil)) != f.sha {
		_ = os.Remove(tmp)
		return fmt.Errorf("%w: %s does not match the manifest", ErrPayload, f.name)
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("place %s: %w", f.plain, err)
	}
	return nil
}

// fileMatches reports whether path is a regular file with the given size and sha256 digest. A link at path is not
// followed: it does not match, and the staging replaces it. The open does not block, and the type and size are checked
// again on the opened descriptor, so a FIFO put in the place of the file after the Lstat does not match either.
func fileMatches(path string, size int64, sha string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return false, nil
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // a file of the version directory, named by the layout
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	if opened, err := f.Stat(); err != nil || !opened.Mode().IsRegular() || opened.Size() != size {
		return false, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, err
	}
	return hex.EncodeToString(h.Sum(nil)) == sha, nil
}
