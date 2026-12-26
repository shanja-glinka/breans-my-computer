package projectkit

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/projectdeps"
)

// runRoot is where the folders of the runs lie: a short path, for the sockets in them.
const runRoot = "/private/tmp"

func fenceProgram() string { return "/usr/bin/sandbox-exec" }

// macSystem is what every program of macOS needs: its libraries, the services that name the person and the network, and the ones a
// headless Chromium makes for its own processes. com.apple.bsd.dirhelper stays closed: whoever asks it for the folder of temporary files gets
// the one of the person, which is not written here, in place of the TMPDIR of the run.
const macSystem = `(version 1)
(deny default)
(allow process-exec process-fork)
(allow signal process-info* (target same-sandbox))
(allow sysctl-read)
(allow ipc-posix-sem ipc-posix-shm*)
(allow pseudo-tty)
(allow mach-lookup
  (global-name "com.apple.system.opendirectoryd.libinfo") (global-name "com.apple.system.logger")
  (global-name "com.apple.SystemConfiguration.configd")
  (global-name-regex #"^org\.chromium\."))
(allow mach-register (global-name-regex #"^org\.chromium\."))
(allow file-read-metadata)
(allow file-read*
  (literal "/") (subpath "/usr") (subpath "/bin") (subpath "/sbin") (subpath "/System") (subpath "/Library/Developer")
  (subpath "/Library/Frameworks") (subpath "/Library/Java") (subpath "/opt/homebrew") (subpath "/private/etc")
  (subpath "/private/var/db/dyld") (subpath "/private/var/db/timezone") (literal "/private/var/select/sh")
  (literal "/private/var/db/xcode_select_link") (literal "/private/var/run/resolv.conf") (subpath "/dev"))
(deny file-read* (subpath "/opt/homebrew/var") (subpath "/usr/local/var"))
(deny file-clone (literal "/opt/homebrew") (literal "/usr/local") (literal "/usr"))
(allow file-write* file-ioctl (subpath "/dev"))
(allow network-bind network-inbound (local ip "*:*"))
`

// macProfile builds the profile. A path goes in as a parameter, never as text. The last rule that fits decides.
type macProfile struct {
	text   strings.Builder
	params []string
}

func (p *macProfile) rule(action, how string, paths ...string) {
	if len(paths) == 0 {
		return
	}
	p.text.WriteString("(" + action)
	for _, at := range paths {
		name := "P" + strconv.Itoa(len(p.params)/2)
		p.params = append(p.params, "-D", name+"="+at)
		p.text.WriteString(" (" + how + ` (param "` + name + `"))`)
	}
	p.text.WriteString(")\n")
}

func (k *Kit) wrap(f fence, c command) (command, cage, error) {
	p := &macProfile{}
	p.text.WriteString(macSystem)
	writes := []string{f.folder, filepath.Join(f.run, "home"), filepath.Join(f.run, "tmp")}
	if f.cache != "" {
		writes = append(writes, f.cache)
	}
	files, packages := settingsAbove(f.folder)
	p.rule("deny file-read* file-test-existence (with errno ENOENT)", "literal", files...)
	p.rule("deny file-read* file-test-existence (with errno ENOENT)", "subpath", packages...)
	// What is given is there, though it may lie over the copy: the settings of the registry in the home folder do.
	p.rule("allow file-read* file-test-existence", "subpath", append(f.reads, developerRoots()...)...)
	p.rule("allow file-read* file-test-existence", "literal", f.self)
	p.rule("allow file-read* file-write*", "subpath", writes...)
	p.rule("deny file-write*", "subpath", f.fixed...)
	p.rule("deny file-read* file-write* file-link", "subpath", f.hidden...)
	// A hidden file shows under a new name when a folder above it is renamed or cloned as a whole.
	above := foldersAbove(f.folder, f.hidden)
	p.rule("deny file-write-unlink file-clone", "literal", above...)
	p.rule("deny file-write-unlink", "literal", foldersAbove(f.folder, f.fixed)...)
	// The order of the network rules matters more than the manual says, so the probe (tryFence) tries every port. The outside is opened as
	// a whole: a rule for "*:*" wins over a later one for localhost. The sockets of files go before the addresses: the other way round
	// macOS 27.3 leaves some of the closed ports open. The addresses of the cards of this computer count as localhost.
	if f.certificates {
		// The daemon of the keychains also reads the certificates of a server for .NET. The keychains themselves are files, and stay closed.
		p.text.WriteString("(allow mach-lookup (global-name \"com.apple.SecurityServer\"))\n")
	}
	if f.out {
		p.text.WriteString(`(allow mach-lookup (global-name "com.apple.trustd.agent"))
(allow network-outbound)
(deny network-outbound (subpath "/"))
(allow network-outbound (literal "/private/var/run/mDNSResponder"))
`)
	}
	p.rule("allow network-bind network-inbound network-outbound", "subpath", writes...)
	if f.out {
		p.text.WriteString("(deny network-outbound (remote ip \"localhost:*\"))\n")
	} else {
		// The server of Next.js does not start without the watch over files. It tells the names of the files that change on the computer,
		// so only a command without the network outside has it.
		p.text.WriteString("(allow mach-lookup (global-name \"com.apple.FSEvents\"))\n")
		p.text.WriteString("(allow network-outbound (remote ip \"localhost:*\"))\n(deny network-outbound")
		for _, port := range closedPorts() {
			p.text.WriteString(` (remote ip "localhost:` + strconv.Itoa(port) + `")`)
		}
		p.text.WriteString(")\n")
	}
	out := cage{}
	if f.fonts {
		// Turbopack asks the system about the certificate of a server.
		p.text.WriteString("(allow mach-lookup (global-name \"com.apple.trustd.agent\"))\n")
		l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
		if err != nil {
			return command{}, cage{}, errors.New("нет свободного порта")
		}
		gate := k.openFonts(l)
		out.clean, out.closed = gate.close, gate.closed
		c.env = append(slices.Clone(c.env), fontsEnv(l.Addr().String())...)
	}
	if c.shown == "" {
		c.shown = printable(c.argv)
	}
	c.argv = slices.Concat([]string{k.fence, "-p", p.text.String()}, p.params, []string{f.self, "project", "inside", "--"}, c.argv)
	return c, out, nil
}

// settingsAbove lists the files that lie in the folders over the copy, and the folders of packages there. The tools of a project look for
// their settings upwards and stop when a file is there and is not given to them (yarn at the .npmrc of the home folder), so for the
// project these are missing and not forbidden.
func settingsAbove(folder string) (files, packages []string) {
	for at := filepath.Dir(folder); ; at = filepath.Dir(at) {
		entries, _ := os.ReadDir(at)
		for _, e := range entries {
			p := filepath.Join(at, e.Name())
			switch {
			case e.IsDir() && e.Name() == projectdeps.FolderName:
				packages = append(packages, p)
			case e.IsDir() || len(files) >= maxSettings:
			case e.Type().IsRegular():
				files = append(files, p)
			case e.Type()&os.ModeSymlink != 0:
				if target, err := filepath.EvalSymlinks(p); err == nil {
					if st, err := os.Stat(target); err == nil && st.Mode().IsRegular() {
						files = append(files, p, target)
					}
				}
			}
		}
		if at == filepath.Dir(at) {
			return files, packages
		}
	}
}

const maxSettings = 2000

// foldersAbove lists the folders over the paths, up to the copy itself.
func foldersAbove(folder string, paths []string) []string {
	var out []string
	for _, p := range paths {
		for at := filepath.Dir(p); within(folder, at) && !slices.Contains(out, at); at = filepath.Dir(at) {
			out = append(out, at)
		}
	}
	return out
}

func within(dir, p string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

const commandLineTools = "/Library/Developer/CommandLineTools"

// developer is the folder of the developer tools of Apple with its programs and its libraries; "" when there is none. The programs are
// called there and not in /usr/bin, whose ones write to a cache of the person and stop at an unread licence.
func developer() (dir, sdk string, bins []string) {
	if hasDeveloperGit(commandLineTools) {
		return commandLineTools, commandLineTools + "/SDKs/MacOSX.sdk", []string{commandLineTools + "/usr/bin"}
	}
	xcode, err := filepath.EvalSymlinks("/private/var/db/xcode_select_link")
	if err != nil {
		xcode = "/Applications/Xcode.app/Contents/Developer"
	}
	if !hasDeveloperGit(xcode) {
		return "", "", nil
	}
	return xcode, xcode + "/Platforms/MacOSX.platform/Developer/SDKs/MacOSX.sdk",
		[]string{xcode + "/usr/bin", xcode + "/Toolchains/XcodeDefault.xctoolchain/usr/bin"}
}

func hasDeveloperGit(dir string) bool {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	_, err = root.Stat("usr/bin/git")
	return err == nil
}

func developerRoots() []string {
	dir, _, _ := developer()
	if dir == "" || dir == commandLineTools {
		return nil // the profile reads /Library/Developer anyway
	}
	return []string{filepath.Dir(dir)}
}

func developerBins() []string {
	_, _, bins := developer()
	return bins
}

func developerEnv() []string {
	dir, sdk, _ := developer()
	if dir == "" {
		return nil
	}
	return []string{"DEVELOPER_DIR=" + dir, "SDKROOT=" + sdk}
}

// onlyOffers reports a program of /usr/bin that opens a window with an offer to install the developer tools, or the Java that is not
// there. The Ruby of the system counts as none too: it is of 2018 and takes the packages of no project of today.
func onlyOffers(p string) bool {
	switch p {
	case "/usr/bin/java":
		installed, _ := filepath.Glob("/Library/Java/JavaVirtualMachines/*")
		return len(installed) == 0
	case "/usr/bin/bundle":
		return true
	}
	return slices.Contains([]string{"/usr/bin/python3", "/usr/bin/make", "/usr/bin/git"}, p) && len(developerBins()) == 0
}
