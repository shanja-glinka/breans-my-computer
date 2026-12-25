package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/processhost"
	"github.com/shanja-glinka/agent-threads/services/main/internal/platform/logging"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

func TestProcessReportsFirstOutputWhileStillRunning(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	stages := make(chan string, 3)
	done := make(chan error, 1)
	runner := processRunner{}
	go func() {
		_, err := runner.Run(t.Context(), ports.Process{
			Argv: []string{"/bin/sh", "-c", `printf 'handshake\noutput\n'; while [ ! -f "$1" ]; do sleep .02; done`, "fixture", release},
			Lifecycle: &ports.TurnLifecycle{
				Started:     func() { stages <- "started" },
				FirstOutput: func() { stages <- "first_output" },
			},
			OutputClass: func(line []byte) (bool, bool) { return true, bytes.Equal(line, []byte("output\n")) },
		})
		done <- err
	}()
	for _, want := range []string{"started", "first_output"} {
		select {
		case got := <-stages:
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("stage %q was delayed until the process exit", want)
		}
	}
	select {
	case err := <-done:
		t.Fatalf("the process finished before the test released it: %v", err)
	default:
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestProcessRefusedBeforeSpawnReportsNoStage(t *testing.T) {
	runner := processRunner{}
	p := ports.Process{
		Argv: []string{filepath.Join(t.TempDir(), "missing")},
		Lifecycle: &ports.TurnLifecycle{
			Started:     func() { t.Error("a missing executable started") },
			FirstOutput: func() { t.Error("a missing executable produced output") },
		},
		OutputClass: func([]byte) (bool, bool) { return true, true },
	}
	if _, err := runner.Run(t.Context(), p); !errors.Is(err, ports.ErrNotStarted) {
		t.Fatalf("missing executable: %v", err)
	}
}

func TestLoopStageTraceparentReachesTheJSONLog(t *testing.T) {
	for _, stage := range []string{"started", "first_output"} {
		var output bytes.Buffer
		log, err := logging.New(&output, "info")
		if err != nil {
			t.Fatal(err)
		}
		writeHostTurnStage(t.Context(), nil, log, hostworker.TurnStage{
			Surface: "loop", Stage: stage, Traceparent: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		})
		var got map[string]any
		if err := json.Unmarshal(output.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got["traceId"] != "4bf92f3577b34da6a3ce929d0e0e4736" || got["stage"] != stage || got["event"] != "turn_stage" {
			t.Fatalf("stage did not carry its trace: %v", got)
		}
	}
}

func TestWrappedProcessStartsOnlyAfterTheCLIReportsItself(t *testing.T) {
	var started, output int
	cfg := processhost.Config{}
	observeCLIProcess(&cfg, ports.Process{
		Lifecycle: &ports.TurnLifecycle{
			Started:     func() { started++ },
			FirstOutput: func() { output++ },
		},
		OutputClass: func(line []byte) (bool, bool) {
			return bytes.Equal(line, []byte("init")) || bytes.Equal(line, []byte("answer")), bytes.Equal(line, []byte("answer"))
		},
	}, true)
	if cfg.Started != nil || !cfg.StdoutLine([]byte("launcher refused")) || started != 0 || output != 0 {
		t.Fatal("a launcher refusal produced a CLI stage")
	}
	if !cfg.StdoutLine([]byte("init")) || started != 1 || output != 0 {
		t.Fatal("the provider handshake did not prove start, or it counted as output")
	}
	if cfg.StdoutLine([]byte("answer")) || started != 1 || output != 1 {
		t.Fatal("the answer did not finish observation at the first output")
	}
}
