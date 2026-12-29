package hostworker

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

// helperReads records evidence without retaining the observed paths or commands.
type helperReads struct {
	folder      string
	privateRead func()
	foreign     atomic.Bool
	complete    atomic.Bool
}

func (r *helperReads) Foreign()  { r.foreign.Store(true) }
func (r *helperReads) Complete() { r.complete.Store(true) }

func (r *helperReads) report() *bool {
	return new(!r.complete.Load() || r.foreign.Load())
}

func (r *helperReads) privateFile() {
	r.Foreign()
	if r.privateRead != nil {
		r.privateRead()
	}
}

// File accepts the run's own paths, including absolute spellings used by the CLIs.
func (r *helperReads) File(name string) {
	if r.folder == "" || name == "" || strings.Contains(name, "\x00") || strings.Contains("/"+name+"/", "/../") {
		r.privateFile()
		return
	}
	if filepath.IsAbs(name) {
		rel, err := filepath.Rel(r.folder, name)
		if err != nil {
			r.privateFile()
			return
		}
		name = rel
	}
	if !filepath.IsLocal(name) {
		r.privateFile()
		return
	}
	root, err := os.OpenRoot(r.folder)
	if err != nil {
		r.privateFile()
		return
	}
	defer root.Close() //nolint:errcheck // directory handle
	if _, err := root.Stat(name); err != nil && !os.IsNotExist(err) {
		r.privateFile()
	}
}

// Command recognizes simple workspace operations and runs of the helper's own files.
// Command substitutions, arbitrary inline programs and unknown commands provide no proof.
func (r *helperReads) Command(command string) {
	// Even a workspace script can read private data. Its local classification
	// below only governs the ordinary confirmation policy.
	if r.privateRead != nil {
		r.privateRead()
	}
	cmd := strings.TrimSpace(command)
	for _, shell := range []string{"/bin/zsh", "/bin/bash", "/bin/sh", "zsh", "bash", "sh"} {
		if rest, ok := strings.CutPrefix(cmd, shell+" -lc "); ok {
			cmd = unquoteCommand(rest)
			break
		}
	}
	if head, body, ok := strings.Cut(cmd, "\n"); ok {
		// A quoted here-document can hold a whole page without evaluating any of its text.
		line, marker, here := strings.Cut(head, "<<")
		marker = strings.TrimSpace(marker)
		if !here || len(marker) < 3 || marker[0] != '\'' {
			r.Foreign()
			return
		}
		label, tail, ok := strings.Cut(marker[1:], "'")
		if !ok || label == "" || strings.ContainsAny(label, " \t;|&$<>") ||
			!strings.HasSuffix("\n"+body, "\n"+label) || strings.Contains("\n"+body, "\n"+label+"\n") {
			r.Foreign()
			return
		}
		cmd = line + " " + tail
	}
	for part := range strings.SplitSeq(cmd, "&&") {
		if !r.localCommand(strings.TrimSpace(part)) {
			r.Foreign()
			return
		}
	}
}

func unquoteCommand(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '\'' || s[0] == '"') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}
	return s
}

func (r *helperReads) localCommand(cmd string) bool {
	if strings.ContainsAny(cmd, "\n\r;$|&`~*?[](){}\\") {
		return false
	}
	args := strings.Fields(strings.NewReplacer(">", " ", "<", " ").Replace(cmd))
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "pwd", "ls", "mkdir", "cat", "cp", "mv", "touch", "wc", "head", "tail", "file", "stat", "du", "diff", "sort", "uniq", "chmod":
	case "python", "python3", "node", "bash", "sh", "zsh", "ruby", "php", "deno":
		if len(args) < 2 || strings.HasPrefix(unquoteCommand(args[1]), "-") {
			return false
		}
	default:
		if !strings.HasPrefix(args[0], "./") && !filepath.IsAbs(args[0]) {
			return false
		}
		r.File(args[0])
	}
	for _, arg := range args[1:] {
		word := unquoteCommand(arg)
		if strings.ContainsAny(word, "'\"") || strings.Contains(word, "://") {
			return false
		}
		if _, value, ok := strings.Cut(word, "="); ok {
			word = value
		}
		r.File(word)
	}
	return true
}
