package hostworker

import (
	"bytes"
	"encoding/json"
	"image"
	"image/jpeg"
	"slices"
	"testing"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
)

func TestLoopNativeImagePublishesTheActiveProviderArtifactWithoutSendingHistory(t *testing.T) {
	t.Parallel()
	f := newLoopFixture(t, "", 0, nil)
	args := loopArgs("s1", "c1", 1, "image")
	args.Input.SourceMessageID, args.Input.SourceRevision = "message-1", 1
	args.Input.ImagePrompt = "Draw a small blue dot"
	args.Input.CatchUp, args.Input.Bootstrap = "earlier private messages", "private context"
	args.Manifest.GenerateImages = true
	args.Manifest = freezeManifest(args.Manifest)
	f.send(t, args)
	eventually(t, "image turn delivered", func() bool { return f.status("c1") == loopv1.StatusDelivered })
	srv := f.launcher.last()
	if got := srv.input("c1"); got.Text != args.Input.ImagePrompt || got.ImagePrompt != args.Input.ImagePrompt || len(got.Images) != 0 {
		t.Fatal("the image provider received more than the authorized request")
	}
	var data bytes.Buffer
	if err := jpeg.Encode(&data, image.NewRGBA(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	srv.events <- ports.AgentEvent{Kind: ports.AgentImageCompleted, ThreadID: "thread-1", TurnID: "another-turn", Image: []byte("wrong")}
	srv.events <- ports.AgentEvent{Kind: ports.AgentImageCompleted, ThreadID: "thread-1", TurnID: "turn-1", Image: data.Bytes()}
	srv.finish("thread-1", "The model can claim any text here.")
	eventually(t, "image turn finished", func() bool { return f.status("c1") == loopv1.StatusDone })
	acts := f.link.all()
	if len(acts) != 1 || !acts[0].IsGeneratedImageFinal() || !slices.Equal(acts[0].CommandIDs, []string{"c1"}) {
		t.Fatalf("the image did not reach the protected final action: %+v", acts)
	}
	var out loopv1.PublishGeneratedImageArgs
	if json.Unmarshal(acts[0].Arguments, &out) != nil || !bytes.Equal(out.JPEG, data.Bytes()) {
		t.Fatal("the final action did not carry the matching provider artifact")
	}
}
