package hostworker

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/clisupport"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// Candidate is a provider login the host found on disk and has not added (IMPL-084 D-192, decision r5). Kind is command for a
// command the owner's shell runs (claude-work or codex-work with an optional number, or a path the owner gave) and folder for a
// configuration folder of a provider CLI. The host reads only the metadata of a candidate and runs nothing; invoked and target
// are paths that stay on the host, and the window sees ID, Executor, Kind and Label only.
type Candidate struct {
	ID       string
	Executor string
	Kind     providerlogins.Kind
	Label    string
	invoked  string
	target   string
}

// folderMarker is the folder prefix and the file that mark a configuration folder of one provider CLI in the owner's home.
type folderMarker struct {
	prefix string
	file   string
}

// folderMarkerOf returns the configuration folder of executor: ~/.codex-* with auth.json, or ~/.claude-* with .credentials.json.
func folderMarkerOf(executor string) (folderMarker, bool) {
	switch executor {
	case "codex":
		return folderMarker{prefix: ".codex-", file: "auth.json"}, true
	case "claude":
		return folderMarker{prefix: ".claude-", file: ".credentials.json"}, true
	}
	return folderMarker{}, false
}

// errOutsideHome reports a path that does not lie under the owner's home directory.
var errOutsideHome = errors.New("the path lies outside the home directory")

// errBadLabel reports a file name that cannot be a login label.
var errBadLabel = errors.New("the file name is not a valid login label; rename the file to letters, digits, dots, underscores or hyphens")

// Candidates returns the candidates of executor found by the last scan.
func (r *LoginRegistry) Candidates(executor string) []Candidate {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Candidate
	for _, c := range r.candidates {
		if c.Executor == executor {
			out = append(out, c)
		}
	}
	return out
}

// Scan reads the candidates again and keeps the result for the report and for the next add. It runs nothing.
func (r *LoginRegistry) Scan() {
	home, uid, salt := r.scanInputs()
	found := scanCandidates(home, r.cfg.Path, uid, salt)
	r.mu.Lock()
	r.candidates = found
	r.mu.Unlock()
}

// FindCandidate scans again and returns the candidate with id; ok is false when the computer has no such candidate now.
func (r *LoginRegistry) FindCandidate(id string) (Candidate, bool) {
	r.Scan()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.candidates {
		if c.ID == id {
			return c, true
		}
	}
	return Candidate{}, false
}

// errFolderLogin refuses a configuration folder given as an account: only a command can run turns.
var errFolderLogin = errors.New("a configuration folder cannot be added as an account; create a command that uses it (see «Добавить аккаунт» in «Провайдеры») and add the command")

// InspectPath checks a path the owner gives as a login of executor and returns it as a candidate: a command. A directory is refused, since
// a configuration folder has no executor of its own. The owner rules of the scan apply: the path lies under
// the home directory, and no file or directory on the way is owned by another user or writable by others.
func (r *LoginRegistry) InspectPath(executor, path string) (Candidate, error) {
	if _, ok := folderMarkerOf(executor); !ok {
		return Candidate{}, fmt.Errorf("executor %q has no login kinds; use claude or codex", executor)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return Candidate{}, err
	}
	home, uid, salt := r.scanInputs()
	fi, err := os.Lstat(abs)
	if err != nil {
		return Candidate{}, err
	}
	if fi.IsDir() {
		// A configuration folder is not offered as an account (IMPL-087 F06, choice of the executor): turns run a command, and a folder has no
		// executor of its own. The owner makes a command for the folder (the window's «Add account» hint) and adds the command.
		return Candidate{}, errFolderLogin
	}
	return commandCandidate(home, uid, salt, abs, executor)
}

// Run scans at once and then every interval until ctx is done. It is the periodic scan of the worker (IMPL-084 D-192).
func (r *LoginRegistry) Run(ctx context.Context, every time.Duration) {
	r.Scan()
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.Scan()
		}
	}
}

// scanCandidates lists the candidates under home: the commands that the PATH directories under home hold. Configuration folders are not
// offered: a folder has no executor of its own (IMPL-087 F06). It runs nothing and reads only metadata; a candidate that does not meet the owner rules is
// left out.
func scanCandidates(home string, path []string, uid int, salt string) []Candidate {
	if !filepath.IsAbs(home) || ownedChain(home, home, uid) != nil {
		return nil
	}
	var out []Candidate
	seen := map[string]bool{}
	for _, dir := range path {
		if !filepath.IsAbs(dir) || seen[dir] || !underDir(home, dir) {
			continue
		}
		seen[dir] = true
		if ownedChain(home, dir, uid) != nil {
			continue
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			executor, ok := commandExecutor(e.Name())
			if !ok {
				continue
			}
			if c, err := commandCandidate(home, uid, salt, filepath.Join(dir, e.Name()), executor); err == nil {
				out = append(out, c)
			}
		}
	}
	return limitCandidates(out)
}

// commandExecutor returns the executor a command name stands for: claude-work or codex-work, each with an optional number.
func commandExecutor(name string) (string, bool) {
	switch {
	case clisupport.IsClaudeWorkExecutable(name):
		return "claude", true
	case numberedName(name, "codex-work"):
		return "codex", true
	}
	return "", false
}

// numberedName reports whether name is base, or base, a dash and one or more decimal digits.
func numberedName(name, base string) bool {
	if name == base {
		return true
	}
	rest, ok := strings.CutPrefix(name, base+"-")
	return ok && rest != "" && strings.Trim(rest, "0123456789") == ""
}

// commandCandidate checks a command path by its metadata and returns it as a candidate. A symbolic link must belong to this user;
// the file it resolves to must be a regular file that belongs to this user and is not writable by others. Its directories must
// meet the owner rules too. The bits of the link itself are not checked, since they carry no meaning for a symbolic link.
func commandCandidate(home string, uid int, salt, invoked, executor string) (Candidate, error) {
	label := filepath.Base(invoked)
	if !providerlogins.ValidLabel(label) {
		return Candidate{}, errBadLabel
	}
	link, err := os.Lstat(invoked)
	if err != nil {
		return Candidate{}, err
	}
	if err := ownedChain(home, filepath.Dir(invoked), uid); err != nil {
		return Candidate{}, err
	}
	target := invoked
	if link.Mode()&fs.ModeSymlink != 0 {
		if fileOwner(link) != uid {
			return Candidate{}, errors.New("the link is not owned by this user")
		}
		resolved, err := filepath.EvalSymlinks(invoked)
		if err != nil {
			return Candidate{}, err
		}
		target = resolved
	}
	fi, err := os.Stat(target)
	if err != nil {
		return Candidate{}, err
	}
	if !fi.Mode().IsRegular() {
		return Candidate{}, errors.New("the command is not a regular file")
	}
	if err := checkOwned(fi, uid, "the command"); err != nil {
		return Candidate{}, err
	}
	if err := ownedChain(home, filepath.Dir(target), uid); err != nil {
		return Candidate{}, err
	}
	return Candidate{ID: candidateID(salt, invoked), Executor: executor, Kind: providerlogins.KindCommand, Label: label, invoked: invoked, target: target}, nil
}

// ownedChain checks that home, and every directory from home down to dir, belongs to uid and is not writable by others. dir must lie
// under home.
func ownedChain(home, dir string, uid int) error {
	if !underDir(home, dir) {
		return errOutsideHome
	}
	if err := ownedDir(home, uid); err != nil {
		return err
	}
	rel, err := filepath.Rel(home, dir)
	if err != nil {
		return err
	}
	if rel == "." {
		return nil
	}
	cur := home
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		if err := ownedDir(cur, uid); err != nil {
			return err
		}
	}
	return nil
}

// ownedDir checks one directory: a real directory, not a link, that belongs to uid and is not writable by others.
func ownedDir(path string, uid int) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return errors.New("a directory on the path is not a real directory")
	}
	return checkOwned(fi, uid, "a directory on the path")
}

// checkOwned reports why fi does not belong to uid or is writable by others; what names the object in the message.
func checkOwned(fi fs.FileInfo, uid int, what string) error {
	if fileOwner(fi) != uid {
		return fmt.Errorf("%s is not owned by this user", what)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s is writable by other users", what)
	}
	return nil
}

// fileOwner returns the user ID that owns fi, or -1 when the platform does not report one.
func fileOwner(fi fs.FileInfo) int {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return int(st.Uid)
	}
	return -1
}

// underDir reports whether p is dir itself or lies below it, by path alone.
func underDir(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// candidateID derives the identifier of a candidate from its path and the salt of the host. It is 32 lowercase hexadecimal digits and
// reveals nothing about the path.
func candidateID(salt, path string) string {
	sum := sha256.Sum256([]byte(salt + "\x00" + path))
	return hex.EncodeToString(sum[:16])
}

// limitCandidates sorts the candidates, keeps the first of each executor and label, and keeps at most [wire.MaxLoginCandidates] of
// each executor.
func limitCandidates(in []Candidate) []Candidate {
	slices.SortFunc(in, func(a, b Candidate) int {
		return cmp.Or(strings.Compare(a.Executor, b.Executor), strings.Compare(a.Label, b.Label), strings.Compare(a.invoked, b.invoked))
	})
	var out []Candidate
	perExecutor := map[string]int{}
	seen := map[string]bool{}
	for _, c := range in {
		key := c.Executor + "\x00" + c.Label
		if seen[key] || perExecutor[c.Executor] >= wire.MaxLoginCandidates {
			continue
		}
		seen[key] = true
		perExecutor[c.Executor]++
		out = append(out, c)
	}
	return out
}
