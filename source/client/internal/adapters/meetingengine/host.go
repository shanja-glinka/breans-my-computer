package meetingengine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// HostError reports that this computer cannot run the meeting programs.
type HostError struct {
	// MissingLibraries are the shared libraries the system does not have (Linux).
	MissingLibraries []string
	// Sandbox reports that the system does not let the browser build its sandbox; the engine never runs it without one.
	Sandbox bool
	// Detail says what else is wrong and what the owner can do about it.
	Detail string

	install string
}

func (e *HostError) Error() string {
	var parts []string
	if len(e.MissingLibraries) > 0 {
		parts = append(parts, "missing libraries: "+strings.Join(e.MissingLibraries, ", "))
	}
	if e.Sandbox {
		parts = append(parts, "the browser sandbox does not work")
	}
	if e.Detail != "" {
		parts = append(parts, e.Detail)
	}
	return "meetingengine: this computer cannot run the meeting programs: " + strings.Join(parts, "; ")
}

// Install is the command that installs the missing libraries on Debian or Ubuntu; "" when there is nothing to install, the
// distribution is not known, or installing packages does not help.
func (e *HostError) Install() string { return e.install }

// checkTimeout bounds each program of a check.
const checkTimeout = 20 * time.Second

// Check starts the headless browser and the recognition program for a moment. A computer that cannot run them answers a
// *[HostError].
func (t Toolset) Check(ctx context.Context) error {
	browser, err := t.Browser()
	if err != nil {
		return err
	}
	recognizer, err := t.Recognizer()
	if err != nil {
		return err
	}
	if err := checkLibraries(ctx, currentHost(), append(libraries(browser), recognizer)); err != nil {
		return err
	}
	if err := checkBrowser(ctx, browser); err != nil {
		return err
	}
	return checkRecognizer(ctx, recognizer)
}

// Check starts the full browser without a window for a moment, as [Toolset.Check] does.
func (t SignInTools) Check(ctx context.Context) error {
	browser, err := t.Browser()
	if err != nil {
		return err
	}
	if err := checkLibraries(ctx, currentHost(), libraries(browser)); err != nil {
		return err
	}
	return checkBrowser(ctx, browser, "--headless=new")
}

// libraries are the browser and the libraries shipped beside it.
func libraries(browser string) []string {
	dir := browser[:strings.LastIndexByte(browser, '/')+1]
	out := []string{browser}
	for _, name := range []string{"libEGL.so", "libGLESv2.so", "libvk_swiftshader.so", "libvulkan.so.1"} {
		if _, err := os.Stat(dir + name); err == nil {
			out = append(out, dir+name)
		}
	}
	return out
}

// host is what a check needs to know about the computer.
type host struct {
	goos      string
	uid       int
	osRelease string
	// userns and apparmor are the two kernel switches that forbid the sandbox, as their files say.
	userns   string
	apparmor string
}

func currentHost() host {
	read := func(p string) string {
		b, err := os.ReadFile(p) //nolint:gosec // fixed files of the system
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	h := host{goos: runtime.GOOS, uid: os.Getuid()}
	if h.goos == "linux" {
		h.osRelease = read("/etc/os-release")
		h.userns = read("/proc/sys/kernel/unprivileged_userns_clone")
		h.apparmor = read("/proc/sys/kernel/apparmor_restrict_unprivileged_userns")
	}
	return h
}

// checkLibraries asks the loader of the system which libraries the programs lack: all of them at once, without installing
// or running anything of the programs themselves.
func checkLibraries(ctx context.Context, h host, programs []string) error {
	if h.goos != "linux" {
		return nil
	}
	var seen strings.Builder
	for _, p := range programs {
		ctx, done := context.WithTimeout(ctx, checkTimeout)
		cmd := groupCommand(ctx, "/usr/bin/ldd", []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}, p)
		out, _ := cmd.CombinedOutput() // a missing version makes ldd fail; its output says which
		done()
		seen.Write(out)
	}
	e := h.diagnose(seen.String())
	if e == nil {
		return nil
	}
	if len(e.MissingLibraries) > 0 {
		if why := h.sandboxForbidden(); why != "" {
			e.Sandbox = true
			e.Detail = strings.TrimPrefix(e.Detail+"; "+why, "; ")
		}
	}
	return e
}

var (
	notFound    = regexp.MustCompile(`(?m)^\s*(\S+) => not found`)
	loaderError = regexp.MustCompile(`error while loading shared libraries: ([^:\s]+): cannot open`)
	oldVersion  = regexp.MustCompile(`version \x60(GLIBC|GLIBCXX|CXXABI)_([0-9.]+)' not found`)
)

// sandboxSigns are what the browser says when it cannot build its sandbox.
var sandboxSigns = regexp.MustCompile(`No usable sandbox|Running as root without --no-sandbox|Failed to move to new namespace|` +
	`SUID sandbox helper binary was found, but is not configured`)

// diagnose reads what the loader or the browser printed; nil means it says nothing this package understands.
func (h host) diagnose(output string) *HostError {
	e := &HostError{}
	for _, re := range []*regexp.Regexp{notFound, loaderError} {
		for _, m := range re.FindAllStringSubmatch(output, -1) {
			if !slices.Contains(e.MissingLibraries, m[1]) {
				e.MissingLibraries = append(e.MissingLibraries, m[1])
			}
		}
	}
	slices.Sort(e.MissingLibraries)
	need := map[string]string{}
	for _, m := range oldVersion.FindAllStringSubmatch(output, -1) {
		if newerVersion(m[2], need[m[1]]) {
			need[m[1]] = m[2]
		}
	}
	var old []string
	for library, version := range need {
		old = append(old, library+" "+version)
	}
	slices.Sort(old)
	e.Sandbox = sandboxSigns.MatchString(output)
	switch {
	case len(old) > 0:
		// A newer C library does not come from a package: offering one would mislead.
		e.Detail = "the programs need a newer system than this one (" + strings.Join(old, ", ") + " or later); use a newer release of the distribution"
		return e
	case e.Sandbox:
		e.Detail = h.sandboxForbidden()
		if e.Detail == "" {
			e.Detail = "the system does not allow unprivileged user namespaces, which the sandbox of the browser needs"
		}
	}
	if len(e.MissingLibraries) == 0 && !e.Sandbox {
		return nil
	}
	e.install = installCommand(h.osRelease, e.MissingLibraries)
	return e
}

// sandboxForbidden names the switch of the system that forbids the sandbox, if one does.
func (h host) sandboxForbidden() string {
	switch {
	case h.uid == 0:
		return "the computer program runs as root, where the browser sandbox does not work: run it as a usual user"
	case h.userns == "0":
		return "the kernel forbids unprivileged user namespaces; allow them with: sudo sysctl -w kernel.unprivileged_userns_clone=1"
	case h.apparmor == "1":
		return "AppArmor restricts unprivileged user namespaces; allow them with: sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0"
	}
	return ""
}

func newerVersion(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(x), len(y)) {
		p, _ := strconv.Atoi(x[i])
		q, _ := strconv.Atoi(y[i])
		if p != q {
			return p > q
		}
	}
	return len(x) > len(y)
}

// debianPackage is the package of Debian that carries a library the programs load, or ""; t64 marks those renamed by the
// 64-bit time transition (Debian 13, Ubuntu 24.04).
func debianPackage(library string) (name string, t64 bool) {
	switch library {
	case "libglib-2.0.so.0", "libgobject-2.0.so.0", "libgio-2.0.so.0":
		return "libglib2.0-0", true
	case "libatk-1.0.so.0":
		return "libatk1.0-0", true
	case "libatk-bridge-2.0.so.0":
		return "libatk-bridge2.0-0", true
	case "libatspi.so.0":
		return "libatspi2.0-0", true
	case "libcups.so.2":
		return "libcups2", true
	case "libasound.so.2":
		return "libasound2", true
	case "libgtk-3.so.0":
		return "libgtk-3-0", true
	case "libnspr4.so":
		return "libnspr4", false
	case "libnss3.so", "libnssutil3.so", "libsmime3.so":
		return "libnss3", false
	case "libdbus-1.so.3":
		return "libdbus-1-3", false
	case "libX11.so.6":
		return "libx11-6", false
	case "libxcb.so.1":
		return "libxcb1", false
	case "libXcomposite.so.1":
		return "libxcomposite1", false
	case "libXdamage.so.1":
		return "libxdamage1", false
	case "libXext.so.6":
		return "libxext6", false
	case "libXfixes.so.3":
		return "libxfixes3", false
	case "libXrandr.so.2":
		return "libxrandr2", false
	case "libxkbcommon.so.0":
		return "libxkbcommon0", false
	case "libgbm.so.1":
		return "libgbm1", false
	case "libdrm.so.2":
		return "libdrm2", false
	case "libexpat.so.1":
		return "libexpat1", false
	case "libudev.so.1":
		return "libudev1", false
	case "libcairo.so.2":
		return "libcairo2", false
	case "libpango-1.0.so.0":
		return "libpango-1.0-0", false
	case "libstdc++.so.6":
		return "libstdc++6", false
	}
	return "", false
}

// installCommand is the apt command for the libraries, or "" when the distribution or none of the libraries is known.
func installCommand(osRelease string, libs []string) string {
	t64, ok := aptRelease(osRelease)
	if !ok {
		return ""
	}
	var packages []string
	for _, lib := range libs {
		name, renamed := debianPackage(lib)
		if name == "" {
			continue
		}
		if renamed && t64 {
			name += "t64"
		}
		if !slices.Contains(packages, name) {
			packages = append(packages, name)
		}
	}
	if len(packages) == 0 {
		return ""
	}
	// A server without a desktop has no fonts either, and the browser draws pages with them.
	packages = append(packages, "fonts-liberation")
	slices.Sort(packages)
	return "sudo apt-get update && sudo apt-get install -y " + strings.Join(packages, " ")
}

// aptRelease reads /etc/os-release: whether packages are installed with apt under Debian names, and whether those names
// carry t64.
func aptRelease(osRelease string) (t64, ok bool) {
	v := map[string]string{}
	for line := range strings.Lines(osRelease) {
		if name, value, found := strings.Cut(strings.TrimSpace(line), "="); found {
			v[name] = strings.Trim(value, `"'`)
		}
	}
	major, _ := strconv.Atoi(strings.Split(v["VERSION_ID"], ".")[0])
	switch v["ID"] {
	case "debian", "raspbian":
		// Testing and unstable carry no version number; both are past the transition.
		return major == 0 || major >= 13, true
	case "ubuntu":
		return major >= 24, major > 0
	}
	// A derivative of Ubuntu numbers its releases by itself and names the base by its code name.
	switch v["UBUNTU_CODENAME"] {
	case "bionic", "focal", "jammy":
		return false, true
	case "noble", "oracular", "plucky", "questing", "resolute":
		return true, true
	}
	return false, false
}

// hostFailure describes a program that did not start by what it printed.
func hostFailure(h host, program, output string, err error) error {
	if e := h.diagnose(output); e != nil {
		return e
	}
	last := ""
	for line := range strings.Lines(output) {
		if s := cleanText(line, 300); s != "" {
			last = s
		}
	}
	if last == "" && err != nil {
		last = err.Error()
	}
	return &HostError{Detail: program + " did not start: " + last}
}

// checkBrowser starts the browser with an empty page and asks it one thing.
func checkBrowser(ctx context.Context, program string, args ...string) error {
	said := &tail{max: 16 << 10}
	start, done := context.WithTimeout(ctx, checkTimeout)
	defer done()
	b, err := launchBrowser(start, browserOptions{Executable: program, Lang: "en-US", Script: pageScript("{}"), args: args, stderr: said})
	if err == nil {
		var two int
		if err = b.eval(start, b.pageSession(), "1+1", &two); err == nil && two != 2 {
			err = errors.New("meetingengine: the browser answers wrongly")
		}
		b.close()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return hostFailure(currentHost(), "the browser", said.String(), err)
	}
	return nil
}

// checkRecognizer runs the recognition program far enough to load its libraries: it prints its usage.
func checkRecognizer(ctx context.Context, program string) error {
	run, done := context.WithTimeout(ctx, checkTimeout)
	defer done()
	var out bytes.Buffer
	cmd := groupCommand(run, program, []string{"PATH=/usr/bin:/bin"}, "--help")
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if bytes.Contains(out.Bytes(), []byte("--silero-vad-model")) {
		return nil
	}
	return hostFailure(currentHost(), "the recognition program", out.String(), err)
}
