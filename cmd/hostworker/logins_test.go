package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/hostclient"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

// loginsTestHome makes a canonical home directory with ~/.local/bin under it, and points HOME and PATH at them. The bin directory holds
// a fake CLI that prints a version line: claude-work, and my-claude, a name outside the template.
func loginsTestHome(t *testing.T) (home, bin string) {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin = filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Join(home, ".local"), bin} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"claude-work", "my-claude"} {
		p := filepath.Join(bin, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\necho 'claude 1.2.3 (Claude Code)'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	return home, bin
}

func TestLoginsListAddConfirmRemove(t *testing.T) {
	home, bin := loginsTestHome(t)
	state := t.TempDir()
	var out, errOut bytes.Buffer
	if code := loginsAction([]string{"list"}, state, &out, &errOut); code != 0 {
		t.Fatalf("list exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "claude-work") {
		t.Fatalf("list does not offer the command the computer has: %s", out.String())
	}
	if strings.Contains(out.String(), home) {
		t.Fatalf("list prints the home directory: %s", out.String())
	}
	out.Reset()
	if code := loginsAction([]string{"add", "claude", filepath.Join(bin, "my-claude")}, state, &out, &errOut); code != 0 {
		t.Fatalf("add exit %d: %s", code, errOut.String())
	}
	fields := strings.Fields(out.String())
	if len(fields) < 2 || fields[0] != "added" {
		t.Fatalf("add printed %q", out.String())
	}
	id := fields[1]
	out.Reset()
	if code := loginsAction([]string{"confirm", id}, state, &out, &errOut); code != 0 {
		t.Fatalf("confirm exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "confirmed "+id+" generation 2") {
		t.Fatalf("confirm printed %q", out.String())
	}
	out.Reset()
	if code := loginsAction([]string{"list"}, state, &out, &errOut); code != 0 || !strings.Contains(out.String(), id) {
		t.Fatalf("list after add does not show the login %s: %s", id, out.String())
	}
	out.Reset()
	if code := loginsAction([]string{"remove", id}, state, &out, &errOut); code != 0 || !strings.Contains(out.String(), "removed "+id) {
		t.Fatalf("remove exit %d printed %q: %s", code, out.String(), errOut.String())
	}
	out.Reset()
	if code := loginsAction([]string{"list"}, state, &out, &errOut); code != 0 || strings.Contains(out.String(), id) {
		t.Fatalf("list after remove still shows %s: %s", id, out.String())
	}
}

// pollBody records the JSON body of the last request the host link sent.
type pollBody struct{ body []byte }

func (p *pollBody) Post(_ context.Context, _, _ string, in, _ any) error {
	raw, err := json.Marshal(in)
	p.body = raw
	return err
}

// The report every poll sends carries the provider logins (IMPL-087 r2 item 14): the program is wrapped with the logins before the link
// holds it, and the link puts them on the wire. The primary login of a program started as claude-work-2 is named by that program, not by the
// internal label default.
func TestThePollReportCarriesTheProviderLogins(t *testing.T) {
	loginsTestHome(t)
	reg, err := openLoginRegistry(t.TempDir(), []string{"claude"}, map[string]string{"claude": "claude-work-2"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	program := hostworker.ProgramWithLogins(func() *ports.ProgramStatus {
		return &ports.ProgramStatus{State: "current", Since: time.Unix(0, 0).UTC()}
	}, reg)
	transport := &pollBody{}
	link := linkWithProgram(hostclient.New(transport, "host"), program)
	if _, _, err := link.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Program struct {
			Logins wire.ProviderLogins `json:"logins"`
		} `json:"program"`
	}
	if err := json.Unmarshal(transport.body, &sent); err != nil {
		t.Fatalf("poll body %s: %v", transport.body, err)
	}
	if len(sent.Program.Logins) != 1 || sent.Program.Logins[0].Executor != "claude" || len(sent.Program.Logins[0].Items) != 1 {
		t.Fatalf("the poll reported logins %+v, want the claude list: %s", sent.Program.Logins, transport.body)
	}
	if label := sent.Program.Logins[0].Items[0].Label; label != "claude-work-2" {
		t.Fatalf("the primary login is reported as %q, want the program claude-work-2", label)
	}
	if plain := linkWithProgram(hostclient.New(transport, "host"), nil); plain == nil {
		t.Fatal("a link without a program report was lost")
	}
}

func TestLoginsRejectsWrongUse(t *testing.T) {
	_, bin := loginsTestHome(t)
	state := t.TempDir()
	var out, errOut bytes.Buffer
	if code := loginsAction(nil, state, &out, &errOut); code != 2 {
		t.Errorf("no subcommand exit = %d, want 2", code)
	}
	if code := loginsAction([]string{"frobnicate"}, state, &out, &errOut); code != 2 {
		t.Errorf("unknown subcommand exit = %d, want 2", code)
	}
	if code := loginsAction([]string{"add", "gemini", filepath.Join(bin, "my-claude")}, state, &out, &errOut); code != 1 {
		t.Errorf("add for an executor without login kinds exit = %d, want 1", code)
	}
	if code := loginsAction([]string{"confirm", strings.Repeat("a", 32)}, state, &out, &errOut); code != 1 {
		t.Errorf("confirm of an unknown login exit = %d, want 1", code)
	}
	if code := loginsAction([]string{"list"}, "", &out, &errOut); code != 2 {
		t.Errorf("no state root exit = %d, want 2", code)
	}
}

func TestRunLoginVersionReadsTheFirstLine(t *testing.T) {
	_, bin := loginsTestHome(t)
	line, err := runLoginVersion(context.Background(), filepath.Join(bin, "my-claude"))
	if err != nil || line != "claude 1.2.3 (Claude Code)" {
		t.Fatalf("version line = %q, %v", line, err)
	}
}

func TestRunLoginVersionIsBoundedInTime(t *testing.T) {
	_, bin := loginsTestHome(t)
	slow := filepath.Join(bin, "slow")
	if err := os.WriteFile(slow, []byte("#!/bin/sh\nsleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := runLoginVersion(ctx, slow); err == nil {
		t.Fatal("a command that does not answer was accepted")
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("the probe took %s; it must stop at its deadline", elapsed)
	}
}

func TestBoundedOutputKeepsOnlyTheCap(t *testing.T) {
	out := &boundedOutput{max: 8}
	if n, err := out.Write([]byte("0123456789")); n != 10 || err != nil {
		t.Fatalf("write = %d, %v; want all bytes accepted", n, err)
	}
	if string(out.buf) != "01234567" {
		t.Fatalf("kept %q, want the first eight bytes", out.buf)
	}
}

// TestPersonalActionDispatchesLogins checks the flag and the positional arguments the shell passes to the program's logins action.
func TestPersonalActionDispatchesLogins(t *testing.T) {
	_, bin := loginsTestHome(t)
	state := t.TempDir()
	var out, errOut bytes.Buffer
	if code := runPersonalAction("logins", []string{"-state", state, "--", "list"}, &out, &errOut); code != 0 {
		t.Fatalf("logins list through the action exit %d: %s", code, errOut.String())
	}
	out.Reset()
	if code := runPersonalAction("logins", []string{"-state", state, "--", "add", "claude", filepath.Join(bin, "my-claude")}, &out, &errOut); code != 0 || !strings.HasPrefix(out.String(), "added ") {
		t.Fatalf("logins add through the action exit %d printed %q: %s", code, out.String(), errOut.String())
	}
	if code := runPersonalAction("logins", []string{"list"}, &out, &errOut); code != 2 {
		t.Fatalf("logins without a state root exit = %d, want 2", code)
	}
}
