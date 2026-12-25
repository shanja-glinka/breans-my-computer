package workruntime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	workImageLimit   = attachment.GeneratedImageLimit
	workImageTimeout = 85 * time.Second
)

// WithImages enables the native Work image tool with a generator held by the trusted Work core.
func (uc *RoleToolCalls) WithImages(images ports.ImageGenerator) *RoleToolCalls {
	uc.images = images
	return uc
}

func (uc *RoleToolCalls) generateWorkImage(ctx context.Context, state work.State, binding workskillv1.Binding, at attemptRole, call workskillv1.ToolCall) (workskillv1.ToolResponse, error) {
	var out workskillv1.ToolResponse
	reader, ok := uc.store.(workstate.SkillSessionReader)
	native := call.NativeImageStage != ""
	complete := call.NativeImageStage == workskillv1.NativeImageComplete
	if native && !complete && call.NativeImageStage != workskillv1.NativeImageReserve {
		return refuseTool(out, workskillv1.CodeToolArguments, "unknown native image action"), nil
	}
	if !ok || !native && uc.images == nil {
		return refuseTool(out, workskillv1.CodeToolUnavailable, "this Work has no image provider configured"), nil
	}
	prompt := strings.TrimSpace(call.Arguments["prompt"])
	if len(call.Arguments) != 1 || prompt == "" || len(prompt) > workskillv1.MaxToolArgumentValueBytes {
		return refuseTool(out, workskillv1.CodeToolArguments, "copy the owner's complete image request into prompt"), nil
	}
	source, found := scopedWorkImageSource(state, at, prompt)
	if !found || !uc.workImageAudience(ctx, state.Work.ID, native) {
		return refuseTool(out, workskillv1.CodeToolRefused, "image generation requires the owner's exact request in an authorized Work conversation. If the wording is not recognized, ask in their language for a new message beginning with /image followed by the description."), nil
	}
	area := toolTurnArea(ctx, uc.folders, state.Work.ID, uc.home, call.TurnDir)
	root, err := openWorkImageRoot(area)
	if err != nil {
		return refuseTool(out, workskillv1.CodeToolUnavailable, "this Work turn has no writable file area for returning an image"), nil
	}
	defer root.Close() //nolint:errcheck // pinned directory handle
	key := fmt.Sprintf("work-image:%s", source.ID)
	intent := binding.Ref.ExecutionRequestID + "\x00" + prompt
	if native {
		intent = fmt.Sprintf("native\x00%s\x00%s\x00%d", intent, binding.HostFence, source.Seq)
	}
	fingerprint := sha256.Sum256([]byte(intent))
	digest := hex.EncodeToString(fingerprint[:])
	name := "generated-" + digest[:24] + ".jpg"
	if complete {
		receipts, ok := uc.store.(interface {
			Receipt(context.Context, string, string) (workstate.Receipt, bool, error)
		})
		if !ok {
			return refuseTool(out, workskillv1.CodeToolUnavailable, "this Work cannot verify the image reservation"), nil
		}
		receipt, exists, err := receipts.Receipt(ctx, state.Work.ID, key)
		if err != nil {
			return out, err
		}
		if !exists || !receipt.Applied || receipt.Fingerprint != digest {
			return refuseTool(out, workskillv1.CodeToolRefused, "this Work attempt did not reserve the image request"), nil
		}
	} else {
		if refusal, err := uc.reserveWorkImage(ctx, state, binding, at, source, prompt, key, digest); err != nil || refusal.Status != "" {
			return refusal, err
		}
		if native {
			out.Status, out.Effect, out.NativeImageGranted = workskillv1.StatusApplied, workskillv1.EffectNone, true
			return out, nil
		}
	}
	data := call.GeneratedImage
	if !native {
		generationCtx, cancel := context.WithTimeout(ctx, workImageTimeout)
		data, err = uc.images.Generate(generationCtx, prompt, workImageLimit)
		cancel()
	}
	if err != nil || !attachment.ValidGeneratedJPEG(data, workImageLimit) {
		return refuseTool(out, workskillv1.CodeToolUnavailable, "the image provider did not return a usable image"), nil
	}
	now, session, err := reader.ReadSkillSession(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID)
	if err != nil {
		return out, err
	}
	meta, err := decodeSkillMetadata(session.Data)
	if err != nil {
		return out, err
	}
	attempt, _, validationErr := validateNativeAttempt(now, binding, false)
	current, found := scopedWorkImageSource(now, at, prompt)
	if meta.Binding != binding || !meta.Native || meta.Closed || validationErr != nil || !meta.matchesProject(now, attempt.ItemID) ||
		now.ProjectNoticeAttempt(attempt.ExecutionRequestID) || !found || current.ID != source.ID || current.Seq != source.Seq ||
		current.Text != source.Text || !uc.workImageAudience(ctx, now.Work.ID, native) {
		return refuseTool(out, workskillv1.CodeToolRefused, "the request or audience changed before the image was returned"), nil
	}
	if err := writeWorkImage(root, name, data); err != nil {
		if native && errors.Is(err, os.ErrExist) && sameWorkImage(root, name, data) {
			return workImagePrepared(out, name), nil
		}
		return refuseTool(out, workskillv1.CodeToolUnavailable, "the computer could not stage the generated image"), nil
	}
	if err := uc.tools.RecordToolCall(ctx, binding.Ref.WorkID, binding.Ref.ExecutionRequestID, at.Role,
		workskillv1.GenerateImageTool, workskillv1.GenerateImageTool, toolOutcomeOK, uc.clock.Now().UnixMilli()); err != nil {
		return out, err
	}
	return workImagePrepared(out, name), nil
}

func (uc *RoleToolCalls) workImageAudience(ctx context.Context, id string, native bool) bool {
	if !native {
		return uc.ownerAudience(ctx, id, true)
	}
	if uc.audience == nil {
		return false
	}
	audiences, err := uc.audience.ExchangeAudience(ctx, id)
	if err != nil || len(audiences) != 1 || audiences[0].WorkID != id {
		return false
	}
	a := audiences[0]
	// work_not_personal confirms that Core found this owner's Work on this host and Messenger read its shared conversation.
	// The output goes to that same Work through its usual file grant, without the cross-Work release this outcome forbids.
	return a.Outcome == workbridgev1.ExchangeAudienceNotPersonal || a.Outcome == workbridgev1.ExchangeAudienceAllowed && a.Version > 0
}

func sameWorkImage(root *os.Root, name string, data []byte) bool {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(data)) {
		return false
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer file.Close() //nolint:errcheck // read-only descriptor
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	previous, err := io.ReadAll(io.LimitReader(file, int64(len(data))+1))
	return err == nil && bytes.Equal(previous, data)
}

func (uc *RoleToolCalls) reserveWorkImage(ctx context.Context, state work.State, binding workskillv1.Binding, at attemptRole, source work.Message, prompt, key, digest string) (workskillv1.ToolResponse, error) {
	var out workskillv1.ToolResponse
	receipt, _, err := uc.store.Apply(ctx, state.Work.ID, key, digest, func(now work.State) (work.State, []work.Event, []work.Outgoing, error) {
		current, found := scopedWorkImageSource(now, at, prompt)
		if !found || current.ID != source.ID || current.Seq != source.Seq || current.Text != source.Text {
			return now, nil, nil, work.ErrForbidden
		}
		_, _, err := validateNativeAttempt(now, binding, false)
		return now, nil, nil, err
	})
	switch {
	case errors.Is(err, workstate.ErrFingerprintMismatch):
		return refuseTool(out, workskillv1.CodeToolRefused, "this owner's message already authorized an image generation"), nil
	case errors.Is(err, work.ErrForbidden), errors.Is(err, work.ErrInvalidTransition), errors.Is(err, work.ErrNotFound):
		return refuseTool(out, workskillv1.CodeToolRefused, "this Work request changed before generation"), nil
	case err != nil:
		return out, err
	case receipt.Replayed:
		return refuseTool(out, workskillv1.CodeToolUnavailable, "image generation already started for this request; use its file only if the first call confirmed it"), nil
	default:
		return out, nil
	}
}

func scopedWorkImageSource(state work.State, at attemptRole, prompt string) (work.Message, bool) {
	source, found := ownerAssignmentSource(state, at.ItemID)
	return source, found && state.Work.FilesOut && state.Work.RepresentativeID == at.ParticipantID &&
		source.ItemID == at.ItemID && source.AuthorID == state.Work.OwnerID && attachment.MatchesImageRequest(source.Text, prompt)
}

func workImagePrepared(out workskillv1.ToolResponse, name string) workskillv1.ToolResponse {
	out.Status, out.Effect = workskillv1.StatusApplied, workskillv1.EffectNone
	out.Data = workskillv1.ToolOutcome{Output: "Image generated. Attach " + name + " using the files field when you prepare your reply."}.Encode()
	return out
}

func openWorkImageRoot(area string) (*os.Root, error) {
	if area == "" {
		return nil, errors.New("work image directory unavailable")
	}
	info, err := os.Lstat(area)
	if err != nil || !info.IsDir() || !privateToThisUser(info) {
		return nil, errors.New("work image directory unavailable")
	}
	root, err := os.OpenRoot(area)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		_ = root.Close()
		return nil, errors.New("work image directory changed")
	}
	return root, nil
}

func writeWorkImage(root *os.Root, name string, data []byte) error {
	id := newReceiptID()
	if id == "" {
		return errors.New("could not create Work image staging name")
	}
	temp := ".image-stage-" + id
	f, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer root.Remove(temp) //nolint:errcheck // remove the staging name whether publication succeeded or failed
	_, writeErr := f.Write(data)
	err = errors.Join(writeErr, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	return root.Link(temp, name)
}
