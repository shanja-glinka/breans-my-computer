package claudesession

import (
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

type promptPipeRunner struct {
	*fakeRunner
	prompt chan string
}

func (r promptPipeRunner) StartWithFiles(ctx context.Context, p ports.Process, files []*os.File) (ports.Session, error) {
	if len(files) != 1 {
		return nil, errors.New("missing inherited prompt pipe")
	}
	fd, err := syscall.Dup(int(files[0].Fd()))
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), "inherited-test-prompt")
	go func() {
		defer func() { _ = file.Close() }()
		raw, _ := io.ReadAll(file)
		r.prompt <- string(raw)
	}()
	return r.Start(ctx, p)
}

type promptGuard struct {
	context.Context
	expired bool
}

func (c promptGuard) LoopWrite(op string, n int, fn func(time.Time) (int, error)) error {
	if op != loopv1.WriteThreadStart || n != len("private instruction") {
		return errors.New("wrong prompt write identity")
	}
	deadline := time.Now().Add(time.Second)
	if c.expired {
		deadline = time.Now().Add(-time.Millisecond)
	}
	_, err := fn(deadline)
	return err
}

func TestProtectedClaudePromptUsesAnInheritedPipeAndHonorsExpiry(t *testing.T) {
	for _, expired := range []bool{false, true} {
		name := "reads_to_eof"
		if expired {
			name = "expired_grant_delivers_no_prompt"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, 20*time.Millisecond)
			runner := promptPipeRunner{h.runner, make(chan string, 1)}
			h.srv.sessions = runner
			id, err := h.srv.StartThread(promptGuard{t.Context(), expired}, ports.ThreadSpec{Cwd: h.cwd, BaseInstructions: "private instruction"})
			if expired {
				if id != "" || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("expired prompt result = %q, %v", id, err)
				}
			} else if err != nil || id == "" {
				t.Fatalf("protected prompt result = %q, %v", id, err)
			}
			requirePair(t, h.runner.process(t, 0).Argv, "--system-prompt-file", "/dev/fd/3")
			select {
			case got := <-runner.prompt:
				if expired && got != "" || !expired && got != "private instruction" {
					t.Fatal("inherited pipe did not deliver the authorized prompt")
				}
			case <-time.After(time.Second):
				t.Fatal("prompt pipe never reached EOF")
			}
			if !expired {
				thread := h.srv.find(id)
				thread.mu.Lock()
				bearer := thread.bearer
				thread.mu.Unlock()
				if bearer == "" || bearer == h.srv.token {
					t.Fatal("protected process still uses the shared bearer")
				}
			}
		})
	}
}

// A shared session cannot pass fd 3 through the unit. Its login bind, journal and
// write guard must survive the alternative transport, including an expired grant.
func TestSystemClaudePromptFIFO(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd units require Linux FIFO deadlines")
	}
	for _, expired := range []bool{false, true} {
		h := newHarness(t, 20*time.Millisecond)
		h.srv.loginBind = "claude"
		h.srv.launcherTurn = "unit"
		h.srv.journals = []string{h.cwd}
		result := make(chan string, 1)
		var path string
		h.runner.onStart = func(_ *fakeSession, p ports.Process) {
			if p.LoginBind != "claude" || p.LauncherTurn != "unit" || len(p.Journals) != 1 {
				t.Error("missing bind")
			}
			for i, arg := range p.Argv {
				if arg == "--system-prompt-file" {
					path = p.Argv[i+1]
				}
			}
			go func() {
				data, err := os.ReadFile(path)
				if err != nil {
					result <- "read failed"
					return
				}
				result <- string(data)
			}()
		}
		spec := ports.ThreadSpec{Cwd: h.cwd, BaseInstructions: "private instruction"}
		if _, err := h.srv.StartThread(t.Context(), spec); err == nil {
			t.Fatal("unprotected launch allowed")
		}
		_, err := h.srv.StartThread(promptGuard{t.Context(), expired}, spec)
		if expired && !errors.Is(err, context.DeadlineExceeded) || !expired && err != nil {
			t.Fatalf("launch: %v", err)
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("prompt path left after launch")
		}
		select {
		case got := <-result:
			if expired && got != "" || !expired && got != spec.BaseInstructions {
				t.Fatal("wrong protected bytes")
			}
		case <-time.After(time.Second):
			t.Fatal("reader stuck")
		}
	}
}
