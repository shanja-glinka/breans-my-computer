package worksession

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

var _ ports.ToolTokenSweeper = (*Tmux)(nil)

const (
	toolTokenSuffix = ".mcp-token"
	toolTokenBytes  = 256
)

type toolTokenPayload struct {
	Token string `json:"BREANS_TOOL_TOKEN"`
}

func validToolToken(token string) bool {
	b, err := hex.DecodeString(token)
	return err == nil && len(b) == 32 && strings.ToLower(token) == token
}

// privateToolRoot accepts only the adapter's private tmux/briefs directory.
// The root FD pins the directory for every payload operation.
func privateToolRoot(briefs string) (*os.Root, error) {
	if !filepath.IsAbs(briefs) || filepath.Base(briefs) != "briefs" || filepath.Base(filepath.Dir(briefs)) != "tmux" {
		return nil, ErrInvalid
	}
	actual, err := filepath.EvalSymlinks(briefs)
	if err != nil || actual != filepath.Clean(briefs) {
		return nil, ErrInvalid
	}
	root, err := os.OpenRoot(briefs)
	if err != nil {
		return nil, ErrInvalid
	}
	for _, path := range []string{briefs, filepath.Dir(briefs)} {
		info, err := os.Lstat(path)
		if err != nil || !privateToolInfo(info, true) {
			_ = root.Close()
			return nil, ErrInvalid
		}
	}
	info, err := root.Stat(".")
	if err != nil || !privateToolInfo(info, true) {
		_ = root.Close()
		return nil, ErrInvalid
	}
	return root, nil
}

func privateToolInfo(info os.FileInfo, dir bool) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	mode := os.FileMode(0o600)
	if dir {
		mode = 0o700
	}
	return ok && int(st.Uid) == os.Getuid() && info.Mode().Perm() == mode && info.IsDir() == dir && (dir || info.Mode().IsRegular() && st.Nlink == 1)
}

// writeToolToken atomically writes the one allowed MCP value, never general
// environment entries. The file is consumed before any CLI receives the value.
func writeToolToken(briefs, key, token string) (string, error) {
	if !keyPattern.MatchString(key) || !validToolToken(token) {
		return "", ErrInvalid
	}
	root, err := privateToolRoot(briefs)
	if err != nil {
		return "", err
	}
	defer root.Close() //nolint:errcheck // private directory handle
	raw, _ := json.Marshal(toolTokenPayload{Token: token})
	name := key + toolTokenSuffix
	tmp := name + ".new-" + hex.EncodeToString(randomToolBytes())
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", ErrInvalid
	}
	defer root.Remove(tmp) //nolint:errcheck // absent after rename
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return "", ErrInvalid
	}
	if err := root.Rename(tmp, name); err != nil {
		return "", ErrInvalid
	}
	if err := syncToolDirectory(root); err != nil {
		_ = root.Remove(name)
		return "", ErrInvalid
	}
	return filepath.Join(briefs, name), nil
}

// SweepToolTokens implements [ports.ToolTokenSweeper]: it removes the <key>.mcp-token payloads
// (and the half-written ones of an interrupted write) of every key that has no live pane. The
// pane's helper deletes its payload when it reads it, so what is left belongs to a start that
// died before a pane existed. The directory is opened as in the payload writes: a private
// tmux/briefs directory, and nothing is followed out of it.
//
// The caller logs the result once: removed is the number of files that went, and the error
// reports the directory that could not be opened or read, the removals that failed (their number
// and the first causes joined) and a failed directory sync. A failed removal does not stop the
// sweep of the other files.
func (t *Tmux) SweepToolTokens(live map[string]bool) (int, error) {
	root, err := privateToolRoot(t.briefs)
	if err != nil {
		return 0, err
	}
	defer root.Close() //nolint:errcheck // private directory handle
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return 0, err
	}
	removed := 0
	var failures []error
	for _, entry := range entries {
		key, rest, ok := strings.Cut(entry.Name(), toolTokenSuffix)
		if !ok || !keyPattern.MatchString(key) || live[key] || (rest != "" && !strings.HasPrefix(rest, ".new-")) {
			continue
		}
		if err := root.Remove(entry.Name()); err != nil {
			failures = append(failures, err)
			continue
		}
		removed++
	}
	if removed > 0 {
		if err := syncToolDirectory(root); err != nil {
			failures = append(failures, err)
		}
	}
	if len(failures) > 0 {
		return removed, fmt.Errorf("%d token files of the sweep failed: %w", len(failures), errors.Join(failures...))
	}
	return removed, nil
}

func syncToolDirectory(root *os.Root) error {
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // directory sync handle
	return f.Sync()
}

func randomToolBytes() []byte {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // exclusive creation still refuses a duplicate filename
	return b
}

// consumeToolToken is the personal helper's bounded, no-follow one-shot read.
// The bearer is set only in the private pane process, never the tmux server.
func consumeToolToken(path string) (string, error) {
	name := filepath.Base(path)
	if !strings.HasSuffix(name, toolTokenSuffix) || !keyPattern.MatchString(strings.TrimSuffix(name, toolTokenSuffix)) || path != filepath.Join(filepath.Dir(path), name) {
		return "", ErrInvalid
	}
	root, err := privateToolRoot(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	defer root.Close() //nolint:errcheck // private directory handle
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", ErrInvalid
	}
	defer f.Close() //nolint:errcheck // read-only payload
	info, err := f.Stat()
	if err != nil || !privateToolInfo(info, false) || info.Size() > toolTokenBytes {
		return "", ErrInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(f, toolTokenBytes+1))
	if err != nil || len(raw) > toolTokenBytes {
		return "", ErrInvalid
	}
	var values map[string]string
	if json.Unmarshal(raw, &values) != nil || len(values) != 1 || !validToolToken(values["BREANS_TOOL_TOKEN"]) {
		return "", ErrInvalid
	}
	current, err := root.Lstat(name)
	if err != nil || !os.SameFile(info, current) || root.Remove(name) != nil {
		return "", ErrInvalid
	}
	if syncToolDirectory(root) != nil {
		return "", ErrInvalid
	}
	return values["BREANS_TOOL_TOKEN"], nil
}
