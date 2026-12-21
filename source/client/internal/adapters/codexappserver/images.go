package codexappserver

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// checkImageAccount reads the pinned app-server account state without requesting a token refresh.
// Its native tool requires Codex-backend authentication and excludes the free ChatGPT plan.
func (s *server) checkImageAccount(ctx context.Context) error {
	params := struct {
		RefreshToken bool `json:"refreshToken"`
	}{}
	var result struct {
		Account struct {
			Type string `json:"type"`
			Plan string `json:"planType"`
		} `json:"account"`
	}
	if err := s.call(ctx, "account/read", params, &result); err != nil {
		return err
	}
	if result.Account.Type != "chatgpt" || result.Account.Plan == "" || result.Account.Plan == "free" {
		return ports.ErrNativeImageUnavailable
	}
	return nil
}

type generatedImages struct {
	mu      sync.Mutex
	home    string
	threads map[string]bool
}

func (g *generatedImages) admit(thread string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.threads[thread] = true
}

func (g *generatedImages) done(thread string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.threads, thread)
}

func (g *generatedImages) completed(n itemNotice) (ports.AgentEvent, bool) {
	if n.Item.Type != "imageGeneration" || n.Item.Status != "completed" || n.TurnID == "" {
		return ports.AgentEvent{}, false
	}
	g.mu.Lock()
	allowed := g.threads[n.ThreadID]
	g.mu.Unlock()
	if !allowed {
		return ports.AgentEvent{}, false
	}
	jpeg := readGeneratedPNG(g.home, n.ThreadID, n.Item.ID, n.Item.SavedPath)
	if len(jpeg) == 0 {
		return ports.AgentEvent{}, false
	}
	g.done(n.ThreadID)
	return ports.AgentEvent{
		Kind: ports.AgentImageCompleted, ThreadID: n.ThreadID, TurnID: n.TurnID, Image: jpeg, At: time.Now(),
	}, true
}

// readGeneratedPNG only opens the artifact whose name Codex 0.174 derives from the thread and the tool call.
// The provider does not get to pick a local path. Reject symlinks, including symlinks within the Codex home.
func readGeneratedPNG(home, thread, call, saved string) []byte {
	const artifactLimit = 12 << 20
	if !filepath.IsAbs(home) || !artifactID(thread) || !artifactID(call) {
		return nil
	}
	dir := filepath.Join("generated_images", thread)
	name := filepath.Join(dir, call+".png")
	if saved != filepath.Join(home, name) {
		// On macOS Codex expands the /var alias to /private/var before reporting
		// savedPath. Only resolve the host-provided home. Never resolve a path
		// from the event or follow a link inside generated_images.
		physical, err := filepath.EvalSymlinks(home)
		if err != nil || saved != filepath.Join(physical, name) {
			return nil
		}
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil
	}
	defer root.Close() //nolint:errcheck // this is a read-only directory handle
	for _, path := range []string{"generated_images", dir} {
		if info, err := root.Lstat(path); err != nil || !info.IsDir() {
			return nil
		}
	}
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > artifactLimit {
		return nil
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer file.Close() //nolint:errcheck // this is a read-only file handle
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(file, artifactLimit+1))
	if err != nil {
		return nil
	}
	jpeg, _ := attachment.NormalizeGeneratedImage(raw, attachment.GeneratedImageLimit)
	return jpeg
}

func artifactID(s string) bool {
	return s != "" && len(s) <= 128 &&
		strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") == ""
}
