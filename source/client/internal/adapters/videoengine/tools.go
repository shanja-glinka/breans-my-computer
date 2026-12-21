package videoengine

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// ErrNotInstalled reports that the toolset of this version is not (yet) on the computer.
var ErrNotInstalled = errors.New("videoengine: the video tools are not installed")

// ErrTampered reports that an installed program differs from its pin: it is never run.
var ErrTampered = errors.New("videoengine: an installed video tool differs from its pin")

// installedFile marks a complete toolset directory; it is written last, before the directory takes its final name.
const installedFile = "installed.json"

// maxTreeBytes bounds what one data tree of a voice may unpack to.
const maxTreeBytes = 64 << 20

// Target is the platform of this build in the form of [Targets].
func Target() string { return runtime.GOOS + "-" + runtime.GOARCH }

// ToolsRoot returns the directory the toolsets live in: <program home>/tools/video for the installed program (the home of
// «Мой компьютер», which no work folder may equal, contain or lie in), else ~/.breans/dev-tools/video for a development
// build (~/.breans is closed to work folders too); installed reports which. It is "" when neither is known.
func ToolsRoot(programHome, home string) (root string, installed bool) {
	if programHome != "" {
		return filepath.Join(programHome, "tools", "video"), true
	}
	if home == "" {
		return "", false
	}
	return filepath.Join(home, ".breans", "dev-tools", "video"), false
}

// Installing reports that an installation holds the lock of root now.
func Installing(root string) bool {
	f, err := os.OpenFile(filepath.Join(root, ".install.lock"), os.O_RDWR, 0) //nolint:gosec // root is the tools directory of the program
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.Is(err, syscall.EWOULDBLOCK)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

// Toolset is an installed set of the programs and voices of one version.
type Toolset struct {
	Dir    string
	Target string
}

// Path is the absolute path of a file of the toolset.
func (t Toolset) Path(rel string) string { return filepath.Join(t.Dir, filepath.FromSlash(rel)) }

// FFmpeg is the path of ffmpeg, checked against its pin.
func (t Toolset) FFmpeg() (string, error) { return t.checked("bin/ffmpeg") }

// FFprobe is the path of ffprobe, checked against its pin.
func (t Toolset) FFprobe() (string, error) { return t.checked("bin/ffprobe") }

// Speech is the path of the speech program, checked with its runtime library against their pins.
func (t Toolset) Speech() (string, error) {
	archives, _ := Pins(t.Target)
	for _, a := range archives {
		for _, m := range a.Members {
			if strings.HasPrefix(m.To, "lib/") {
				if _, err := t.checked(m.To); err != nil {
					return "", err
				}
			}
		}
	}
	return t.checked("bin/sherpa-onnx-offline-tts")
}

// checked hashes the installed file and compares it with its pin; a file that is a link, writable by others or different is
// never handed out.
func (t Toolset) checked(rel string) (string, error) {
	archives, _ := Pins(t.Target)
	for _, a := range archives {
		for _, m := range a.Members {
			if m.To != rel {
				continue
			}
			p := t.Path(rel)
			st, err := os.Lstat(p)
			if err != nil {
				return "", fmt.Errorf("%w: %s: %w", ErrNotInstalled, rel, err)
			}
			if !st.Mode().IsRegular() || st.Mode().Perm()&0o022 != 0 {
				return "", fmt.Errorf("%w: %s is not a regular file closed to others", ErrTampered, rel)
			}
			sum, err := fileSHA256(p)
			if err != nil {
				return "", err
			}
			if sum != m.SHA256 {
				return "", fmt.Errorf("%w: %s", ErrTampered, rel)
			}
			return p, nil
		}
	}
	return "", fmt.Errorf("videoengine: %s is not a pinned file of %s", rel, t.Target)
}

// Locate returns the installed toolset of [ToolsetVersion] under root, or [ErrNotInstalled].
func Locate(root string) (Toolset, error) {
	target := Target()
	if _, ok := Pins(target); !ok {
		return Toolset{}, fmt.Errorf("%w: no video tools for %s", ErrNotInstalled, target)
	}
	dir := filepath.Join(root, ToolsetVersion)
	if _, err := os.Stat(filepath.Join(dir, installedFile)); err != nil {
		return Toolset{}, fmt.Errorf("%w: %s", ErrNotInstalled, ToolsetVersion)
	}
	return Toolset{Dir: dir, Target: target}, nil
}

// Progress receives one line about the installation.
type Progress func(line string)

// allowedHosts are the only hosts a download or a redirect of the installation may reach, over HTTPS.
func allowedHosts() map[string]bool {
	return map[string]bool{
		"ffmpeg.martin-riedl.de":               true,
		"github.com":                           true,
		"objects.githubusercontent.com":        true,
		"release-assets.githubusercontent.com": true,
	}
}

func allowedURL(u *url.URL) error {
	if u.Scheme != "https" || !allowedHosts()[u.Hostname()] || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return fmt.Errorf("videoengine: download from %s is not allowed", u.Redacted())
	}
	return nil
}

// Client returns the HTTP client of the installation: redirects only to the allowed hosts, at most five.
func Client() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("videoengine: too many redirects")
			}
			return allowedURL(req.URL)
		},
	}
}

// Ensure installs the toolset of [ToolsetVersion] under root when it is missing: each archive is downloaded from its pinned
// place, refused unless its size and SHA-256 are the pinned ones, and only the pinned files are taken out of it, each checked
// again. The set is assembled in a private staging directory and takes its final name in one rename, so a command sees either
// the whole set or none. One installation runs at a time (a lock file beside the sets); a second caller waits for it. Older
// versions stay until the owner removes them.
func Ensure(ctx context.Context, root string, client *http.Client, progress Progress) (Toolset, error) {
	if t, err := Locate(root); err == nil {
		return t, nil
	}
	target := Target()
	archives, ok := Pins(target)
	if !ok {
		return Toolset{}, fmt.Errorf("%w: no video tools for %s", ErrNotInstalled, target)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return Toolset{}, err
	}
	unlock, err := lockDir(ctx, root)
	if err != nil {
		return Toolset{}, err
	}
	defer unlock()
	if t, err := Locate(root); err == nil {
		return t, nil
	}
	staging, err := os.MkdirTemp(root, ".staging-")
	if err != nil {
		return Toolset{}, err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	var total int64
	for _, a := range archives {
		total += a.Size
	}
	say(progress, "Видеоинструменты %s: скачиваю %d архивов, %.0f МБ", ToolsetVersion, len(archives), float64(total)/(1<<20))
	for i, a := range archives {
		say(progress, "[%d/%d] %s", i+1, len(archives), path.Base(a.URL))
		if err := installArchive(ctx, client, staging, a); err != nil {
			return Toolset{}, fmt.Errorf("%s: %w", path.Base(a.URL), err)
		}
	}
	mark, _ := json.Marshal(map[string]any{"version": ToolsetVersion, "target": target, "installed": time.Now().UTC().Format(time.RFC3339)})
	if err := os.WriteFile(filepath.Join(staging, installedFile), mark, 0o600); err != nil {
		return Toolset{}, err
	}
	final := filepath.Join(root, ToolsetVersion)
	if err := os.Rename(staging, final); err != nil {
		return Toolset{}, err
	}
	say(progress, "Видеоинструменты %s установлены", ToolsetVersion)
	return Toolset{Dir: final, Target: target}, nil
}

func say(p Progress, format string, args ...any) {
	if p != nil {
		p(fmt.Sprintf(format, args...))
	}
}

// lockDir takes the installation lock of root, waiting for another installation while ctx allows.
func lockDir(ctx context.Context, root string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(root, ".install.lock"), os.O_CREATE|os.O_RDWR, 0o600) //nolint:gosec // root is the tools directory of the program
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// installArchive downloads one pinned archive into a temporary file and takes its pinned files and trees into staging.
func installArchive(ctx context.Context, client *http.Client, staging string, a Archive) error {
	tmp, err := os.CreateTemp(staging, ".download-")
	if err != nil {
		return err
	}
	defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
	if err := download(ctx, client, a.Pin, tmp); err != nil {
		return err
	}
	switch a.Kind {
	case "zip":
		return extractZip(tmp, a, staging)
	case "tar.bz2":
		if _, err := tmp.Seek(0, io.SeekStart); err != nil {
			return err
		}
		return extractTar(bzip2.NewReader(tmp), a, staging)
	default:
		return fmt.Errorf("videoengine: archive kind %q", a.Kind)
	}
}

// download writes the body of the pinned URL into w and checks its size and digest.
func download(ctx context.Context, client *http.Client, pin Pin, w io.Writer) error {
	u, err := url.Parse(pin.URL)
	if err != nil {
		return err
	}
	if err := allowedURL(u); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pin.URL, http.NoBody)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("videoengine: download answered %s", resp.Status)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(resp.Body, pin.Size+1))
	if err != nil {
		return err
	}
	if n != pin.Size {
		return fmt.Errorf("videoengine: downloaded %d bytes, pinned %d", n, pin.Size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != pin.SHA256 {
		return fmt.Errorf("videoengine: SHA-256 %s, pinned %s", got, pin.SHA256)
	}
	return nil
}

func extractZip(f *os.File, a Archive, staging string) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	zr, err := zip.NewReader(f, st.Size())
	if err != nil {
		return err
	}
	found := map[string]bool{}
	for _, zf := range zr.File {
		for _, m := range a.Members {
			if zf.Name != m.From {
				continue
			}
			rc, err := zf.Open()
			if err != nil {
				return err
			}
			err = writeMember(rc, m, staging, int64(min(zf.UncompressedSize64, math.MaxInt64)))
			_ = rc.Close()
			if err != nil {
				return err
			}
			found[m.From] = true
		}
	}
	return allFound(a, found)
}

func extractTar(r io.Reader, a Archive, staging string) error {
	tr := tar.NewReader(r)
	found := map[string]bool{}
	treeBytes := map[string]int64{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := path.Clean(strings.TrimPrefix(hdr.Name, "./"))
		for _, m := range a.Members {
			if name == m.From && hdr.Typeflag == tar.TypeReg {
				if err := writeMember(tr, m, staging, hdr.Size); err != nil {
					return err
				}
				found[m.From] = true
			}
		}
		for _, t := range a.Trees {
			rel, ok := strings.CutPrefix(name, t.From+"/")
			if !ok || hdr.Typeflag != tar.TypeReg {
				continue
			}
			if !fs.ValidPath(rel) || strings.Contains(rel, "..") {
				return fmt.Errorf("videoengine: unsafe name %q in the archive", hdr.Name)
			}
			treeBytes[t.From] += hdr.Size
			if treeBytes[t.From] > maxTreeBytes {
				return fmt.Errorf("videoengine: %s unpacks to more than %d bytes", t.From, maxTreeBytes)
			}
			dst := filepath.Join(staging, filepath.FromSlash(t.To), filepath.FromSlash(rel))
			if err := writeFile(tr, dst, hdr.Size, 0o644); err != nil {
				return err
			}
			found[t.From] = true
		}
	}
	for _, t := range a.Trees {
		if !found[t.From] {
			return fmt.Errorf("videoengine: the archive has no %s", t.From)
		}
	}
	return allFound(a, found)
}

func allFound(a Archive, found map[string]bool) error {
	for _, m := range a.Members {
		if !found[m.From] {
			return fmt.Errorf("videoengine: the archive has no %s", m.From)
		}
	}
	return nil
}

// writeMember writes one pinned file and checks its digest.
func writeMember(r io.Reader, m Member, staging string, size int64) error {
	mode := os.FileMode(0o644)
	if m.Exec {
		mode = 0o755
	}
	dst := filepath.Join(staging, filepath.FromSlash(m.To))
	if err := writeFile(r, dst, size, mode); err != nil {
		return err
	}
	sum, err := fileSHA256(dst)
	if err != nil {
		return err
	}
	if sum != m.SHA256 {
		return fmt.Errorf("videoengine: %s has SHA-256 %s, pinned %s", m.From, sum, m.SHA256)
	}
	return nil
}

func writeFile(r io.Reader, dst string, size int64, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode) //nolint:gosec // dst is a checked member path inside the private staging directory
	if err != nil {
		return err
	}
	n, err := io.Copy(f, io.LimitReader(r, size+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if n != size {
		return fmt.Errorf("videoengine: %s: %d bytes, the archive said %d", filepath.Base(dst), n, size)
	}
	return os.Chmod(dst, mode)
}

func fileSHA256(p string) (string, error) {
	f, err := os.Open(p) //nolint:gosec // p is a file of the toolset or of the staging directory
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
