package hostworker

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"slices"
	"testing"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

func TestUnmeteredImageKeepsTextCountsButPreventsTextPricing(t *testing.T) {
	var usage nativeImageUsage
	usage.add(nil)
	result := ports.TurnResult{Usage: &orch.Usage{InputTokens: 10, OutputTokens: 20, Complete: true}}
	usage.merge(&result)
	if result.Usage.Complete || !result.Usage.IncludesImageGeneration || result.Usage.InputTokens != 10 || result.Usage.OutputTokens != 20 {
		t.Fatalf("unmetered image was counted as a text turn: %+v", result.Usage)
	}
}

type nativeImageTestExecutor func(context.Context, ports.Turn, string) (ports.TurnResult, error)

func (f nativeImageTestExecutor) GenerateNativeImage(ctx context.Context, turn ports.Turn, prompt string) (ports.TurnResult, error) {
	return f(ctx, turn, prompt)
}

type nativeImageTestCaller struct {
	turnToolCaller
	stages []string
	jpeg   []byte
	allow  bool
}

func (c *nativeImageTestCaller) RoleToolCallInTurn(_ context.Context, _ ports.WorkParticipantBinding, call ports.WorkRoleToolCall, _ string) (ports.WorkParticipantResponse, error) {
	c.stages = append(c.stages, call.NativeImageStage)
	if call.NativeImageStage == workskillv1.NativeImageComplete {
		c.jpeg = call.GeneratedImage
	}
	return ports.WorkParticipantResponse{
		Status: string(workskillv1.StatusApplied), NativeImageGranted: c.allow && call.NativeImageStage == workskillv1.NativeImageReserve,
	}, nil
}

func TestWorkNativeImageUsesOnlyTheReservedPromptAndSelectedKey(t *testing.T) {
	t.Parallel()
	const prompt = "Draw a small blue dot"
	const selectedKey = "fixture-selected-key"
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	for _, allow := range []bool{false, true} {
		caller := &nativeImageTestCaller{allow: allow}
		w := &Worker{cfg: Config{WorkParticipantCaller: caller, WorkCore: func() WorkCoreState {
			return WorkCoreState{Enabled: true, Live: true, ToolTurnDir: true, NativeImageGeneration: true}
		}}}
		env := ports.Envelope{AttemptID: "attempt", Fence: 1, Executor: "gemini", Payload: ports.Payload{
			UserPrompt: "private Work history", WorkAttempt: &workskillv1.AttemptRef{WorkID: "work", ExecutionRequestID: "execution"},
		}}
		turn := ports.Turn{Principal: "work-principal", ProviderAPIKey: selectedKey, Model: "gemini-4-neon"}
		gen := nativeImageTestExecutor(func(_ context.Context, got ports.Turn, input string) (ports.TurnResult, error) {
			if !allow || !slices.Equal(caller.stages, []string{workskillv1.NativeImageReserve}) || input != prompt ||
				got.Principal != turn.Principal || got.ProviderAPIKey != selectedKey || got.Model != turn.Model || got.UserPrompt != "" {
				t.Fatal("provider call did not keep the exact Work reservation and runtime authority")
			}
			return ports.TurnResult{GeneratedImage: encoded.Bytes(), Usage: &orch.Usage{InputTokens: 7, OutputTokens: 3, Complete: true}}, nil
		})
		var usage nativeImageUsage
		out, err := w.workNativeImage(t.Context(), t.Context(), gen, turn, env, "/work", ports.WorkRoleToolCall{
			Name: workskillv1.GenerateImageTool, Arguments: map[string]string{"prompt": prompt},
		}, &usage)
		if err != nil || out.NativeImageGranted {
			t.Fatalf("the reservation escaped to the role tool response: %+v %v", out, err)
		}
		if !allow {
			if !slices.Equal(caller.stages, []string{workskillv1.NativeImageReserve}) || len(caller.jpeg) != 0 {
				t.Fatal("an unreserved Work image reached completion")
			}
			continue
		}
		result := ports.TurnResult{Usage: &orch.Usage{InputTokens: 10, OutputTokens: 10, Complete: true}}
		usage.merge(&result)
		if !slices.Equal(caller.stages, []string{workskillv1.NativeImageReserve, workskillv1.NativeImageComplete}) ||
			!bytes.Equal(caller.jpeg, encoded.Bytes()) || result.Usage.InputTokens != 17 || result.Usage.OutputTokens != 13 || !result.Usage.IncludesImageGeneration || !result.Usage.Complete {
			t.Fatal("the native image and its usage did not reach the enclosing Work attempt")
		}
	}
}
