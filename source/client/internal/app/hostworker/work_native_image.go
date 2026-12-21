package hostworker

import (
	"context"
	"sync"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

type nativeImageUsage struct {
	mu    sync.Mutex
	usage *orch.Usage
}

func (u *nativeImageUsage) add(usage *orch.Usage) {
	if usage == nil {
		// A provider can return an image without reporting token counts.
		usage = &orch.Usage{Scope: orch.UsageTurnDelta}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.usage == nil {
		clone := *usage
		clone.IncludesImageGeneration = true
		u.usage = &clone
		return
	}
	mergeImageUsage(u.usage, usage)
}

func (u *nativeImageUsage) merge(result *ports.TurnResult) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.usage == nil {
		return
	}
	if result.Usage == nil {
		usage := *u.usage
		usage.Complete = false
		result.Usage = &usage
		return
	}
	mergeImageUsage(result.Usage, u.usage)
}

func mergeImageUsage(to, extra *orch.Usage) {
	to.IncludesImageGeneration = true
	to.InputTokens += extra.InputTokens
	to.CachedTokens += extra.CachedTokens
	to.OutputTokens += extra.OutputTokens
	to.Complete = to.Complete && extra.Complete
}

func (w *Worker) workNativeImage(ctx, runCtx context.Context, exec ports.NativeImageExecutor, turn ports.Turn,
	env ports.Envelope, turnDir string, call ports.WorkRoleToolCall, usage *nativeImageUsage,
) (ports.WorkParticipantResponse, error) {
	if turnDir == "" || env.Executor == "codex" && (turn.ProviderAPIKey != "" || turn.LoginBind != "") {
		return workImageUnavailable("The selected provider route cannot generate a native image."), nil
	}
	ctx, cancel := context.WithTimeout(ctx, workskillv1.ToolRunTimeout)
	stop := context.AfterFunc(runCtx, cancel)
	defer stop()
	defer cancel()
	call.NativeImageStage = workskillv1.NativeImageReserve
	grant, err := w.callWorkRoleTool(ctx, env, turnDir, call)
	if err != nil || !grant.NativeImageGranted {
		return grant, err
	}
	result, err := exec.GenerateNativeImage(ctx, turn, call.Arguments["prompt"])
	usage.add(result.Usage)
	if err != nil || !attachment.ValidGeneratedJPEG(result.GeneratedImage, attachment.GeneratedImageLimit) {
		return workImageUnavailable("The selected provider did not return a usable image."), nil
	}
	call.NativeImageStage, call.GeneratedImage = workskillv1.NativeImageComplete, result.GeneratedImage
	out, err := w.callWorkRoleTool(ctx, env, turnDir, call)
	if err == nil || ctx.Err() != nil {
		return out, err
	}
	// The prior reply may have been lost. The core compares the existing file with the same provider bytes.
	return w.callWorkRoleTool(ctx, env, turnDir, call)
}

func workImageUnavailable(message string) ports.WorkParticipantResponse {
	return ports.WorkParticipantResponse{
		Status: string(workskillv1.StatusRefused), Effect: string(workskillv1.EffectNone),
		Code: workskillv1.CodeToolUnavailable, Message: message,
	}
}
