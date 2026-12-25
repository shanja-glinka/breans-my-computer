//go:build livecodex

package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/models"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/codexcli"
)

// TestLiveCodexConversationOutlivesTheHost runs the real Codex of this computer (go test -tags livecodex): what was said is known after a
// restart of the host without a recap, and an erasure takes the thread away with everything Codex kept of it.
func TestLiveCodexConversationOutlivesTheHost(t *testing.T) {
	root := t.TempDir()
	runner := processRunner{}
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + ownerHome, "LANG=C.UTF-8"}
	probes := map[string]ports.CLIExecutor{"codex": codexcli.New(codexcli.Config{Bin: "codex", Runner: runner, Env: env, OwnLogin: true})}
	const prompt = "Ты ассистент владельца. Люди видят только то, что ты отправишь инструментом say, аргумент text. Отвечай по-русски, одной короткой фразой. Прошлые сообщения не выдумывай."
	const code = "КЕДР-7714"
	type step struct {
		text, bootstrap string
		erased          int64
		since           []loopv1.SinceNote
	}
	run := func(seq int64, in step) (answer string, result loopv1.InputResult, took time.Duration) {
		t.Helper()
		link := &liveLink{}
		var mu sync.Mutex
		report := func(_ context.Context, _ string, u ports.HostCommandUpdate) error {
			mu.Lock()
			defer mu.Unlock()
			return json.Unmarshal(u.Result, &result)
		}
		loops, err := newAssistantLoops(true, "codex", "", probes, runner, root, env, link, nil, report, slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { cancel(); _ = loops.Close() }()
		if err := loops.Start(ctx); err != nil {
			t.Fatal(err)
		}
		args := liveInputArgs("m"+string(rune('0'+seq)), seq, in.text, prompt, "codex", models.TestLuna)
		args.Manifest.Effort = "low"
		if args.Manifest.Digest, err = args.Manifest.ComputeDigest(); err != nil {
			t.Fatal(err)
		}
		args.Input.Bootstrap, args.Input.Erased, args.Input.Since = in.bootstrap, in.erased, in.since
		raw, _ := json.Marshal(args)
		start := time.Now()
		loops.Handle(ctx, ports.HostCommand{ID: args.HostCommandID, Kind: loopv1.CommandInputTools, PrincipalID: "p", Args: raw}, func(u ports.HostCommandUpdate) { t.Errorf("refused %+v", u) })
		for deadline := start.Add(2 * time.Minute); ; time.Sleep(50 * time.Millisecond) {
			if says := link.says(); took == 0 && len(says) > 0 {
				took = time.Since(start)
				_, answer, _ = strings.Cut(says[0], " | ")
			}
			mu.Lock()
			status := result.Status
			mu.Unlock()
			if status == loopv1.StatusDone && took != 0 {
				time.Sleep(time.Second) // the confirmed end is saved, and dropped threads are removed
				return answer, result, took
			}
			if time.Now().After(deadline) {
				t.Fatalf("no answer: %+v, says %q", result, link.says())
			}
		}
	}
	kept := func() (files int, words bool) {
		t.Helper()
		if err := filepath.WalkDir(filepath.Join(root, "home", ".codex-loop"), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			if strings.HasPrefix(d.Name(), "rollout-") {
				files++
				raw, err := os.ReadFile(path) //nolint:gosec // a file of the test's own directory
				words = words || strings.Contains(string(raw), code)
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return files, words
	}

	first, one, took := run(1, step{text: "Запомни на этот разговор: код от домофона " + code + ". Ответь: понял.", bootstrap: "Новый разговор."})
	t.Logf("new thread: %s in %s, usage %+v", first, took, one.Usage)
	second, two, took := run(2, step{text: "Какой код от домофона? И что изменилось, пока меня не было?", bootstrap: "ПЕРЕСКАЗ", since: []loopv1.SinceNote{{At: time.Now().Add(time.Hour), Text: "assignment: заказать пропуск — готово"}}})
	t.Logf("kept thread after a restart: %s in %s, usage %+v", second, took, two.Usage)
	if two.ThreadID != one.ThreadID || !strings.Contains(strings.NewReplacer("‑", "-", "–", "-").Replace(second), "7714") || !strings.Contains(strings.ToLower(second), "пропуск") {
		t.Fatalf("thread %s then %s, answer %q", one.ThreadID, two.ThreadID, second)
	}
	third, three, took := run(3, step{text: "Какой код от домофона? Если не знаешь, ответь: не знаю.", bootstrap: "Прошлых сообщений нет.", erased: 1})
	t.Logf("new thread after an erasure: %s in %s, usage %+v", third, took, three.Usage)
	if three.ThreadID == one.ThreadID || strings.Contains(third, "7714") {
		t.Fatalf("the erased thread went on: %s, %q", three.ThreadID, third)
	}
	if files, words := kept(); files != 1 || words {
		t.Fatalf("after the erasure %d thread files are kept, the erased words among them: %v", files, words)
	}
}
