package worksqlite_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/attachmentmedia"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/media"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

func TestWorkInboxDescribesOnlyTheAuthorizedRecording(t *testing.T) {
	ffmpeg, sample := os.Getenv("ATTACHMENT_TEST_FFMPEG"), os.Getenv("ATTACHMENT_TEST_SPEECH")
	if ffmpeg == "" || sample == "" {
		t.Skip("local FFmpeg and a generated speech fixture are required")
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
	transfer.SetAttachmentReader(attachmentmedia.New(attachmentmedia.Config{FFmpeg: ffmpeg}))
	worker := hostworker.NewWorkTurnFiles(transfer, e2eCaller{skills: r.skills}, slog.New(slog.DiscardHandler))
	read := func(id string) ports.WorkParticipantResponse {
		return worker.ReadBytes(t.Context(), env,
			ports.WorkParticipantCall{Operation: workskillv1.OperationRead, Args: readCall(t, id)}, e2eRead(t, r, env, id))
	}
	if got := read(e2eFileA); got.Status != "applied" ||
		!strings.Contains(string(got.Data), "transcribe_audio") {
		t.Fatalf("the Work attempt did not receive the audio description: status=%q code=%q message=%q data=%s", got.Status, got.Code, got.Message, got.Data)
	}
	if got := read(e2eFileB); got.Status != "refused" || strings.Contains(string(got.Data), "transcribe_audio") {
		t.Fatalf("the Work attempt saw a recording on another item: %+v", got)
	}
}

type localRecording struct{ calls int }

func (r *localRecording) Voice(_ context.Context, data []byte, _ string, _ float64, _ func(float64)) (hostworker.VoiceText, error) {
	r.calls++
	return hostworker.VoiceText{Text: "private words " + string(data), Language: "en", Model: "local", ProcessedMs: 4000}, nil
}

func TestWorkInboxTranscribesOnlyItsOwnRecordingAndKeepsTextLocal(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	facts := r.facts(e2eFileA, "voice.wav", media.MIMEWAV, []byte("sound"))
	facts.VoiceOwn, facts.VoiceDurationMs = true, 4000
	r.accept("t1", "item-t1", "My recording", facts)
	r.accept("t2", "item-t2", "Another recording", r.facts(e2eFileB, "other.wav", media.MIMEWAV, []byte("other")))
	if _, _, err := r.inbox().Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, env := r.turnFiles(r.start("a1"))
	asr := &localRecording{}
	transfer := r.transfer()
	transfer.SetTranscripts(r.store, asr)
	caller := e2eCaller{skills: r.skills}
	worker := hostworker.NewWorkTurnFiles(transfer, caller, nil)
	read := func(id, request string) ports.WorkParticipantResponse {
		args, _ := json.Marshal(workskillv1.ReadArgs{RequestID: request, Operation: "transcribe_audio", SourceID: id})
		call := ports.WorkParticipantCall{RequestID: request, Operation: workskillv1.OperationRead, Args: args}
		resp, err := caller.ParticipantCall(t.Context(), e2eAttemptBinding(env), call)
		if err != nil || strings.Contains(string(resp.Data), "private words") {
			t.Fatalf("receipt contained speech or failed: %v", err)
		}
		return worker.ReadBytes(t.Context(), env, call, resp)
	}
	for _, req := range []string{"voice-1", "voice-2"} {
		response := read(e2eFileA, req)
		if response.Status != "applied" || !strings.Contains(string(response.Data), "private words sound") || !strings.Contains(string(response.Data), "VoiceOwn") || asr.calls != 1 {
			t.Fatalf("local transcript: %+v, %s", response, response.Data)
		}
	}
	if response := read(e2eFileB, "denied"); response.Status != "refused" || asr.calls != 1 {
		t.Fatal("file outside the participant's layer was recognised")
	}
}

func TestFileTranscriptHasOnlyOneWriter(t *testing.T) {
	r := newE2ERig(t, 50<<20)
	defer r.close()
	r.accept("t1", "item-t1", "My recording", r.facts(e2eFileA, "voice.wav", media.MIMEWAV, []byte("sound")))
	if _, _, err := r.inbox().Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	call := func(finish *workv1.FileTranscript) (workv1.FileTranscript, error) {
		return r.store.FileTranscript(t.Context(), e2eWork, e2eFileA, finish)
	}
	first, err := call(nil)
	if err != nil || first.Lease == "" {
		t.Fatalf("first read: %+v %v", first, err)
	}
	if second, err := call(nil); err != nil || second.Lease != "" || second.State != "working" {
		t.Fatalf("second reader: %+v %v", second, err)
	}
	if _, err := call(&workv1.FileTranscript{Lease: "wrong", Text: "wrong"}); err == nil {
		t.Fatal("a reader without the lease replaced the text")
	}
	finish := workv1.FileTranscript{Lease: first.Lease, Text: "ready", Language: "en", Model: "small", ProcessedMs: 3600}
	if _, err := call(&finish); err != nil {
		t.Fatal(err)
	}
	finish.Text = "stale"
	if _, err := call(&finish); err == nil {
		t.Fatal("a spent lease replaced the answer")
	}
	if got, err := call(nil); err != nil || got.State != "done" || got.Text != "ready" || got.ProcessedMs != 3600 || got.Lease != "" {
		t.Fatalf("committed text: %+v %v", got, err)
	}
}
