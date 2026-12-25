package worksqlite_test

import (
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/attachmentmedia"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/media"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

func TestWorkInboxTranscribesTheAuthorizedSyntheticRecording(t *testing.T) {
	ffmpeg, whisper := os.Getenv("ATTACHMENT_TEST_FFMPEG"), os.Getenv("ATTACHMENT_TEST_WHISPER")
	model, sample := os.Getenv("ATTACHMENT_TEST_WHISPER_MODEL"), os.Getenv("ATTACHMENT_TEST_SPEECH")
	if ffmpeg == "" || whisper == "" || model == "" || sample == "" {
		t.Skip("local FFmpeg, whisper.cpp, a model and a generated speech fixture are required")
	}
	data, err := os.ReadFile(sample)
	if err != nil {
		t.Fatal(err)
	}
	r := newE2ERig(t, 50<<20)
	defer r.close()
	r.accept("t1", "item-t1", "Transcribe my recording", r.facts(e2eFileA, "voice.wav", media.MIMEWAV, data))
	r.accept("t2", "item-t2", "Another person's recording", r.facts(e2eFileB, "another.wav", media.MIMEWAV, data))
	if _, _, err := r.inbox().Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, env := r.turnFiles(r.start("a1"))
	transfer := r.transfer()
	transfer.SetAttachmentReader(attachmentmedia.New(attachmentmedia.Config{FFmpeg: ffmpeg, Whisper: whisper, Model: model}))
	worker := hostworker.NewWorkTurnFiles(transfer, e2eCaller{skills: r.skills}, slog.New(slog.DiscardHandler))
	read := func(id string) ports.WorkParticipantResponse {
		return worker.ReadBytes(t.Context(), env,
			ports.WorkParticipantCall{Operation: workskillv1.OperationRead, Args: readCall(t, id)}, e2eRead(t, r, env, id))
	}
	if got := read(e2eFileA); got.Status != "applied" ||
		!strings.Contains(strings.ToLower(string(got.Data)), "the blue bicycle is next to the window") {
		t.Fatalf("the Work attempt did not receive the transcript: status=%q code=%q message=%q data=%s", got.Status, got.Code, got.Message, got.Data)
	}
	if got := read(e2eFileB); got.Status != "refused" || strings.Contains(string(got.Data), "transcript") {
		t.Fatalf("the Work attempt saw a recording on another item: %+v", got)
	}
}
