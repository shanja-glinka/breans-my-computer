package webpage

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// The lines of ldd on a server without a desktop.
const lddServer = `	linux-vdso.so.1 (0x00007ffd)
	libdl.so.2 => /lib/x86_64-linux-gnu/libdl.so.2 (0x00007f00)
	libatk-1.0.so.0 => not found
	libatk-bridge-2.0.so.0 => not found
	libcups.so.2 => not found
	libxkbcommon.so.0 => not found
	libXcomposite.so.1 => not found
	libXdamage.so.1 => not found
	libXfixes.so.3 => not found
	libXrandr.so.2 => not found
	libgbm.so.1 => not found
	libasound.so.2 => not found
	libasound.so.2 => not found
`

func TestHostNamesWhatItLacks(t *testing.T) {
	const (
		buster  = "ID=debian\nVERSION_ID=\"10\"\n"
		trixie  = "ID=debian\nVERSION_ID=\"13\"\n"
		noble   = "ID=ubuntu\nID_LIKE=debian\nVERSION_ID=\"24.04\"\n"
		mint    = "ID=linuxmint\nID_LIKE=\"ubuntu debian\"\nVERSION_ID=\"21\"\nUBUNTU_CODENAME=jammy\n"
		fedora  = "ID=fedora\nVERSION_ID=43\n"
		command = "sudo apt-get update && sudo apt-get install -y fonts-liberation "
	)
	for release, want := range map[string]string{
		buster: command + "libasound2 libatk-bridge2.0-0 libatk1.0-0 libcups2 libgbm1 libxcomposite1 libxdamage1 libxfixes3 libxkbcommon0 libxrandr2",
		trixie: command + "libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libcups2t64 libgbm1 libxcomposite1 libxdamage1 libxfixes3 libxkbcommon0 libxrandr2",
		noble:  command + "libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libcups2t64 libgbm1 libxcomposite1 libxdamage1 libxfixes3 libxkbcommon0 libxrandr2",
		mint:   command + "libasound2 libatk-bridge2.0-0 libatk1.0-0 libcups2 libgbm1 libxcomposite1 libxdamage1 libxfixes3 libxkbcommon0 libxrandr2",
		fedora: "",
	} {
		e := host{goos: "linux", uid: 1000, osRelease: release}.diagnose(lddServer)
		if e == nil || len(e.MissingLibraries) != 10 || !slices.Contains(e.MissingLibraries, "libgbm.so.1") || e.Sandbox {
			t.Fatalf("%q: %+v", release, e)
		}
		if got := e.Install(); got != want {
			t.Errorf("%q:\n got %q\nwant %q", release, got, want)
		}
	}

	old := "/x/chrome: /lib/libc.so.6: version `GLIBC_2.29' not found (required by /x/chrome)\n" +
		"/x/chrome: /lib/libc.so.6: version `GLIBC_2.34' not found (required by /x/chrome)\n\tlibgbm.so.1 => not found\n"
	if e := (host{goos: "linux", uid: 1000, osRelease: buster}).diagnose(old); e == nil || e.Install() != "" || !strings.Contains(e.Detail, "GLIBC 2.34") {
		t.Errorf("an old system is offered packages: %+v", e)
	}
	if e := (host{goos: "linux", uid: 1000, userns: "0", osRelease: buster}).diagnose("FATAL: No usable sandbox!"); e == nil || !e.Sandbox ||
		!strings.Contains(e.Detail, "unprivileged_userns_clone=1") || e.Install() != "" {
		t.Errorf("sandbox: %+v", e)
	}
	loader := "chrome: error while loading shared libraries: libnss3.so: cannot open shared object file"
	if e := (host{goos: "linux", uid: 1000, osRelease: buster}).diagnose(loader); e == nil || !strings.HasSuffix(e.Install(), "fonts-liberation libnss3") {
		t.Errorf("loader: %+v", e)
	}
	if e := (host{goos: "linux"}).diagnose("all is well"); e != nil {
		t.Errorf("nothing is wrong: %+v", e)
	}
	var he *HostError
	if err := hostFailure(host{goos: "darwin"}, "the browser", "first\nlast words\n", nil); !errors.As(err, &he) || !strings.HasSuffix(he.Detail, "last words") {
		t.Error(err)
	}
}
