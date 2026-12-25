package agentlauncher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// transferDigest is a well-formed SHA-256 hex digest for the answers of the stand-in launcher.
const transferDigest = "abababababababababababababababababababababababababababababababab"

// transferSudo writes a launcher stand-in: it records its argv in a file, prints the given stdout and stderr and
// exits with code. It returns the sudo path and the argv file, which does not exist when nothing ran.
func transferSudo(t *testing.T, stdout, stderr string, code int) (sudo, argv string) {
	t.Helper()
	dir := t.TempDir()
	argv = filepath.Join(dir, "argv")
	outFile := filepath.Join(dir, "stdout")
	errFile := filepath.Join(dir, "stderr")
	sudo = filepath.Join(dir, "sudo")
	if err := os.WriteFile(outFile, []byte(stdout), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(errFile, []byte(stderr), 0o600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + argv + "\ncat " + outFile + "\ncat " + errFile + " >&2\nexit " + strconv.Itoa(code) + "\n"
	if err := os.WriteFile(sudo, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return sudo, argv
}

// transferLauncher builds the launcher client that runs the stand-in.
func transferLauncher(sudo string) *Launcher {
	return New(Config{Sudo: sudo, Launcher: "/launch", Sessions: "/state/sessions"})
}

// readArgv returns the argv the stand-in recorded, one argument per line, or nil when it never ran.
func readArgv(t *testing.T, argv string) []string {
	t.Helper()
	raw, err := os.ReadFile(argv)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

func TestSessionTransferContractReadsTheLauncherMode(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		stdout, stderr string
		code           int
		want           bool
		wantErr        bool
	}{
		"launcher with the verbs":      {stdout: "breans-session-transfer-v1\n", code: 0, want: true},
		"old launcher refuses unknown": {stderr: "unknown mode\n", code: transferRefused, want: false},
		"other answer is not the mode": {stdout: "something else\n", code: 0, want: false},
		"failure is an error":          {code: 1, wantErr: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			sudo, argv := transferSudo(t, c.stdout, c.stderr, c.code)
			got, err := transferLauncher(sudo).SessionTransferContract(context.Background())
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, want error %v", err, c.wantErr)
			}
			if got != c.want {
				t.Fatalf("contract = %v, want %v", got, c.want)
			}
			if want := []string{"-n", "/launch", "session-transfer-contract"}; !slices.Equal(readArgv(t, argv), want) {
				t.Fatalf("argv = %q, want %q", readArgv(t, argv), want)
			}
		})
	}
}

func TestSessionExportCarriesExactArgumentsAndReadsTheAnswer(t *testing.T) {
	t.Parallel()
	answer := `{"members": 3, "bytes": 1200, "archive": 2048, "sha256": "` + transferDigest + `", "skipped": {"links": 1, "special": 0, "excluded": 2}}`
	sudo, argv := transferSudo(t, answer+"\n", "", 0)
	const out = "/state/transfer/t1/item.tar"
	got, err := transferLauncher(sudo).Export(context.Background(), "work_session", "ws-key-1", out, []string{"claude", "codex"}, 1<<20)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	want := []string{
		"-n", "/launch", "session-export", "--kind", "work-session", "--id", "ws-key-1",
		"--out", out, "--deny", "claude", "--deny", "codex", "--max-bytes", "1048576",
	}
	if !slices.Equal(readArgv(t, argv), want) {
		t.Fatalf("argv = %q, want %q", readArgv(t, argv), want)
	}
	expect := TransferExport{Members: 3, Bytes: 1200, Archive: 2048, SHA256: transferDigest, Skipped: TransferSkipped{Links: 1, Special: 0, Excluded: 2}}
	if got != expect {
		t.Fatalf("export = %+v, want %+v", got, expect)
	}
}

func TestSessionExportRefusesWhatTheLauncherWouldNotRun(t *testing.T) {
	t.Parallel()
	out := "/state/transfer/t1/item.tar"
	cases := map[string]struct {
		kind, ref, out string
		deny           []string
		maxBytes       int64
	}{
		"unknown kind":          {kind: "tree", ref: "k", out: out, maxBytes: 1},
		"empty reference":       {kind: "binding", ref: "", out: out, maxBytes: 1},
		"reference as a flag":   {kind: "binding", ref: "-x", out: out, maxBytes: 1},
		"reference with space":  {kind: "binding", ref: "a b", out: out, maxBytes: 1},
		"relative out path":     {kind: "binding", ref: "b", out: "item.tar", maxBytes: 1},
		"zero limit":            {kind: "binding", ref: "b", out: out, maxBytes: 0},
		"limit above four GiB":  {kind: "binding", ref: "b", out: out, maxBytes: 4<<30 + 1},
		"unknown provider deny": {kind: "binding", ref: "b", out: out, deny: []string{"root"}, maxBytes: 1},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			sudo, argv := transferSudo(t, transferDigest, "", 0)
			_, err := transferLauncher(sudo).Export(context.Background(), c.kind, c.ref, c.out, c.deny, c.maxBytes)
			if err == nil {
				t.Fatal("must be refused before the launcher runs")
			}
			if got := readArgv(t, argv); got != nil {
				t.Fatalf("the launcher ran with %q", got)
			}
		})
	}
}

func TestSessionTransferRefusalsCarryNoLauncherText(t *testing.T) {
	t.Parallel()
	const secret = "/var/lib/threads-agent/secret-place refused"
	sudo, _ := transferSudo(t, "", secret+"\n", transferRefused)
	l := transferLauncher(sudo)
	ctx := context.Background()
	const file = "/state/transfer/t/i.tar"
	_, exportErr := l.Export(ctx, "binding", "b1", file, nil, 1)
	_, importErr := l.Import(ctx, "binding", "b1", file, 1)
	_, removeErr := l.Remove(ctx, "binding", "b1")
	for name, err := range map[string]error{"export": exportErr, "import": importErr, "remove": removeErr} {
		if !errors.Is(err, ErrTransferRefused) {
			t.Fatalf("%s refusal = %v, want ErrTransferRefused", name, err)
		}
		if strings.Contains(err.Error(), "secret-place") {
			t.Fatalf("%s refusal carries launcher text: %v", name, err)
		}
	}
	failing, _ := transferSudo(t, "", secret+"\n", 2)
	_, err := transferLauncher(failing).Remove(ctx, "binding", "b1")
	if err == nil || errors.Is(err, ErrTransferRefused) {
		t.Fatalf("failure = %v, want a generic error", err)
	}
	if strings.Contains(err.Error(), "secret-place") {
		t.Fatalf("failure carries launcher text: %v", err)
	}
}

func TestSessionExportRejectsMalformedAnswers(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"not json":          "archive written\n",
		"empty archive":     `{"members": 0, "bytes": 0, "archive": 0, "sha256": "` + transferDigest + `"}`,
		"malformed digest":  `{"members": 1, "bytes": 1, "archive": 10, "sha256": "XYZ"}`,
		"digest upper case": `{"members": 1, "bytes": 1, "archive": 10, "sha256": "` + strings.ToUpper(transferDigest) + `"}`,
	}
	for name, stdout := range cases {
		t.Run(name, func(t *testing.T) {
			sudo, _ := transferSudo(t, stdout, "", 0)
			if _, err := transferLauncher(sudo).Export(context.Background(), "binding", "b1", "/state/transfer/t/i.tar", nil, 1); err == nil {
				t.Fatal("a malformed answer must be refused")
			}
		})
	}
}

func TestSessionImportReportsDoneOrAlready(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		stdout, stderr string
		want           string
		wantErr        bool
	}{
		"fresh import":          {stdout: `{"imported": "done", "members": 2, "bytes": 9, "sha256": "` + transferDigest + `"}`, want: "done"},
		"repeat of the archive": {stdout: `{"imported": "already", "sha256": "` + transferDigest + `"}`, stderr: "already imported\n", want: "already"},
		"unknown outcome":       {stdout: `{"imported": "merged", "sha256": "` + transferDigest + `"}`, wantErr: true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			sudo, argv := transferSudo(t, c.stdout, c.stderr, 0)
			in := "/state/transfer/t1/item.tar"
			got, err := transferLauncher(sudo).Import(context.Background(), "binding", "bind-1", in, 1024)
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v, want error %v", err, c.wantErr)
			}
			if err == nil && got.Imported != c.want {
				t.Fatalf("imported = %q, want %q", got.Imported, c.want)
			}
			want := []string{"-n", "/launch", "session-import", "--kind", "binding", "--id", "bind-1", "--in", in, "--max-bytes", "1024"}
			if !slices.Equal(readArgv(t, argv), want) {
				t.Fatalf("argv = %q, want %q", readArgv(t, argv), want)
			}
		})
	}
}

// transferScript writes a launcher stand-in from script and returns its path. The script is run as sudo.
func transferScript(t *testing.T, script string) string {
	t.Helper()
	sudo := filepath.Join(t.TempDir(), "sudo")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return sudo
}

// The payloads below are the launcher's own answers to session-remove: a list of the parts it moved, which is empty
// with "nothing there" on stderr when nothing was there.
func TestSessionRemoveReportsPartsOrAbsence(t *testing.T) {
	t.Parallel()
	t.Run("parts moved to quarantine", func(t *testing.T) {
		t.Parallel()
		sudo, argv := transferSudo(t, `{"removed": ["tree", "journals"]}`+"\n", "", 0)
		got, err := transferLauncher(sudo).Remove(context.Background(), "work_session", "ws-key-1")
		if err != nil {
			t.Fatalf("remove: %v", err)
		}
		if !slices.Equal(got.Removed, []string{"tree", "journals"}) || got.Absent {
			t.Fatalf("remove = %+v", got)
		}
		want := []string{"-n", "/launch", "session-remove", "--kind", "work-session", "--id", "ws-key-1"}
		if !slices.Equal(readArgv(t, argv), want) {
			t.Fatalf("argv = %q, want %q", readArgv(t, argv), want)
		}
	})
	t.Run("only the tree moved", func(t *testing.T) {
		t.Parallel()
		sudo, _ := transferSudo(t, `{"removed": ["tree"]}`+"\n", "", 0)
		got, err := transferLauncher(sudo).Remove(context.Background(), "binding", "bind-2")
		if err != nil || got.Absent || !slices.Equal(got.Removed, []string{"tree"}) {
			t.Fatalf("remove = %+v, %v; want the tree only", got, err)
		}
	})
	t.Run("nothing there is absent, as the launcher prints it", func(t *testing.T) {
		t.Parallel()
		sudo, _ := transferSudo(t, `{"removed": []}`+"\n", "launch: nothing there\n", 0)
		got, err := transferLauncher(sudo).Remove(context.Background(), "binding", "bind-1")
		if err != nil || !got.Absent || len(got.Removed) != 0 {
			t.Fatalf("remove = %+v, %v; want absent", got, err)
		}
	})
	t.Run("an empty list without the notice is not an answer", func(t *testing.T) {
		t.Parallel()
		sudo, _ := transferSudo(t, `{"removed": []}`+"\n", "", 0)
		if _, err := transferLauncher(sudo).Remove(context.Background(), "binding", "bind-1"); !errors.Is(err, ErrTransferAnswer) {
			t.Fatalf("remove = %v, want ErrTransferAnswer", err)
		}
	})
	t.Run("silence is not an answer", func(t *testing.T) {
		t.Parallel()
		sudo, _ := transferSudo(t, "", "", 0)
		if _, err := transferLauncher(sudo).Remove(context.Background(), "binding", "bind-1"); !errors.Is(err, ErrTransferAnswer) {
			t.Fatalf("silent remove = %v, want ErrTransferAnswer", err)
		}
	})
	for _, answer := range []string{
		`{}`,
		`{"removed": null}`,
		`{"removed": "tree"}`,
		`{"removed": {"tree": true}}`,
		`{"removed": ["sessions"]}`,
		`{"removed": ["tree", "tree"]}`,
		`{"removed": [1]}`,
		`["tree"]`,
	} {
		t.Run("shape "+answer, func(t *testing.T) {
			t.Parallel()
			sudo, _ := transferSudo(t, answer+"\n", "launch: nothing there\n", 0)
			if _, err := transferLauncher(sudo).Remove(context.Background(), "binding", "bind-1"); !errors.Is(err, ErrTransferAnswer) {
				t.Fatalf("remove %s = %v, want ErrTransferAnswer", answer, err)
			}
		})
	}
}

// A refusal that names a busy holder of the item is ErrTransferBusy; any other refusal stays ErrTransferRefused. The
// two are told apart only by the launcher's stderr category, and neither carries the launcher's words.
func TestSessionTransferBusyIsNotARefusal(t *testing.T) {
	t.Parallel()
	const file = "/state/transfer/t/i.tar"
	for _, tc := range []struct {
		name, stderr string
		busy         bool
	}{
		{"unit or launch of the root", "launch: a unit or a launch of this session root is live\n", true},
		{"another launch under way", "launch: another launch of this session root is under way\n", true},
		{"foreign destination", "launch: the destination is not empty\n", false},
		{"another archive imported", "launch: the destination was imported from another archive\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sudo, _ := transferSudo(t, "", tc.stderr, transferRefused)
			l := transferLauncher(sudo)
			ctx := context.Background()
			_, importErr := l.Import(ctx, "binding", "b1", file, 1)
			_, removeErr := l.Remove(ctx, "binding", "b1")
			for name, err := range map[string]error{"import": importErr, "remove": removeErr} {
				wantSentinel, otherSentinel := ErrTransferRefused, ErrTransferBusy
				if tc.busy {
					wantSentinel, otherSentinel = ErrTransferBusy, ErrTransferRefused
				}
				if !errors.Is(err, wantSentinel) {
					t.Fatalf("%s = %v, want %v", name, err, wantSentinel)
				}
				if errors.Is(err, otherSentinel) {
					t.Fatalf("%s = %v, which is also %v", name, err, otherSentinel)
				}
				if strings.Contains(err.Error(), "launch:") || strings.Contains(err.Error(), "destination") {
					t.Fatalf("%s carries launcher text: %v", name, err)
				}
			}
		})
	}
}

// A cut-off verb whose children keep the output pipes open must still return, as ErrTransferNotRun, once the
// launcher's pipes are given up on.
func TestCutOffVerbReturnsWhenItsChildKeepsThePipes(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "pid")
	// The stand-in starts a child that inherits its output and then waits; the deadline kills the stand-in, not the child.
	sudo := transferScript(t, "sleep 60 &\necho $! > "+pidFile+"\nwait\n")
	t.Cleanup(func() {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			return
		}
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	})
	l := transferLauncher(sudo)
	start := time.Now()
	_, _, err := l.runTransfer(context.Background(), time.Second, "session-remove", "--kind", "binding", "--id", "bind-1")
	if !errors.Is(err, ErrTransferNotRun) {
		t.Fatalf("cut-off verb = %v, want ErrTransferNotRun", err)
	}
	if elapsed := time.Since(start); elapsed >= 30*time.Second {
		t.Fatalf("cut-off verb returned after %s; the call waited for the child's pipes", elapsed)
	}
}
