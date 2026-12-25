package hostworker_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/media"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

type workAVReader func(io.Reader, string, int64, int64, int64) attachment.AVPreview

func (fn workAVReader) ReadAV(_ context.Context, r io.Reader, mime string, size, images, text int64) attachment.AVPreview {
	return fn(r, mime, size, images, text)
}

type workAVCaller struct {
	ports.WorkParticipantCaller
	read func(ports.WorkParticipantBinding, ports.WorkParticipantCall) ports.WorkParticipantResponse
}

func (c workAVCaller) ParticipantCall(_ context.Context, binding ports.WorkParticipantBinding, call ports.WorkParticipantCall) (ports.WorkParticipantResponse, error) {
	return c.read(binding, call), nil
}

func TestWorkReadAttachmentMediaRequiresCurrentSourceAfterProcessing(t *testing.T) {
	const source = "stored media fixture"
	for _, status := range []string{"applied", "refused"} {
		t.Run(status, func(t *testing.T) {
			store := &dirStore{dir: t.TempDir()}
			meta, err := store.Put(t.Context(), wfFile1, strings.NewReader(source), int64(len(source)))
			if err != nil {
				t.Fatal(err)
			}
			transfer, err := hostworker.NewWorkFileTransfer(store, &scriptedClient{}, hostworker.WorkFileRetry{})
			if err != nil {
				t.Fatal(err)
			}
			reads := 0
			transfer.SetAttachmentReader(workAVReader(func(r io.Reader, mime string, size, images, text int64) attachment.AVPreview {
				reads++
				data, err := io.ReadAll(r)
				if err != nil || string(data) != source || mime != media.MIMEMP4 || size != meta.Size || images < 1 || text != 2048 {
					t.Fatalf("unexpected stored input and bounds: %q, %q, %d, %d, %d, %v", data, mime, size, images, text, err)
				}
				return attachment.AVPreview{Status: attachment.StatusPartial, Text: "speech transcript", JPEG: []byte("frame bytes"), Reason: "bounded samples"}
			}))
			raw, _ := json.Marshal(map[string]any{"Attachments": []map[string]any{{
				"ID": wfFile1, "MessageID": "owner-message", "Name": "video.mp4", "ContentType": media.MIMEMP4,
				"Bytes": meta.Size, "SHA256": meta.SHA256, "State": "delivered",
			}}})
			rechecks := 0
			caller := workAVCaller{read: func(binding ports.WorkParticipantBinding, call ports.WorkParticipantCall) ports.WorkParticipantResponse {
				rechecks++
				var arg workskillv1.ReadArgs
				if json.Unmarshal(call.Args, &arg) != nil || arg.SourceID != wfFile1 || call.RequestID == "prior-request" ||
					arg.RequestID != call.RequestID || binding.Ref.ExecutionRequestID != "authorized-execution" || reads != 1 {
					t.Fatalf("wrong post-I/O source/admission: %+v %+v", binding, call)
				}
				return ports.WorkParticipantResponse{Status: status, Data: raw}
			}}
			w := hostworker.NewWorkTurnFiles(transfer, caller, nil)
			env := ports.Envelope{AttemptID: "host-attempt", Fence: 1, HostGeneration: 1}
			env.Payload.WorkAttempt = &workskillv1.AttemptRef{WorkID: "work", ExecutionRequestID: "authorized-execution"}
			args, _ := json.Marshal(workskillv1.ReadArgs{RequestID: "prior-request", Operation: "read_attachment", SourceID: wfFile1, MaxBytes: 2048})
			got := w.ReadBytes(t.Context(), env, ports.WorkParticipantCall{
				RequestID: "prior-request", Operation: workskillv1.OperationRead, Args: args,
			}, ports.WorkParticipantResponse{Status: "applied", Data: raw})
			if reads != 1 || rechecks != 1 {
				t.Fatalf("read count %d, recheck count %d", reads, rechecks)
			}
			if status == "applied" {
				if got.Status != "applied" || got.Image == nil || got.Image.MIME != media.MIMEJPEG ||
					string(got.Image.Data) != "frame bytes" || !strings.Contains(string(got.Data), "speech transcript") {
					t.Fatalf("missing authorized result: %+v", got)
				}
			} else if got.Status != "refused" || got.Code != "file_source_changed" || got.Image != nil || len(got.Data) != 0 {
				t.Fatalf("revoked source returned content: %+v", got)
			}
		})
	}
}
