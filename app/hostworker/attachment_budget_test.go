package hostworker_test

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/hostworker"
)

func TestAttachmentByteBudgetPreservesTextTurnAndNewestFiles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind string
		budget     int64
		fileBytes  int
		count      int
		kept       []int
	}{
		{name: "historical photos exceed platform input", kind: "image", budget: 128 << 10, fileBytes: 2 << 20, count: 3},
		{name: "newest photo fits ahead of older photo", kind: "image", budget: 4000, fileBytes: 2048, count: 2, kept: []int{1}},
		{name: "document exceeds remaining input", kind: "document", budget: 1000, fileBytes: 2048, count: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &link{}
			c := &capturingCLI{}
			c.l, c.digest = l, "x"
			w := hostworker.New(l, hostworker.Config{
				HostID: "h", StateRoot: t.TempDir(), Journal: journal(t), Executors: map[string]ports.CLIExecutor{"codex": c},
				Principals:  []ports.PrincipalInfo{{ID: "h-codex", Provider: "codex", AuthMode: "cli_login", Executors: []string{"codex"}}},
				Credentials: credentials{}, Now: func() time.Time { return time.Unix(0, generation) },
				Fetcher: fetcher{"file": []byte(strings.Repeat("x", tc.fileBytes))},
			}, slog.New(slog.DiscardHandler))
			if err := w.Register(t.Context()); err != nil {
				t.Fatal(err)
			}
			env := envelope()
			env.Authority.Bounds.MaxInputBytes = tc.budget
			env.Payload.UserPrompt = "Answer the human's text; report unavailable attachments honestly."
			for i := range tc.count {
				env.Payload.Attachments = append(env.Payload.Attachments, ports.Attachment{MediaID: string(rune('a' + i)), Name: "file", Kind: tc.kind, MIME: "image/png", MessageID: "message", Status: "full", FetchURL: "file"})
			}
			w.Handle(t.Context(), env)
			if !slices.Contains(l.calls, "spawn") || len(c.prepared) != tc.count {
				t.Fatalf("text turn did not reach CLI: calls=%v prepared=%d", l.calls, len(c.prepared))
			}
			size := int64(len(env.Payload.UserPrompt))
			for i, p := range c.prepared {
				size += int64(len(p.Name) + len(p.Note) + len(p.DocumentText))
				if slices.Contains(tc.kept, i) {
					if p.ImagePath == "" || !strings.Contains(p.Note, "передано полностью") {
						t.Fatalf("newest image %d was not delivered", i)
					}
					size += int64((tc.fileBytes+2)/3) * 4
				} else if p.ImagePath != "" || p.DocumentText != "" || !strings.Contains(p.Note, "не передано: лимит за один ответ (объём входных данных)") {
					t.Fatalf("excluded file %d lacks honest delivery status: %+v", i, p)
				}
				if p.ImagePath != "" {
					if _, err := os.Stat(p.ImagePath); !os.IsNotExist(err) {
						t.Fatal("turn image was not cleaned up")
					}
				}
			}
			if size > tc.budget {
				t.Fatalf("CLI received %d bytes, permit allows %d", size, tc.budget)
			}
		})
	}
}

func TestTextBeyondInputBoundStillRefusesBeforeSpawn(t *testing.T) {
	t.Parallel()
	l := &link{}
	env := envelope()
	env.Authority.Bounds.MaxInputBytes = 1000
	env.Payload.UserPrompt = strings.Repeat("x", 1001)
	w := worker(t, l, &cli{l: l, digest: "x"})
	w.Handle(context.Background(), env)
	if slices.Contains(l.calls, "spawn") || len(l.receipts) != 1 || !strings.Contains(string(l.receipts[0].Body), "input_byte_limit") {
		t.Fatalf("mandatory text limit was not enforced: calls=%v receipts=%v", l.calls, l.receipts)
	}
}
