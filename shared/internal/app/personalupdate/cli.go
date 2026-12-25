package personalupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
)

// CLIDownload opens a validated registry URL. The transport must enforce HTTPS registry.npmjs.org on redirects too.
// The installer owns and closes the returned body; it applies byte limits independently of HTTP headers.
type CLIDownload func(context.Context, string) (io.ReadCloser, error)

// CLIPart is one opened registry response for the package. Its body continues the package at byte Start.
type CLIPart struct {
	// Body is the package bytes from Start on; the installer closes it.
	Body io.ReadCloser
	// Start is 0 when the whole package follows (also when the server ignored a Range request) and the requested offset
	// when the server answered with a verified partial response.
	Start int64
	// Total is the size of the whole package when the registry said it, otherwise 0 or less.
	Total int64
}

// CLIRangeDownload opens the package from byte offset on. Offset 0 is a plain request. For a positive offset the transport asks
// for that range and returns Start == offset only when the answer is a verified partial one (206 with a matching Content-Range);
// any other success is returned as the whole package with Start 0, so the installer starts over.
type CLIRangeDownload func(ctx context.Context, url string, offset int64) (CLIPart, error)

// DefaultCLIStallTimeout is how long a package download may receive no bytes at all before it is abandoned (the partial file is kept
// for the next attempt). The download has no fixed total deadline: a slow link that keeps delivering is allowed to finish.
const DefaultCLIStallTimeout = 60 * time.Second

// CLIInstaller installs one checked native CLI from the running release's verified metadata.
// Failures return no path; callers retain PATH. Old versions are retained, including those used by live sessions.
type CLIInstaller struct {
	// Layout locates the signed release and the private CLI directories.
	Layout Layout
	// Builtin contains the trusted release keys embedded by the build.
	Builtin personalrelease.KeySet
	// Download supplies a bounded-time registry transport chosen by the caller.
	Download CLIDownload
	// DownloadFrom, when set, is used instead of Download and lets an interrupted package download continue with a Range request:
	// the partial file stays between attempts. Without it every attempt starts over.
	DownloadFrom CLIRangeDownload
	// MirrorFrom, when set, opens the package at the mirror of the product server that installed this computer (D-180): the
	// address is the recorded origin plus /personal/cli/<SHA-512 of the package in hex>.tgz. The mirror is never trusted: the
	// package is accepted only by the SHA-512 of the signed list, and any failure to get a whole checked package from it
	// goes on to the registry, except an interrupted download that already received bytes, which the next attempt continues.
	// The transport must refuse redirects. A partial download of the mirror is kept apart from that of the registry.
	MirrorFrom CLIRangeDownload
	// Source, when set, is told which source a download attempt starts from: CLISourceMirror or CLISourceNPM.
	Source func(source string)
	// StallTimeout is the longest time without a received byte; zero means DefaultCLIStallTimeout.
	StallTimeout time.Duration
	// EmbeddedMetadata recovers the same signed payload when an older updater omitted the optional cli file.
	// It is never trusted on its own: Stage checks its size and SHA-256 against the verified release first.
	EmbeddedMetadata []byte
	// Progress, when set, is told how much of the package is downloaded: done bytes of total (0 when the registry did not say the
	// size). It is called from the download goroutine and must not block.
	Progress func(done, total int64)
}

// The sources a package download may start from, as told to CLIInstaller.Source.
const (
	// CLISourceMirror is the archive mirror of the product server (D-180).
	CLISourceMirror = "mirror"
	// CLISourceNPM is the public npm registry.
	CLISourceNPM = "npm"
)

// CLIPlan says where the checked copy of one CLI lives and whether it is installed, without downloading anything.
type CLIPlan struct {
	// Executor names the provider CLI.
	Executor string
	// Version is the exact version of the signed list.
	Version string
	// Bin is the executable of the checked copy; it exists only when Installed.
	Bin string
	// Installed reports a retained copy that passed verification.
	Installed bool
}

// Plan reads the signed list and names the checked copy of the executor: its path, which is the same before and after the
// install, and whether it is already installed and verified. Nothing is downloaded. A retained copy that fails verification is
// an error, as for Execute.
func (i CLIInstaller) Plan(ctx context.Context, version, executor string) (CLIPlan, error) {
	spec, target, final, err := i.resolve(ctx, version, executor)
	if err != nil {
		return CLIPlan{}, err
	}
	plan := CLIPlan{Executor: executor, Version: spec.Version, Bin: filepath.Join(final, executor)}
	if executor == clisupport.Codex {
		plan.Bin = filepath.Join(final, "bin", "codex")
	}
	if err := checkCLIDirs(i.Layout, final); err != nil {
		return CLIPlan{}, err
	}
	if _, err := os.Lstat(final); errors.Is(err, os.ErrNotExist) {
		return plan, nil
	} else if err != nil {
		return CLIPlan{}, err
	}
	if _, err := verifyCLICopy(i.Layout, final, executor, target); err != nil {
		return CLIPlan{}, err
	}
	plan.Installed = true
	return plan, nil
}

// CLIResult reports a verified executable or the reason and manual recovery command for falling back to PATH.
type CLIResult struct {
	// Path is nonempty only for a verified managed executable.
	Path string
	// Status describes selection or the reason for keeping PATH.
	Status clisupport.CopyStatus
}

// Execute verifies release metadata, serializes CLI installation and verifies a retained copy before returning it.
// Nothing is extracted until the downloaded tarball's SHA-512 matches the signed metadata.
func (i CLIInstaller) Execute(ctx context.Context, version, executor string) CLIResult {
	r := CLIResult{Status: clisupport.CopyStatus{Executor: executor, Version: clisupport.Install(executor)}}
	bin, installed, err := i.ensure(ctx, version, executor)
	if err != nil {
		r.Status.Reason = CLIFailureReason(executor, err)
		return r
	}
	r.Path, r.Status.Managed, r.Status.Version = bin, true, installed
	return r
}

// Install is Execute for a caller that retries by itself: it installs the checked copy and returns the failure instead of a
// PATH fallback. A failed download leaves its partial file for the next attempt.
func (i CLIInstaller) Install(ctx context.Context, version, executor string) error {
	_, _, err := i.ensure(ctx, version, executor)
	return err
}

// CLIFailureReason explains in Russian why the checked copy of the CLI could not be prepared, that PATH is used instead, and what
// the owner can do by hand. It is for callers that really fall back to PATH.
func CLIFailureReason(executor string, err error) string {
	return cliFailureWhy(err) + ". Используется PATH. Команда: " + CLIManualCommand(executor)
}

// CLIRetryReason explains in Russian why the install of the checked copy failed for a caller that tries again by itself: the
// cause, that the program will retry (a download continues from the saved part), and the manual command. It never mentions PATH.
func CLIRetryReason(executor string, err error) string {
	retry := ". Программа повторит попытку сама."
	if errors.Is(err, errCLIDownload) {
		retry = ". Программа повторит попытку сама, скачанная часть сохранена и будет докачана."
	}
	return cliFailureWhy(err) + retry + " Вручную: " + CLIManualCommand(executor)
}

// CLIFailureCause is the word of the closed list (clisupport.Cause…) that tells why the install of the checked copy failed: what the
// status of the computer says to the owner next to the manual command, in place of an error text.
func CLIFailureCause(err error) string {
	switch {
	case errors.Is(err, errCLIStall):
		return clisupport.CauseStall
	case errors.Is(err, errCLIIntegrity):
		return clisupport.CauseIntegrity
	case errors.Is(err, ErrDamaged), errors.Is(err, ErrLink):
		return clisupport.CauseDamaged
	case errors.Is(err, ErrTrust), errors.Is(err, ErrNotComplete), errors.Is(err, ErrPayload):
		return clisupport.CauseTrust
	case errors.Is(err, errCLIArchive):
		return clisupport.CauseArchive
	case errors.Is(err, errCLIDownload):
		return clisupport.CauseDownload
	case errors.Is(err, ErrBusy):
		return clisupport.CauseBusy
	}
	return clisupport.CauseOther
}

// cliFailureWhy is the cause of a failed install: no stall, network, integrity and archive failure is named by another text.
func cliFailureWhy(err error) string {
	why := "Не удалось подготовить свою копию CLI"
	switch {
	case errors.Is(err, errCLIStall):
		why = "Скачивание пакета CLI из npm остановилось: данные не приходили слишком долго"
	case errors.Is(err, errCLIIntegrity):
		why = "Контрольная сумма пакета CLI не совпала"
	case errors.Is(err, ErrDamaged), errors.Is(err, ErrLink):
		why = "Своя копия CLI повреждена или содержит ссылку"
	case errors.Is(err, ErrTrust), errors.Is(err, ErrNotComplete), errors.Is(err, ErrPayload):
		why = "Не удалось проверить список CLI в подписанном выпуске"
	case errors.Is(err, errCLIArchive):
		why = "Небезопасный или повреждённый архив CLI"
	case errors.Is(err, errCLIDownload):
		why = "Не удалось скачать пакет CLI из npm"
	case errors.Is(err, ErrBusy):
		why = "Установку CLI уже выполняет другой процесс"
	}
	return why
}

var (
	errCLIIntegrity = errors.New("CLI package integrity mismatch")
	errCLIArchive   = errors.New("unsafe CLI archive")
	errCLIDownload  = errors.New("CLI package download failed")
	errCLIStall     = errors.New("CLI package download stalled")
)

// cliReceipt binds the retained executable's digest to the signed package identity.
type cliReceipt struct {
	Target CLITarget          `json:"target"`
	SHA256 string             `json:"sha256,omitempty"`
	Size   int64              `json:"size,omitempty"`
	Files  map[string]cliFile `json:"files,omitempty"`
}

// ensure returns the verified executable and the exact version of the signed list it was installed from.
func (i CLIInstaller) ensure(ctx context.Context, version, executor string) (path, installed string, err error) {
	spec, target, final, err := i.resolve(ctx, version, executor)
	if err != nil {
		return "", "", err
	}
	lock, free, err := i.Layout.State().TryLock("cli.lock")
	if err != nil {
		return "", "", err
	}
	if !free {
		return "", "", ErrBusy
	}
	defer func() { _ = lock.Release() }()
	if err := checkCLIDirs(i.Layout, final); err != nil {
		return "", "", err
	}
	if _, err := os.Lstat(final); err == nil {
		bin, err := verifyCLICopy(i.Layout, final, executor, target)
		return bin, spec.Version, err
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return "", "", err
	}
	if err := checkCLIDirs(i.Layout, final); err != nil {
		return "", "", err
	}
	// The lock serializes every install of this machine, so a hidden directory left here is the partial download of a
	// process that was killed; it is dropped so a stale one never piles up or stands in the way of the next start.
	partName := partialTarballName(spec.Version, target)
	sweepPartialCopies(filepath.Dir(final), partName, mirrorPartName(partName))
	// The package is downloaded and verified before anything is staged. A failed or interrupted download keeps its partial file
	// (same version and package only) so the next attempt continues it; a finished one is gone once it is installed or refused.
	tarball, err := i.fetchPackage(ctx, filepath.Dir(final), partName, target)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = tarball.Close() }()
	defer func() {
		_ = os.Remove(filepath.Join(filepath.Dir(final), partName))
		_ = os.Remove(filepath.Join(filepath.Dir(final), mirrorPartName(partName)))
	}()
	partial, err := os.MkdirTemp(filepath.Dir(final), "."+spec.Version+"-")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = os.RemoveAll(partial) }()
	if err := i.install(ctx, partial, executor, target, tarball); err != nil {
		return "", "", err
	}
	if err := checkCLIDirs(i.Layout, final); err != nil {
		return "", "", err
	}
	if err := os.Rename(partial, final); err != nil {
		return "", "", err
	}
	if err := syncDir(filepath.Dir(final)); err != nil {
		return "", "", err
	}
	bin, err := verifyCLICopy(i.Layout, final, executor, target)
	return bin, spec.Version, err
}

// resolve verifies the running release and reads the signed CLI list: the pinned spec and target of the executor for this
// platform, and the directory its checked copy lives in.
func (i CLIInstaller) resolve(ctx context.Context, version, executor string) (spec CLISpec, target CLITarget, final string, err error) {
	if clisupport.Install(executor) == "" {
		return spec, target, "", ErrPayload
	}
	m, dir, err := verifiedRelease(i.Layout, i.Builtin, version)
	if err != nil {
		return spec, target, "", err
	}
	f, err := cliPayload(m)
	if err != nil {
		return spec, target, "", err
	}
	if f == nil {
		return spec, target, "", fmt.Errorf("%w: release has no CLI list", ErrPayload)
	}
	metadata := filepath.Join(dir, f.plain)
	if _, statErr := os.Lstat(metadata); errors.Is(statErr, os.ErrNotExist) && len(i.EmbeddedMetadata) != 0 {
		if err := i.Layout.checkReal(metadata); err != nil {
			return spec, target, "", err
		}
		if err := stageFile(ctx, embeddedCLISource(i.EmbeddedMetadata), dir, *f); err != nil {
			return spec, target, "", err
		}
	}
	if err := checkInstalled(i.Layout, metadata, *f); err != nil {
		return spec, target, "", err
	}
	raw, err := readRegularCapped(metadata, MaxCLIManifestBytes)
	if err != nil {
		return spec, target, "", err
	}
	list, err := ParseCLIManifest(raw)
	if err != nil {
		return spec, target, "", fmt.Errorf("%w: %w", ErrPayload, err)
	}
	spec = list.CLI[executor]
	target, ok := spec.Targets[runtime.GOOS+"-"+runtime.GOARCH]
	if !ok {
		return spec, target, "", ErrPayload
	}
	if err := i.Layout.checkReal(i.Layout.State().Dir); err != nil {
		return spec, target, "", err
	}
	return spec, target, filepath.Join(i.Layout.Home, "cli", executor, spec.Version), nil
}

// partialTarballSuffix ends the name of a package download that is kept between attempts.
const partialTarballSuffix = ".part"

// partialTarballName is the hidden file a package download is kept in: bound to the version and to the exact package URL and
// signed integrity, so a download of another version or package is never continued.
func partialTarballName(version string, target CLITarget) string {
	sum := sha256.Sum256([]byte(target.Tarball + "\n" + target.Integrity))
	return "." + version + "-" + hex.EncodeToString(sum[:6]) + partialTarballSuffix
}

// mirrorPartName is the partial download of the mirror, kept apart from the registry's: a download is never continued from
// another source, because two sources cannot prove they served the same bytes before the whole file is checked.
func mirrorPartName(partName string) string {
	return strings.TrimSuffix(partName, partialTarballSuffix) + "-mirror" + partialTarballSuffix
}

// sweepPartialCopies removes the hidden staging directories (".<version>-<random>") of installs that did not finish and the
// partial package downloads of other versions; the downloads named keep are the resumable ones of this install and stay. The caller
// holds the CLI lock, so none of them is in use; any other entry is left alone.
func sweepPartialCopies(parent string, keep ...string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, ".") {
			continue
		}
		switch {
		case e.IsDir():
			_ = os.RemoveAll(filepath.Join(parent, name))
		case strings.HasSuffix(name, partialTarballSuffix) && !slices.Contains(keep, name) && e.Type().IsRegular():
			_ = os.Remove(filepath.Join(parent, name))
		}
	}
}

// sizedBody is a download body that knows its length.
type sizedBody interface{ ContentLength() int64 }

// progressWriter tells how much has been written; the report is cut to about one in a hundredth of the total, or to one per
// 1 MiB when the total is unknown, so a fast download does not call it for every chunk.
type progressWriter struct {
	report      func(done, total int64)
	total, done int64
	next        int64
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if p.report != nil && p.done >= p.next {
		step := int64(1 << 20)
		if p.total > 0 {
			step = max(p.total/100, 1)
		}
		p.next = p.done + step
		p.report(p.done, p.total)
	}
	return len(b), nil
}

// embeddedCLISource supplies only bytes already linked into this worker; the staging path checks them against the release.
type embeddedCLISource []byte

func (s embeddedCLISource) Open(_ context.Context, _ string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(s)), nil
}

// checkCLIDirs refuses links and directories another user could rewrite between verification and execution.
func checkCLIDirs(l Layout, final string) error {
	if err := l.checkReal(final); err != nil {
		return err
	}
	for _, dir := range []string{filepath.Join(l.Home, "cli"), filepath.Dir(final), final} {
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

// open starts the package response at offset: through DownloadFrom when set, otherwise as a whole package with Download.
func (i CLIInstaller) open(ctx context.Context, url string, offset int64) (CLIPart, error) {
	if i.DownloadFrom != nil {
		return i.DownloadFrom(ctx, url, offset)
	}
	if i.Download == nil {
		return CLIPart{}, errors.New("no registry transport")
	}
	body, err := i.Download(ctx, url)
	if err != nil {
		return CLIPart{}, err
	}
	part := CLIPart{Body: body, Total: -1}
	if sized, ok := body.(sizedBody); ok {
		part.Total = sized.ContentLength()
	}
	return part, nil
}

// openPartial opens (creating it when missing) the private partial download and returns it with the bytes it already holds. A
// file that is not a plain private regular file is replaced; one longer than any package is cut to nothing.
func openPartial(path string) (*os.File, int64, error) {
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		if err := os.Remove(path); err != nil {
			return nil, 0, err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600) //nolint:gosec // a file of the private CLI directory checked by checkCLIDirs; links are refused
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, 0, ErrDamaged
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	size := info.Size()
	if size > MaxCLITarballBytes {
		size = 0
		if err := f.Truncate(0); err != nil {
			_ = f.Close()
			return nil, 0, err
		}
	}
	return f, size, nil
}

// stallReader restarts the stall timer on every received byte.
type stallReader struct {
	r     io.Reader
	timer *time.Timer
	every time.Duration
}

func (s *stallReader) Read(b []byte) (int, error) {
	n, err := s.r.Read(b)
	if n > 0 {
		s.timer.Reset(s.every)
	}
	return n, err
}

// mirrorURL is the address of the package at the mirror of the server this computer was installed from, or false when there is
// no mirror transport, no recorded origin or the signed integrity is not a SHA-512 (D-180).
func (i CLIInstaller) mirrorURL(target CLITarget) (string, bool) {
	if i.MirrorFrom == nil {
		return "", false
	}
	file, err := CLIMirrorFile(target.Integrity)
	if err != nil {
		return "", false
	}
	text, err := i.Layout.State().Origin()
	if err != nil {
		return "", false
	}
	origin, err := ParseOrigin(text)
	if err != nil {
		return "", false
	}
	return origin.String() + "/personal/cli/" + file, true
}

// fetchPackage returns the open, checked package: first from the mirror of the product server, when there is one, then from the
// registry. A mirror that has no file, answers otherwise than 200 or 206, delivers nothing, or delivers bytes that do not match the
// signed SHA-512 is left for the registry; a mirror download that was cut after it received bytes is not: its part stays and the
// next attempt continues it (D-180). A cancelled context ends the install without trying the registry.
func (i CLIInstaller) fetchPackage(ctx context.Context, dir, partName string, target CLITarget) (*os.File, error) {
	if mirror, ok := i.mirrorURL(target); ok {
		i.told(CLISourceMirror)
		var grew bool
		f, err := i.fetch(ctx, filepath.Join(dir, mirrorPartName(partName)), target, func(c context.Context, offset int64) (CLIPart, error) {
			return i.MirrorFrom(c, mirror, offset)
		}, &grew)
		if err == nil {
			return f, nil
		}
		if ctx.Err() != nil || (grew && errors.Is(err, errCLIDownload)) {
			return nil, err
		}
	}
	i.told(CLISourceNPM)
	return i.fetch(ctx, filepath.Join(dir, partName), target, func(c context.Context, offset int64) (CLIPart, error) {
		return i.open(c, target.Tarball, offset)
	}, nil)
}

// told reports the source a download starts from.
func (i CLIInstaller) told(source string) {
	if i.Source != nil {
		i.Source(source)
	}
}

// fetch downloads the package into the partial file at path, continuing what an earlier attempt kept, and returns the open file
// once its SHA-512 over the whole file matches the signed integrity. There is no total deadline: the download is abandoned only when
// no byte arrives for the stall timeout. An interrupted or stalled download keeps its bytes for the next attempt; a file whose
// digest does not match, or which is too long, is discarded.
// open starts the response at an offset; grew, when set, tells whether this attempt added bytes to the partial file.
func (i CLIInstaller) fetch(ctx context.Context, path string, target CLITarget, open func(ctx context.Context, offset int64) (CLIPart, error), grew *bool) (*os.File, error) {
	want, err := cliIntegrity(target.Integrity)
	if err != nil {
		return nil, errCLIIntegrity
	}
	f, offset, err := openPartial(path)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if !keep {
			_ = f.Close()
		}
	}()
	discard := func() error {
		_ = os.Remove(path)
		return errCLIIntegrity
	}

	every := i.StallTimeout
	if every <= 0 {
		every = DefaultCLIStallTimeout
	}
	dlCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var stalled atomic.Bool
	timer := time.AfterFunc(every, func() { stalled.Store(true); cancel() })
	defer timer.Stop()
	failed := func(err error) error {
		if stalled.Load() {
			return fmt.Errorf("%w: %w", errCLIDownload, errCLIStall)
		}
		return fmt.Errorf("%w: %w", errCLIDownload, err)
	}

	part, err := open(dlCtx, offset)
	if err != nil {
		return nil, failed(err)
	}
	defer func() { _ = part.Body.Close() }()
	switch {
	case part.Start == offset && offset > 0:
		if part.Total > 0 && part.Total < offset {
			// The package is shorter than what was saved of it: the saved part is not a part of this package.
			return nil, discard()
		}
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, err
		}
	case part.Start == 0:
		// A first attempt, or a server that ignored the range: the package starts over.
		offset = 0
		if err := f.Truncate(0); err != nil {
			return nil, err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
	default:
		return nil, failed(fmt.Errorf("the registry answered from byte %d, asked for %d", part.Start, offset))
	}
	writers := []io.Writer{f}
	if i.Progress != nil {
		progress := &progressWriter{report: i.Progress, total: part.Total, done: offset}
		if offset > 0 {
			i.Progress(offset, part.Total)
		}
		writers = append(writers, progress)
	}
	n, err := io.Copy(io.MultiWriter(writers...), io.LimitReader(&stallReader{r: part.Body, timer: timer, every: every}, MaxCLITarballBytes+1-offset))
	if grew != nil {
		*grew = n > 0
	}
	if err != nil {
		return nil, failed(err)
	}
	if offset+n > MaxCLITarballBytes {
		return nil, discard()
	}
	if part.Total > 0 && offset+n < part.Total {
		// The connection ended early without an error: the saved part is good, only incomplete.
		return nil, failed(io.ErrUnexpectedEOF)
	}
	if part.Total > 0 && offset+n > part.Total {
		// More bytes than the size the server announced for the whole package: the size and the content disagree.
		return nil, discard()
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare(h.Sum(nil), want) != 1 {
		return nil, discard()
	}
	keep = true
	return f, nil
}

// install extracts the verified package held by tmp into the staging directory dir and writes its receipt.
func (i CLIInstaller) install(ctx context.Context, dir, executor string, target CLITarget, tmp *os.File) error {
	var err error
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	record := cliReceipt{Target: target}
	if executor == clisupport.Codex {
		record.Files, err = extractCLITree(ctx, tmp, dir, target.Bin)
		if err != nil {
			return err
		}
	} else {
		bin := filepath.Join(dir, executor)
		if err := extractCLI(ctx, tmp, bin, target.Bin); err != nil {
			return err
		}
		info, err := os.Stat(bin)
		if err != nil {
			return err
		}
		digest, err := cliSHA256(bin)
		if err != nil {
			return err
		}
		record.SHA256, record.Size = digest, info.Size()
	}
	receipt, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if len(receipt) > maxCLIReceiptBytes {
		return errCLIArchive
	}
	if err := writeFileAtomic(filepath.Join(dir, "receipt.json"), receipt); err != nil {
		return err
	}
	return syncDir(dir)
}

// maxCLIReceiptBytes covers a bounded native tree's file hashes and relative paths.
const maxCLIReceiptBytes = 2 << 20

func verifyCLICopy(l Layout, dir, executor string, target CLITarget) (string, error) {
	if err := l.checkReal(filepath.Join(dir, "receipt.json")); err != nil {
		return "", err
	}
	raw, err := readRegularCapped(filepath.Join(dir, "receipt.json"), maxCLIReceiptBytes)
	if err != nil {
		return "", fmt.Errorf("%w: receipt: %w", ErrDamaged, err)
	}
	var r cliReceipt
	if err := json.Unmarshal(raw, &r); err != nil || r.Target != target {
		return "", ErrDamaged
	}
	if executor == clisupport.Codex {
		if r.SHA256 != "" || r.Size != 0 {
			return "", ErrDamaged
		}
		return verifyCLITree(l, dir, r.Files)
	}
	if len(r.Files) != 0 || r.Size <= 0 || r.Size > maxCLIBinary || len(r.SHA256) != sha256.Size*2 {
		return "", ErrDamaged
	}
	bin := filepath.Join(dir, executor)
	if err := checkInstalled(l, bin, planned{name: executor, sha: r.SHA256, size: r.Size}); err != nil {
		return "", err
	}
	return bin, nil
}

func cliSHA256(bin string) (string, error) {
	f, err := os.OpenFile(bin, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) //nolint:gosec // exclusively created inside the private staging directory
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxCLIBinary {
		return "", ErrDamaged
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
