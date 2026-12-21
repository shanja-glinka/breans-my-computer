package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/clock"
	"github.com/shanja-glinka/agent-threads/services/main/internal/app/hostworker"
	"github.com/shanja-glinka/agent-threads/services/main/internal/app/personalupdate"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/personalrelease"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/config"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// buildCLIMetadata recovers the signed CLI payload skipped by an updater that predates D-152.
// It grants no trust: the CLI installer compares these bytes with the running release's signed manifest.
//
//nolint:gochecknoglobals // set at link time by ops/personal/build.sh (-X main.buildCLIMetadata)
var buildCLIMetadata string

func embeddedCLIMetadata() []byte {
	raw, err := base64.StdEncoding.DecodeString(buildCLIMetadata)
	if err != nil {
		return nil
	}
	return raw
}

// newCLIInstaller is the installer of the checked CLI copies for every caller of the program: a package download that continues
// after a break with a Range request (D-172), from the archive mirror of the server that installed the computer first and the
// public registry after it (D-180). A nil client is the program's own transport; tests pass one that reaches local servers.
func newCLIInstaller(layout personalupdate.Layout, keys personalrelease.KeySet, client *http.Client) personalupdate.CLIInstaller {
	return personalupdate.CLIInstaller{
		Layout: layout, Builtin: keys, Download: registryDownload(client), DownloadFrom: registryDownloadFrom(client),
		MirrorFrom: mirrorDownloadFrom(client), EmbeddedMetadata: embeddedCLIMetadata(),
	}
}

// registryDownload is registryDownloadFrom for a caller that always takes the whole package.
func registryDownload(client *http.Client) personalupdate.CLIDownload {
	from := registryDownloadFrom(client)
	return func(ctx context.Context, raw string) (io.ReadCloser, error) {
		part, err := from(ctx, raw, 0)
		if err != nil {
			return nil, err
		}
		return part.Body, nil
	}
}

// registryDownloadFrom has no redirect escape hatch: every request is HTTPS to the exact public registry host.
// The server must answer within cliHeaderTimeout; the body has no fixed deadline besides the very large cliDownloadBudget, because
// a native package is ~160 MB and a slow link must be allowed to finish: the installer abandons a download that stops delivering
// bytes and continues it with a Range request on the next attempt. Body size and integrity remain the installer's responsibility.
func registryDownloadFrom(client *http.Client) personalupdate.CLIRangeDownload {
	return rangeDownloadFrom(client, personalupdate.RegistryURL, "npm registry")
}

// mirrorDownloadFrom is the transport of the archive mirror of the product server (D-180): the address must be
// <origin>/personal/cli/<128 hex digits>.tgz of a feed origin (https, or http on loopback), and, like the registry's, a redirect
// is never followed, so a mirror cannot send the program to another host. Nothing it sends is trusted: the installer checks the
// whole package against the signed SHA-512.
func mirrorDownloadFrom(client *http.Client) personalupdate.CLIRangeDownload {
	return rangeDownloadFrom(client, mirrorURL, "archive mirror")
}

// mirrorPath matches the path of an archive of the mirror: the SHA-512 of the package in hex.
var mirrorPath = regexp.MustCompile(`^/personal/cli/[0-9a-f]{128}\.tgz$`)

// mirrorURL admits only the address of an archive on a feed origin.
func mirrorURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !mirrorPath.MatchString(u.Path) {
		return errors.New("archive mirror: not an archive address")
	}
	if _, err := personalupdate.ParseOrigin(u.Scheme + "://" + u.Host); err != nil {
		return fmt.Errorf("archive mirror: %w", err)
	}
	return nil
}

// rangeDownloadFrom is the transport of registryDownloadFrom and mirrorDownloadFrom: validate admits the address, label names the
// source in errors.
func rangeDownloadFrom(client *http.Client, validate func(string) error, label string) personalupdate.CLIRangeDownload {
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone() //nolint:forcetypeassert // DefaultTransport is always *http.Transport
		transport.ResponseHeaderTimeout = cliHeaderTimeout
		client = &http.Client{Transport: transport}
	}
	c := *client
	c.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return errors.New(label + ": redirects are refused")
	}
	return func(ctx context.Context, raw string, offset int64) (personalupdate.CLIPart, error) {
		if err := validate(raw); err != nil {
			return personalupdate.CLIPart{}, err
		}
		ctx, cancel := context.WithTimeout(ctx, cliDownloadBudget)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, http.NoBody)
		if err != nil {
			cancel()
			return personalupdate.CLIPart{}, err
		}
		if offset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		}
		resp, err := c.Do(req)
		if err != nil {
			cancel()
			return personalupdate.CLIPart{}, err
		}
		switch {
		case resp.StatusCode == http.StatusOK:
			// Also the answer of a server that ignores Range: the whole package follows.
			return personalupdate.CLIPart{Body: cancelOnClose{ReadCloser: resp.Body, cancel: cancel, length: resp.ContentLength}, Total: resp.ContentLength}, nil
		case offset > 0 && resp.StatusCode == http.StatusPartialContent:
			first, last, total, ok := parseContentRangeSpan(resp.Header.Get("Content-Range"))
			// Both ends and the whole size must agree: a tail that stops short of the end, a size below the offset, or a length that
			// is not the span would be a different package, whatever its checksum says later (D-180).
			if !ok || first != offset || total <= offset || last != total-1 || (resp.ContentLength >= 0 && resp.ContentLength != last-first+1) {
				_ = resp.Body.Close()
				cancel()
				return personalupdate.CLIPart{}, fmt.Errorf("%s: unexpected Content-Range %q for offset %d", label, resp.Header.Get("Content-Range"), offset)
			}
			return personalupdate.CLIPart{Body: cancelOnClose{ReadCloser: resp.Body, cancel: cancel, length: resp.ContentLength}, Start: offset, Total: total}, nil
		case offset > 0 && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
			// The saved part is as long as the package or longer: nothing more to read; the installer's digest check decides.
			_ = resp.Body.Close()
			_, total, _ := parseContentRange(resp.Header.Get("Content-Range"))
			return personalupdate.CLIPart{Body: cancelOnClose{ReadCloser: http.NoBody, cancel: cancel, length: 0}, Start: offset, Total: total}, nil
		}
		_ = resp.Body.Close()
		cancel()
		return personalupdate.CLIPart{}, fmt.Errorf("%s: status %d", label, resp.StatusCode)
	}
}

// parseContentRangeSpan reads "bytes <first>-<last>/<total>" with every number known: the span of a partial answer.
func parseContentRangeSpan(v string) (first, last, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(v), "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	span, size, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, 0, false
	}
	from, to, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, 0, false
	}
	var err error
	if first, err = strconv.ParseInt(from, 10, 64); err != nil || first < 0 {
		return 0, 0, 0, false
	}
	if last, err = strconv.ParseInt(to, 10, 64); err != nil || last < first {
		return 0, 0, 0, false
	}
	if total, err = strconv.ParseInt(size, 10, 64); err != nil || total <= last {
		return 0, 0, 0, false
	}
	return first, last, total, true
}

// parseContentRange reads "bytes <first>-<last>/<total>" and "bytes */<total>"; first is -1 for the second form and total is 0
// when the server did not say it.
func parseContentRange(v string) (first, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(v), "bytes ")
	if !found {
		return 0, 0, false
	}
	span, size, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, false
	}
	if size != "*" {
		n, err := strconv.ParseInt(size, 10, 64)
		if err != nil || n < 0 {
			return 0, 0, false
		}
		total = n
	}
	if span == "*" {
		return -1, total, true
	}
	from, _, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, false
	}
	first, err := strconv.ParseInt(from, 10, 64)
	if err != nil || first < 0 {
		return 0, 0, false
	}
	return first, total, true
}

// cliHeaderTimeout bounds the wait for the registry's answer to a package request.
const cliHeaderTimeout = 30 * time.Second

// cliDownloadBudget is a sanity cap on one package request, body included, far above any real download: a slow link must not be
// cut by a fixed deadline (the installer's stall timeout ends a download that stops delivering).
const cliDownloadBudget = 6 * time.Hour

// cancelOnClose releases the download's context when its body is closed.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
	length int64
}

// ContentLength is the size the registry announced for the package, -1 when it did not; it feeds the install progress.
func (c cancelOnClose) ContentLength() int64 { return c.length }

// Close closes the body and releases the context.
func (c cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}

// cliCopyBook keeps the report of the personal program's CLI copies; the background installs change it while the program runs.
type cliCopyBook struct {
	mu     sync.Mutex
	copies []clisupport.CopyStatus
	own    func(executor string) string
}

// ownCLI, when set, tells the version of the owner's CLI that runs the turns of an executor in place of its own copy (D-181).
func (b *cliCopyBook) withOwnCLI(own func(executor string) string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.own = own
}

// set replaces the report of one executor, keeping the order of the others.
func (b *cliCopyBook) set(status clisupport.CopyStatus) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.copies {
		if b.copies[i].Executor == status.Executor {
			b.copies[i] = status
			return
		}
	}
	b.copies = append(b.copies, status)
}

// snapshot returns a copy of the report.
func (b *cliCopyBook) snapshot() []clisupport.CopyStatus {
	b.mu.Lock()
	out, own := slices.Clone(b.copies), b.own
	b.mu.Unlock()
	if own == nil {
		return out
	}
	for i, c := range out {
		// A copy still being installed says that the turns run on the owner's CLI meanwhile (D-181 item 4).
		if version := own(c.Executor); version != "" && !c.Managed {
			out[i].Reason = temporaryCLIText(version) + " " + c.Reason
		}
	}
	return out
}

// temporaryCLIText is what the report says while the owner's CLI of the given version runs the turns (D-181 item 4).
func temporaryCLIText(version string) string {
	return "Временно используется установленный на компьютере CLI версии " + version + ", своя копия ещё ставится."
}

// personalCLIs is the startup decision about the CLIs of the computer's provider set.
type personalCLIs struct {
	// Book is the report of the copies, kept up to date by the installs.
	Book *cliCopyBook
	// installed holds only copies verified by the signed release plan at startup.
	installed map[string]string
	// Installs are the copies not there yet; they run in the background once the program is registered.
	Installs []hostworker.CLIInstall
	// Fallbacks let the owner's CLI run the turns of an executor until its own copy is installed (D-181).
	Fallbacks *cliFallbacks
	// statuses are the report of each install by phase, by executor.
	statuses map[string]func(phase hostworker.InstallPhase) clisupport.CopyStatus
}

// Update moves the report of one copy to the phase of its install.
func (p personalCLIs) Update(executor string, phase hostworker.InstallPhase) {
	if status, ok := p.statuses[executor]; ok {
		p.Book.set(status(phase))
	}
}

// preparePersonalCLIs decides, for each provider of the set, which CLI the program runs, without downloading anything (D-173
// item 7). A checked copy that is installed is selected at once. One that is not is selected by the path it will have, and its
// install is returned as a job for the background: the program registers and stays on the line first, and the provider shows as
// being installed until the copy is there. Where the signed list cannot be read the program uses PATH, as before.
func preparePersonalCLIs(ctx context.Context, cfg *config.HostWorkerConfig, layout *personalupdate.Layout, version string, log *slog.Logger) personalCLIs {
	out := personalCLIs{Book: &cliCopyBook{}, installed: make(map[string]string), Fallbacks: newCLIFallbacks(), statuses: map[string]func(hostworker.InstallPhase) clisupport.CopyStatus{}}
	out.Book.withOwnCLI(out.Fallbacks.Using)
	if cfg.PersonalKeyRoot == "" || cfg.Fake {
		return out
	}
	keys, keyErr := builtinKeys()
	for _, executor := range cfg.PersonalExecutors() {
		if wire.APIExecutor(executor) {
			continue
		}
		// A personal profile wraps its login. Installing a managed binary in its
		// place would select a different sign-in. A missing profile stays unavailable.
		if executor == clisupport.Claude && clisupport.IsClaudeWorkExecutable(cfg.ClaudeBin) {
			out.Book.set(clisupport.CopyStatus{Executor: executor, Version: clisupport.Install(executor), Reason: "Выбран профиль claude-work."})
			continue
		}
		status := clisupport.CopyStatus{
			Executor: executor, Version: clisupport.Install(executor),
			Reason: "Нет проверенного каталога выпуска CLI. Используется PATH. Команда: " + personalupdate.CLIManualCommand(executor),
		}
		if layout == nil || keyErr != nil {
			out.Book.set(status)
			log.WarnContext(ctx, "personal CLI uses PATH", slog.String("executor", executor), slog.String("reason", status.Reason))
			continue
		}
		installer := newCLIInstaller(*layout, keys, nil)
		installer.Source = func(source string) {
			log.InfoContext(ctx, "CLI package source", slog.String("executor", executor), slog.String("source", source))
		}
		plan, err := installer.Plan(ctx, version, executor)
		if err != nil {
			status.Reason = personalupdate.CLIFailureReason(executor, err)
			out.Book.set(status)
			log.WarnContext(ctx, "personal CLI uses PATH", slog.String("executor", executor), slog.String("reason", status.Reason))
			continue
		}
		user := cfg.CodexBin
		if executor == clisupport.Claude {
			user = cfg.ClaudeBin
		}
		selectCLICopy(cfg, personalupdate.CLIResult{Path: plan.Bin, Status: clisupport.CopyStatus{Executor: executor, Managed: true}})
		if !plan.Installed {
			// Until the copy is there the CLI the owner installed runs the turns, when its version is supported (D-181).
			out.Fallbacks.arm(executor, user, plan.Bin)
		}
		if plan.Installed {
			out.installed[executor] = plan.Version
			out.Book.set(clisupport.CopyStatus{Executor: executor, Version: plan.Version, Managed: true})
			continue
		}
		manual := personalupdate.CLIManualCommand(executor)
		out.statuses[executor] = func(phase hostworker.InstallPhase) clisupport.CopyStatus {
			switch phase {
			case hostworker.InstallInstalled:
				return clisupport.CopyStatus{Executor: executor, Version: plan.Version, Managed: true}
			case hostworker.InstallFailedPhase:
				return clisupport.CopyStatus{Executor: executor, Version: clisupport.Install(executor), Reason: "Не удалось установить свою копию CLI; программа повторит позже. Вручную: " + manual}
			}
			return clisupport.CopyStatus{Executor: executor, Version: clisupport.Install(executor), Reason: "Своя копия CLI устанавливается в фоне."}
		}
		out.Book.set(out.statuses[executor](hostworker.InstallRunning))
		out.Installs = append(out.Installs, hostworker.CLIInstall{Executor: executor, Run: func(ctx context.Context, progress func(percent int)) error {
			inst := installer
			inst.Progress = func(done, total int64) {
				if total > 0 {
					progress(int(min(done*100/total, 99)))
				}
			}
			if err := inst.Install(ctx, version, executor); err != nil {
				// The program retries by itself and PATH is not used, so the text must not say it is.
				return cliInstallError{text: personalupdate.CLIRetryReason(executor, err), cause: personalupdate.CLIFailureCause(err)}
			}
			return nil
		}})
	}
	return out
}

// cliInstallError is the failure of a background install: the words for the log and the cause word the status of the computer says.
type cliInstallError struct {
	text, cause string
}

// Error implements error.
func (e cliInstallError) Error() string { return e.text }

// InstallCause is the word of the closed list (clisupport.Cause…) that tells why the install failed.
func (e cliInstallError) InstallCause() string { return e.cause }

// selectCLICopy updates all later consumers through cfg: adapters, login, probes and Work session launches.
// An install or verification failure leaves the original PATH name or HOST_*_BIN override exactly as configured.
func selectCLICopy(cfg *config.HostWorkerConfig, r personalupdate.CLIResult) {
	if r.Path == "" || !r.Status.Managed || cfg.PersonalKeyRoot == "" {
		return
	}
	switch r.Status.Executor {
	case clisupport.Claude:
		cfg.ClaudeBin = r.Path
	case clisupport.Codex:
		cfg.CodexBin = r.Path
	}
}

func programWithCLI(base func() *ports.ProgramStatus, copies []clisupport.CopyStatus) func() *ports.ProgramStatus {
	return programWithCopies(base, func() []clisupport.CopyStatus { return copies })
}

// programWithCopies adds the report of the CLI copies, read again at every status report, to the program's status.
func programWithCopies(base func() *ports.ProgramStatus, copies func() []clisupport.CopyStatus) func() *ports.ProgramStatus {
	since := clock.System{}.Now()
	return func() *ports.ProgramStatus {
		var p *ports.ProgramStatus
		if base != nil {
			p = base()
		}
		if p == nil {
			p = &ports.ProgramStatus{State: personalupdate.StateFailed, Reason: "origin", Since: since}
		}
		out := *p
		out.CLI = copies()
		return &out
	}
}
