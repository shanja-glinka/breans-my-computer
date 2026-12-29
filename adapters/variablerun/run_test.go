package variablerun

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/variables"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/platform/redact"
)

const canary = "fake-test-value"

func sample() request {
	return request{Args: []string{"printenv", "SAMPLE"}, Values: map[string]string{"SAMPLE": canary}}
}

func TestVariableRejectsUnsafeInput(t *testing.T) {
	for _, name := range []string{"PATH", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "HTTPS_PROXY", "A=B", "BASH_ENV", ""} {
		if (request{Args: []string{"true"}, Values: map[string]string{name: canary}}).valid() {
			t.Errorf("accepted %s", name)
		}
	}
	for _, args := range [][]string{nil, {""}, {"env", canary}, {"env", "\x00"}} {
		text, err := Run(t.Context(), args, "", sample().Values, nil)
		if !errors.Is(err, errRefused) || text != "" {
			t.Fatal("unsafe request was not refused")
		}
	}
	for _, bad := range [][]string{{"*", "allowed.example"}, {"*.example"}, {"https://allowed.example"}, {"127.0.0.1"}} {
		if _, err := Run(t.Context(), sample().Args, "", sample().Values, bad); !errors.Is(err, errRefused) {
			t.Fatal("invalid address policy")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Run(ctx, sample().Args, "", sample().Values, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled request was not stopped")
	}
}

func TestVariableCapture(t *testing.T) {
	m := redact.New(sample().Values)
	var c capture
	_, _ = c.Write([]byte(strings.Repeat("a", maxOutput-5) + "fake-"))
	_, _ = c.Write([]byte("test-value"))
	got, err := c.result(m)
	if err != nil || len(got) != maxOutput || strings.Contains(got, "fake-") {
		t.Fatal("output truncated before masking")
	}
	c = capture{}
	_, _ = c.Write(bytes.Repeat([]byte("€"), maxOutput))
	if got, err := c.result(m); err != nil || !utf8.ValidString(got) || len(got) > maxOutput {
		t.Fatal("partial UTF-8 output")
	}
	for _, raw := range [][]byte{{0xff, 0xd8}, {0}, bytes.Repeat([]byte("x"), maxCapture+1)} {
		c = capture{}
		_, _ = c.Write(raw)
		if got, err := c.result(m); !errors.Is(err, errOutput) || got != "" {
			t.Fatal("unchecked output exposed")
		}
	}
}

func TestVariableLaunchRequiresLiveCaller(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		if cancelled {
			cancel()
		}
		var ack, reply bytes.Buffer
		got := readReport(ctx, strings.NewReader(`{"State":"ready"}{"State":"ready"}`), &ack)
		cancel()
		if (got.State == stateReady) == cancelled || ready(json.NewEncoder(&reply), &ack) == cancelled || ack.Len() != 0 {
			t.Fatal("launch must be acknowledged exactly once and only before cancellation")
		}
	}
}

func TestVariableTimeoutRequiresShutdownProofAndWithholdsOutput(t *testing.T) {
	for _, clean := range []string{"true", "false"} {
		ctx, cancel := context.WithTimeoutCause(t.Context(), time.Second, errLate)
		// Model the supervisor waiting for the lifeline to close. Even the
		// first complete line only contains a fragment of the test value.
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `printf '{"State":"ready"}' >&3; printf 'fake-te\nst'; cat >/dev/null; printf '{"State":"ended","Clean":%s}' "$1" >&3`, "sh", clean)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		got, err := execute(ctx, cmd, nil, redact.New(sample().Values))
		cancel()
		want := errLate
		if clean == "false" {
			want = errUnclear
		}
		if got != "" || !errors.Is(err, want) || want.Output != "" {
			t.Fatal("timeout exposed partial output or hid an unconfirmed shutdown")
		}
	}
}

func TestVariableNetworkDiagnostics(t *testing.T) {
	g := &gate{}
	g.keep(&g.refused, "PRIVATE.example:443")
	g.keep(&g.refused, "other.example:443")
	allowed := []string{"hidden.example"}
	values := map[string]string{"ONE": "private.example:443", "TWO": "HIDDEN.example"}
	note := strings.ToLower(networkNote(values, allowed, g))
	if strings.Contains(note, "private") || strings.Contains(note, "hidden") || !strings.Contains(note, "other.example") || allowed[0] != "hidden.example" {
		t.Fatal("unsafe or incomplete network diagnostics")
	}
}

func TestVariableCaptureBothDescriptors(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires a system shell")
	}
	for _, status := range []string{"0", "1"} {
		// The shell stands in for the program inside, which reports on descriptor 3.
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", `printf fake-; printf test-value >&2; printf '{"State":"ended","Code":%d,"Clean":true}' "$1" >&3`, "sh", status)
		cmd.Env = []string{"PATH=/usr/bin:/bin"}
		got, err := execute(t.Context(), cmd, nil, redact.New(sample().Values))
		var failed *variables.Failure
		if status == "1" && errors.As(err, &failed) && failed.ExitCode == 1 {
			got, err = failed.Output, nil
		}
		if err != nil || got != "[redacted]" {
			t.Fatal("unsafe response across streams", err)
		}
	}
}

func TestVariableSources(t *testing.T) {
	src := t.TempDir()
	dest := t.TempDir()
	file := filepath.Join(src, "script")
	if err := os.WriteFile(file, []byte("test"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := prepare(t.Context(), dest, src); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dest, "work", "script")
	if err := os.WriteFile(dst, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "test" {
		t.Fatal("source changed")
	}
	link := filepath.Join(src, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if prepare(t.Context(), t.TempDir(), src) == nil {
		t.Fatal("followed symlink")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, link); err != nil {
		t.Fatal(err)
	}
	if prepare(t.Context(), t.TempDir(), src) == nil {
		t.Fatal("followed hard link")
	}
}

func TestVariableSweepLeavesOtherFoldersAlone(t *testing.T) {
	temp := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	run, err := os.MkdirTemp(temp, folderPrefix)
	if err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(temp, folderPrefix+"backup")
	if err := os.Mkdir(unrelated, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(run, "locked", "file"), "test", 0o600)
	if err := os.Symlink("../"+filepath.Base(unrelated), filepath.Join(run, "sibling")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(run, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unrelated, 0o500); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{run, unrelated} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	sweepFolders(temp)
	if _, err := os.Stat(run); !os.IsNotExist(err) {
		t.Fatal("abandoned temporary folder retained")
	}
	if info, err := os.Stat(unrelated); err != nil || info.Mode().Perm() != 0o500 {
		t.Fatal("an unrelated folder was removed or changed")
	}
}

func TestVariableGateRefusals(t *testing.T) {
	g := &gate{allowed: []string{"allowed.example"}, dial: dialPublic}
	if host, addr := g.destination(httptest.NewRequest(http.MethodConnect, "allowed.example:443", http.NoBody)); host != "allowed.example" || addr != "allowed.example.:443" {
		t.Fatal("CONNECT must use absolute DNS and the original SNI")
	}
	for _, host := range []string{"unlisted.example:443", "allowed.example:80", "allowed.example.other:443", "[allowed.example]:443", "127.0.0.1:443", "allowed.example"} {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodConnect, "allowed.example:443", http.NoBody)
		r.Host = host
		g.ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden {
			t.Error(host)
		}
	}
	for _, addr := range []string{"127.0.0.1:443", "[::1]:443", "10.0.0.1:443", "169.254.169.254:443"} {
		if publicOnly("tcp", addr, nil) == nil {
			t.Fatal("private address allowed")
		}
	}
}

func TestVariableNoUnguardedFallback(t *testing.T) {
	// No executable inside the fence. Even on a system where the fence is
	// unavailable, the caller must never run the requested program directly.
	r := sample()
	r.Args = []string{"/usr/bin/true"}
	if got, err := run(t.Context(), filepath.Join(t.TempDir(), "missing"), r, "", nil, dialPublic); err == nil || got != "" {
		t.Fatal("unprotected execution")
	}
}

// TestMain lets the test binary stand in for workcore inside the OS sandbox.
func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == "project" && os.Args[2] == InsideCommand {
		os.Exit(Inside())
	}
	os.Exit(m.Run())
}

// sandboxed runs commands behind the real guard of this system. The network is
// a local server that answers for one allowed name.
type sandboxed struct {
	t       *testing.T
	helper  string
	sources string
	server  *httptest.Server
	hits    atomic.Int32
	seen    atomic.Pointer[string]
}

func newSandbox(t *testing.T) *sandboxed {
	t.Helper()
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.CommandContext(t.Context(), "/usr/bin/sandbox-exec", "-p", "(version 1)(deny default)(allow process-exec)(allow file-read* (subpath \"/usr\") (subpath \"/bin\") (subpath \"/System\"))", "/usr/bin/true").CombinedOutput()
		if err != nil && strings.Contains(string(out), "sandbox_apply: Operation not permitted") {
			t.Skip("nested sandbox-exec is unavailable")
		}
	case "linux":
		if _, err := os.Stat("/usr/bin/bwrap"); err != nil {
			t.Skip("bubblewrap unavailable")
		}
	default:
		t.Skip("no system sandbox")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		t.Fatal(err)
	}
	s := &sandboxed{t: t, helper: exe, sources: t.TempDir()}
	s.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.hits.Add(1)
		s.seen.Store(new(r.Header.Get("X-Key")))
		_, _ = w.Write([]byte(`{"answer":42}`))
	}))
	t.Cleanup(s.server.Close)
	root := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.server.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(s.sources, "ca.crt"), root, 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s *sandboxed) run(ctx context.Context, addresses []string, argv ...string) (string, *variables.Failure) {
	s.t.Helper()
	r := sample()
	r.Args = argv
	text, err := run(ctx, s.helper, r, s.sources, addresses, func(ctx context.Context, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", s.server.Listener.Addr().String())
	})
	var failed *variables.Failure
	if err != nil && !errors.As(err, &failed) {
		s.t.Fatal(err)
	}
	if failed != nil {
		text = failed.Output
	}
	if strings.Contains(text, canary) || failed != nil && strings.Contains(failed.Reason, canary) {
		s.t.Fatal("the value reached the caller")
	}
	return text, failed
}

func (s *sandboxed) shell(addresses []string, script string, args ...string) (string, *variables.Failure) {
	s.t.Helper()
	return s.run(s.t.Context(), addresses, append([]string{"/bin/sh", "-c", script, "sh"}, args...)...)
}

func write(t *testing.T, at, text string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
	return at
}

func TestVariableSandbox(t *testing.T) {
	home, temp := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", temp)
	t.Setenv("UNRELATED_TEST", "must-not-pass")
	s := newSandbox(t)
	allowed := []string{"example.com"}

	t.Run("shell", func(t *testing.T) {
		got, failed := s.shell(nil, `printf 'one\ntwo\n' | tr o 0 | sort > sorted; cat sorted; printf 'ok:%s:%s' "$SAMPLE" "$UNRELATED_TEST"`)
		if failed != nil || got != "0ne\ntw0\nok:[redacted]:" {
			t.Fatalf("pipeline: %q %v", got, failed)
		}
	})
	t.Run("exit code", func(t *testing.T) {
		got, failed := s.shell(nil, `echo "bad key $SAMPLE" >&2; exit 7`)
		if failed == nil || failed.ExitCode != 7 || got != "bad key [redacted]\n" || !strings.Contains(failed.Reason, "no network") {
			t.Fatalf("lost the failure: %q %v", got, failed)
		}
		if _, failed := s.run(t.Context(), nil, "no-such-program"); failed != errMissing {
			t.Fatal("missing program", failed)
		}
		if _, failed := s.shell(nil, `printf '\377\376'; exit 3`); failed == nil || failed.ExitCode != 3 || !strings.Contains(failed.Reason, "withheld") {
			t.Fatal("hidden output", failed)
		}
	})
	t.Run("programs", func(t *testing.T) {
		for name, args := range map[string][]string{
			"python3": {"-c", "import subprocess; print(subprocess.check_output(['echo', 'ran']).decode().strip())"},
			"git":     {"--version"}, "jq": {"-n", "\"ran\""}, "node": {"-e", "console.log(require('child_process').execSync('echo ran').toString())"},
		} {
			if _, err := exec.LookPath(name); err != nil {
				continue
			}
			got, failed := s.run(t.Context(), nil, append([]string{name}, args...)...)
			if failed == errMissing {
				continue // of a version manager in the real home folder
			}
			if failed != nil || !strings.Contains(got, "ran") && !strings.Contains(got, "git version") {
				t.Errorf("%s: %q %v", name, got, failed)
			}
		}
	})
	t.Run("home", func(t *testing.T) {
		key := write(t, filepath.Join(home, ".ssh", "id_test"), "private", 0o600)
		version := filepath.Join(home, ".nvm", "versions", "node", "v9.0.0")
		token := write(t, filepath.Join(version, "etc", "npmrc"), "private", 0o600)
		tool := write(t, filepath.Join(version, "bin", "sample-tool"), "#!/bin/sh\necho tool\n", 0o700)
		got, failed := s.shell(nil, `sample-tool; cat "$1" "$2"; ln "$1" l && cat l; echo x > "$1"; echo x > "$3"; echo x > "$4"; echo end`, key, token, tool, filepath.Join(home, "new"))
		if failed != nil || !strings.HasPrefix(got, "tool\n") || strings.Contains(got, "private") || !strings.HasSuffix(got, "end\n") {
			t.Fatalf("home folder: %q %v", got, failed)
		}
		if raw, err := os.ReadFile(key); err != nil || string(raw) != "private" {
			t.Fatal("wrote outside the private folder")
		}
		if _, err := os.Stat(filepath.Join(home, "new")); !os.IsNotExist(err) {
			t.Fatal("created a file outside the private folder")
		}
		if _, failed := s.run(t.Context(), nil, key); failed != errBlocked && failed != errMissing {
			t.Fatal("ran a file outside the program folders", failed)
		}
	})
	t.Run("network", func(t *testing.T) {
		if _, err := exec.LookPath("curl"); err != nil {
			t.Skip("curl unavailable")
		}
		got, failed := s.shell(allowed, `curl -sS --cacert ca.crt -H "X-Key: $SAMPLE" -o response.txt -w '%{http_code} ' https://example.com/ && cat response.txt`)
		if failed != nil || got != `200 {"answer":42}` || *s.seen.Load() != canary {
			t.Fatalf("allowed address: %q %v", got, failed)
		}
		before := s.hits.Load()
		for _, script := range []string{
			`curl -sS --cacert ca.crt https://other.example/`,
			`curl -sS --noproxy '*' -k "$1"`,
			`curl -sS --noproxy '*' -k --resolve "example.com:$2:127.0.0.1" "https://example.com:$2/"`,
			`curl -sS --cacert ca.crt --connect-to other.example:443:example.com:443 https://other.example/`,
		} {
			_, port, _ := net.SplitHostPort(s.server.Listener.Addr().String())
			if got, failed := s.shell(allowed, script, s.server.URL, port); failed == nil {
				t.Errorf("reached a closed address: %s %q", script, got)
			}
		}
		if s.hits.Load() != before {
			t.Fatal("the server answered past the gate")
		}
		_, failed = s.shell(allowed, `curl -sS https://other.example/`)
		if failed == nil || !strings.Contains(failed.Reason, "other.example") || !strings.Contains(failed.Reason, "example.com") {
			t.Fatal("the refused address is not named", failed)
		}
		_, failed = s.shell(allowed, `curl -sS "https://$(printf %s "$SAMPLE" | tr a-z A-Z).example/"`)
		if failed == nil || strings.Contains(strings.ToLower(failed.Reason), canary) || !strings.Contains(failed.Reason, "was refused") {
			t.Fatal("a refused name repeated the value", failed)
		}
		if got, _ := s.shell(allowed, `curl -sS http://example.com/`); !strings.Contains(got, "HTTPS") {
			t.Fatalf("plain HTTP has no explanation: %q", got)
		}
	})
	t.Run("output", func(t *testing.T) {
		for _, script := range []string{
			`echo "$SAMPLE"`, `printf %s "$SAMPLE" | base64`, `printf 'user:%s' "$SAMPLE" | base64`,
			`printf fake-; printf test-value >&2`, `echo fake-test; echo -value`, `env`,
		} {
			got, failed := s.shell(nil, script)
			if failed != nil || !strings.Contains(got, "[redacted]") || strings.Contains(got, "test-value") {
				t.Errorf("%s: %q %v", script, got, failed)
			}
		}
	})
	t.Run("background", func(t *testing.T) {
		scripts := []string{`sleep 60 & echo $!`, `(trap '' HUP TERM; sleep 60 >/dev/null 2>&1 & echo $!)`}
		if _, err := os.Stat("/usr/bin/perl"); err == nil {
			scripts = append(scripts, `perl -MPOSIX -e 'exit if fork; POSIX::setsid(); if (my $p = fork) { print "$p\n"; exit } close STDOUT; close STDERR; sleep 60'; sleep 0.3`)
		}
		for _, script := range scripts {
			began := time.Now()
			got, failed := s.shell(nil, script)
			if failed != nil || time.Since(began) > 20*time.Second {
				t.Fatalf("%s: %q %v", script, got, failed)
			}
			gone(t, got)
		}
		if got, failed := s.shell(nil, `kill -9 $PPID; kill -STOP $PPID; echo alive`); failed != nil || !strings.Contains(got, "alive") {
			t.Fatalf("the command stopped its supervisor: %q %v", got, failed)
		}
	})
	t.Run("time limit", func(t *testing.T) {
		ctx, cancel := context.WithTimeoutCause(t.Context(), 2*time.Second, errLate)
		defer cancel()
		// Observe the synthetic PID independently of the withheld output.
		pid := make(chan string, 1)
		if runtime.GOOS == "darwin" {
			go func() {
				defer close(pid)
				for ctx.Err() == nil {
					files, _ := filepath.Glob(filepath.Join(temp, folderPrefix+"*", "work", "sandbox.pid"))
					if len(files) == 1 {
						if b, err := os.ReadFile(files[0]); err == nil && len(b) > 0 {
							pid <- string(b)
							return
						}
					}
					time.Sleep(10 * time.Millisecond)
				}
			}()
		}
		got, failed := s.run(ctx, nil, "/bin/sh", "-c", `echo $$ > sandbox.pid; printf 'fake-te\nst'; sleep 60`)
		if failed == nil || failed.Reason != errLate.Reason || got != "" {
			t.Fatalf("time limit: %q %v", got, failed)
		}
		if runtime.GOOS == "darwin" {
			gone(t, <-pid)
		}
	})
	t.Run("folder", func(t *testing.T) {
		_, _ = s.shell(nil, `mkdir d; echo "$SAMPLE" > d/f; chmod 000 d; chflags uchg ca.crt`)
		if left, err := os.ReadDir(temp); err != nil || len(left) != 0 {
			t.Fatal("a private folder is left", left, err)
		}
	})
}

// gone checks a process of the sandbox by the number it printed. On Linux the
// number belongs to a namespace that no longer exists.
func gone(t *testing.T, printed string) {
	t.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(printed))
	if err != nil {
		t.Fatalf("no process number in %q", printed)
	}
	if runtime.GOOS == "darwin" && syscall.Kill(pid, 0) == nil {
		t.Fatal("a process outlived its command")
	}
}

// TestVariableInsideRefusesWithoutFence matters more than it looks: the sweep
// of the program inside must never see the processes of a person.
func TestVariableInsideRefusesWithoutFence(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := sample()
	r.Args = []string{"/usr/bin/printenv", "SAMPLE"}
	payload, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "project", InsideCommand)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir()}
	if out, err := execute(t.Context(), cmd, payload, redact.New(r.Values)); !errors.Is(err, errGuard) || out != "" {
		t.Fatal("ran outside the sandbox", err)
	}
}

func TestVariableHomeTools(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	node := filepath.Join(home, ".nvm", "versions", "node")
	for _, at := range []string{"v9.11.2/bin", "v24.1.0/bin", "v24.1.0/lib", "v24.1.0/etc"} {
		if err := os.MkdirAll(filepath.Join(node, at), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("/etc", filepath.Join(node, "v99.0.0")); err != nil {
		t.Fatal(err)
	}
	bins, reads := homeTools(home)
	if !slices.Equal(bins, []string{node + "/v24.1.0/bin", node + "/v9.11.2/bin"}) || !slices.Equal(reads, []string{node + "/v24.1.0/bin", node + "/v24.1.0/lib", node + "/v9.11.2/bin"}) {
		t.Fatal(bins, reads)
	}
}
