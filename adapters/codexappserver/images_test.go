package codexappserver

import (
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestGeneratedImageEventUsesThePinnedArtifactAndOnlyDeliversOnce(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	path := filepath.Join(home, "generated_images", "thread-1", "call-1.png")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, image.NewRGBA(image.Rect(0, 0, 3, 5))); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{handle: func(f *fakeSession, req wireLine) {
		switch req.Method {
		case "initialize":
			f.respond(req.ID, json.RawMessage("{}"))
		case "account/read":
			if string(req.Params) != `{"refreshToken":false}` {
				t.Errorf("unexpected account parameters: %s", req.Params)
			}
			f.respond(req.ID, json.RawMessage(`{"account":{"type":"chatgpt","planType":"plus"}}`))
		case "thread/start":
			var start threadStartParams
			if json.Unmarshal(req.Params, &start) != nil || start.Config["features.image_generation"] != true ||
				string(start.Environments) != "[]" || len(start.DynamicTools) != 0 {
				t.Errorf("image thread exposed unintended capabilities: %s", req.Params)
			}
			f.respond(req.ID, json.RawMessage(j("{'thread':{'id':'thread-1'}}")))
		}
	}}
	l, err := NewLauncher(Config{Sessions: runner})
	if err != nil {
		t.Fatal(err)
	}
	s, err := l.Launch(t.Context(), ports.AgentServerSpec{Bin: "codex", Env: []string{"CODEX_HOME=" + home}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // the fake has no close failure
	if _, err := s.StartThread(t.Context(), ports.ThreadSpec{GenerateImages: true}); err != nil {
		t.Fatal(err)
	}
	process := runner.only(t)
	sendImage := func(method, thread, id, location string) {
		t.Helper()
		params, err := json.Marshal(map[string]any{
			"threadId": thread, "turnId": "turn-1",
			"item": map[string]string{"id": id, "type": "imageGeneration", "status": "completed", "savedPath": location},
		})
		if err != nil {
			t.Fatal(err)
		}
		process.emit(`{"method":"` + method + `","params":` + string(params) + `}`)
	}
	sendImage("item/started", "thread-1", "call-1", path)
	sendImage("item/completed", "another-thread", "call-1", path)
	sendImage("item/completed", "thread-1", "wrong-call", path)
	sendImage("item/completed", "thread-1", "call-1", path)
	sendImage("item/completed", "thread-1", "call-1", path)
	process.emit(j("{'method':'turn/completed','params':{'threadId':'thread-1','turn':{'id':'turn-1','status':'completed'}}}"))
	for i, want := range []ports.AgentEventKind{ports.AgentImageCompleted, ports.AgentTurnCompleted} {
		select {
		case event := <-s.Events():
			if event.Kind != want || event.ThreadID != "thread-1" || event.TurnID != "turn-1" {
				t.Fatalf("event %d was %+v, want %s", i, event, want)
			}
			if i == 0 && !attachment.ValidGeneratedJPEG(event.Image, attachment.GeneratedImageLimit) {
				t.Fatal("event did not carry a validated JPEG")
			}
		case <-time.After(time.Second):
			t.Fatalf("no %s event reached the host", want)
		}
	}
}

func TestImageAcceptsPhysicalCodexHomeButNotAnAliasInsideTheArtifactTree(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	physical, err := filepath.EvalSymlinks(parent)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(physical, alias); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(alias, "session")
	const thread, call = "thread-1", "call-1"
	images := filepath.Join(physical, "session", "generated_images")
	saved := filepath.Join(images, thread, call+".png")
	if err := os.MkdirAll(filepath.Dir(saved), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, image.NewRGBA(image.Rect(0, 0, 3, 5))); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	if !attachment.ValidGeneratedJPEG(readGeneratedPNG(home, thread, call, saved), attachment.GeneratedImageLimit) {
		t.Fatal("Codex returned a physical home for a valid artifact")
	}
	if len(readGeneratedPNG(home, thread, call, filepath.Join(alias, "generated_images", thread, call+".png"))) != 0 {
		t.Fatal("accepted a path outside the session home")
	}
	if err := os.Symlink(filepath.Dir(saved), filepath.Join(images, "other")); err != nil {
		t.Fatal(err)
	}
	if len(readGeneratedPNG(home, "other", call, filepath.Join(images, "other", call+".png"))) != 0 {
		t.Fatal("followed a thread directory link within the home")
	}
}

func TestNativeImageRejectsUnavailableCodexAccountBeforeOpeningThread(t *testing.T) {
	t.Parallel()
	for name, account := range map[string]string{
		"API key":    `{"type":"apiKey"}`,
		"Free":       `{"type":"chatgpt","planType":"free"}`,
		"Signed out": "null",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := &fakeRunner{handle: func(f *fakeSession, req wireLine) {
				switch req.Method {
				case "initialize":
					f.respond(req.ID, json.RawMessage("{}"))
				case "account/read":
					f.respond(req.ID, json.RawMessage(`{"account":`+account+`}`))
				case "thread/start", "turn/start":
					t.Errorf("unexpected %s with unavailable account", req.Method)
					f.respond(req.ID, json.RawMessage("{}"))
				}
			}}
			l, err := NewLauncher(Config{Sessions: runner})
			if err != nil {
				t.Fatal(err)
			}
			s, err := l.Launch(t.Context(), ports.AgentServerSpec{Bin: "codex"})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close() //nolint:errcheck // the fake has no close failure
			if _, err := s.StartThread(t.Context(), ports.ThreadSpec{GenerateImages: true}); !errors.Is(err, ports.ErrNativeImageUnavailable) {
				t.Fatalf("thread start error = %v", err)
			}
		})
	}
}
