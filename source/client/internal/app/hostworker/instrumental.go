package hostworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	task "github.com/shanja-glinka/agent-threads/services/main/internal/domain/instrumental"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
)

func (w *Worker) handleInstrumental(ctx context.Context, a *attempt) {
	env := a.env
	if w.cfg.Instrumental == nil || !w.cfg.Instrumental.RuntimeSupported(ctx, env.Executor) {
		_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: "task_runtime_unsupported"}) // send logs journal failures; no model execution follows
		return
	}
	if env.Permit.AttemptID != env.AttemptID || len(env.SpecDigest) == 0 || !bytes.Equal(env.Permit.SpecDigest, env.SpecDigest) {
		_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: "permit_mismatch"}) // send logs journal failures; no model execution follows
		return
	}
	if _, err := w.link.Heartbeat(ctx, env.AttemptID, env.Fence); err != nil {
		return
	}
	if err := w.cfg.Journal.Dispatch(ctx, env.AttemptID, env.Fence); err != nil {
		w.log.ErrorContext(ctx, "task dispatch marker failed", slog.Any("error", err))
		return
	}
	if err := w.link.Dispatching(ctx, env.AttemptID, env.Fence); err != nil {
		if !errors.Is(err, orch.ErrStaleFence) {
			_ = a.send(ctx, orch.ReceiptNoSend, failure{Code: "dispatching_ack_lost"}) // send logs journal failures; no model execution follows
		}
		return
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if env.Limits.TimeoutMS > 0 {
		var stop context.CancelFunc
		runCtx, stop = context.WithTimeout(runCtx, time.Duration(env.Limits.TimeoutMS)*time.Millisecond)
		defer stop()
	}
	stopBeat := make(chan struct{})
	beatDone := make(chan struct{})
	go func() { defer close(beatDone); w.heartbeat(runCtx, env, cancel, stopBeat) }()
	var result ports.TurnResult
	var err error
	if model, ok := w.cfg.Instrumental.(taskModelExecutor); ok {
		result, err = model.ExecuteInstrumentalModel(runCtx, env, w.taskModel(env))
	} else {
		result, err = w.cfg.Instrumental.ExecuteInstrumental(runCtx, env)
	}
	close(stopBeat)
	<-beatDone
	if result.Usage != nil {
		// The task's model call was sent under this attempt's own permit: its
		// measured usage settles whatever the tool outcome is. Do not publish
		// a terminal outcome or seal a wait without its durable usage receipt.
		if err := a.send(ctx, orch.ReceiptUsage, result.Usage); err != nil {
			return
		}
	}
	if err == nil && result.Continuation == "waiting_children" {
		var stop task.StopProof
		waitJournal, ok := w.cfg.Journal.(ports.TaskWaitJournal)
		if !ok || json.Unmarshal(result.Output, &stop) != nil || waitJournal.SealTaskWait(ctx, env.AttemptID, env.Fence, stop) != nil {
			w.log.ErrorContext(ctx, "task wait journal seal failed")
			return
		}
		return
	}
	switch {
	case errors.Is(context.Cause(runCtx), orch.ErrStaleFence):
		return
	case errors.Is(err, task.ErrNotStarted), errors.Is(err, ports.ErrNotStarted):
		if err := a.send(ctx, orch.ReceiptNoSend, failure{Code: "task_not_started"}); err != nil {
			return
		}
	case err != nil:
		if err := a.send(ctx, orch.ReceiptError, failure{Code: "dispatch_interrupted"}); err != nil {
			return
		}
	default:
		result.NativeHandle = ""
		if err := a.send(ctx, orch.ReceiptResult, result); err != nil {
			return
		}
	}
}

// taskModelExecutor is the optional model path of an instrumental executor
// (taskexecution.HostExecutor). Without it a model-dispatching task is refused
// unsent by the executor itself.
type taskModelExecutor interface {
	ExecuteInstrumentalModel(context.Context, ports.Envelope, func(context.Context, string) (ports.TurnResult, error)) (ports.TurnResult, error)
}

// taskModelSystemPrompt frames the single admitted model call of a task.
const taskModelSystemPrompt = "You assist an instrumental task. Answer the JSON intent and input with JSON for the task tool."

// taskModel performs the task's one model call with the attempt's selected
// executor. Only a credential-free principal is used: a cli_login principal
// would need its login folder, and hosted subscriptions are not verified
// for task model calls (PC-Q06), so such a call is refused before start.
func (w *Worker) taskModel(env ports.Envelope) func(context.Context, string) (ports.TurnResult, error) {
	return func(ctx context.Context, prompt string) (ports.TurnResult, error) {
		p, accepted := w.principal(env.PrincipalID)
		exec, ok := w.cfg.Executors[env.Executor]
		caps, probed := w.capsOf(env.Executor)
		if !accepted || !ok || !probed || p.AuthMode != "fake" || env.SelectedRoute == nil || env.SelectedRoute.AuthKind != p.AuthMode {
			return ports.TurnResult{}, ports.ErrNotStarted
		}
		if current, err := exec.Probe(ctx); err != nil || current.BinaryDigest != caps.BinaryDigest || current.Blocked != "" {
			return ports.TurnResult{}, ports.ErrNotStarted
		}
		root := filepath.Join(w.cfg.StateRoot, "task-model", filepath.Base(env.AttemptID))
		defer os.RemoveAll(root) //nolint:errcheck // best-effort cleanup of a one-call workdir
		work, home := filepath.Join(root, "work"), filepath.Join(root, "home")
		for _, dir := range []string{work, home} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				return ports.TurnResult{}, errors.Join(ports.ErrNotStarted, err)
			}
		}
		turn := ports.Turn{
			Mode: ports.TurnStart, SystemPrompt: taskModelSystemPrompt, UserPrompt: prompt, Model: env.Model, Effort: orchv1.ClampEffort(env.Effort),
			Workdir: work, Home: home, Env: append(append([]string{}, w.cfg.Env...), "HOME="+home),
			MaxOutputBytes: env.Limits.MaxOutputBytes, MaxRSSMB: env.Limits.MaxRSSMB,
			ToolDenyPaths: w.denyPaths(),
		}
		events := make(chan ports.TurnEvent, 16)
		drained := make(chan struct{})
		go func() {
			defer close(drained)
			for ev := range events {
				_ = ev // Progress of a task model call is not published.
			}
		}()
		result, err := exec.Run(ctx, turn, events)
		close(events)
		<-drained
		return result, err
	}
}
