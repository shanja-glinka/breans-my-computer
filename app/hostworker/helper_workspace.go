package hostworker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/producttools"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/orchv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
)

// The working folder of a helper of a computer task (IMPL-085, D-195 item 12): the shell of the helper works in a folder of its own run
// under the Work folder profile (D-113: write in the folder, network off, the CLI homes and the owner's secrets closed). The folder lies
// under the state directory of this computer, never in the owner's home or a project; the files the helper leaves in its out folder go
// to the owner's chat, and the folder is removed when the run's end is proven.
const (
	// helperFilesDir and helperToolsDir are the folder of the helper and the session area of its tools, beside the run's home.
	helperFilesDir = "files"
	helperToolsDir = "tools"
	// helperKeptDir keeps, under the state directory, a returned file that does not fit the chat, for the owner to open.
	helperKeptDir = "helper-files"
	// helperKeptFor is how long a kept file stays.
	helperKeptFor = 7 * 24 * time.Hour
	// helperFilesReported bounds the files one helper result names; a file past it is kept with the others and named by its folder.
	helperFilesReported = 2 * loopv1.HelperFilesMax
	// helperSkillCopyBytes and helperSkillCopyEntries bound the copy of one skill of this computer into the working folder.
	helperSkillCopyBytes   = 64 << 20
	helperSkillCopyEntries = 4000
)

// helperFile is one file of a helper result as Messenger reads it (conversations.ResultFile): the bytes of a file that fits in the
// result, the reference of one streamed to Core, or the size and the place on this computer of one that was not sent.
type helperFile struct {
	Name   string `json:"name"`
	Data   []byte `json:"data,omitempty"`
	Size   int64  `json:"size,omitempty"`
	KeptAt string `json:"keptAt,omitempty"`
	// Count is set on the one entry that names the folder where the files past [helperFilesReported] were kept.
	Count int `json:"count,omitempty"`
	// CopyAt is where a copy of a sent file stays for [helperKeptFor]: the server or its rules may still not accept the file, and
	// the owner then opens it there (D-221 item 5).
	CopyAt string `json:"copyAt,omitempty"`
	// SHA256, Attempt and Stream are set only for a file streamed to Core before the result: the digest of its bytes, the turn
	// that sent it and one more than its ordinal there.
	SHA256  string `json:"sha256,omitempty"`
	Attempt string `json:"attempt,omitempty"`
	Stream  int    `json:"stream,omitempty"`
}

// UseLocalSkills gives the helpers of computer tasks the skills of this computer: a helper whose task named one gets a copy of its folder.
func (w *Worker) UseLocalSkills(s *LocalSkills) {
	w.localSkillsMu.Lock()
	w.localSkills = s
	w.localSkillsMu.Unlock()
}

// helperWorkspace builds the working folder of a helper that may have one. It returns nil and a note for the helper when this computer
// cannot give it one: the helper then runs as before, without a shell, and says so in its report. The folder of a leg is the kept one of
// its job, and only the session area of its tools belongs to the run.
func (w *Worker) helperWorkspace(env ports.Envelope, turn ports.Turn, exec ports.CLIExecutor, job *jobLeg) (ws *orch.WorkspaceProfile, note string) {
	parent := env.Payload.LoopParent
	if parent == nil || !parent.Workspace || env.Payload.ObserveOnly || env.Tools == producttools.Catalog {
		return nil, ""
	}
	const unavailable = "\nNo working folder is available for this helper on this computer, so you cannot create or change files: say so in your report and that the owner can update Breans — My Computer."
	host := w.cfg.Work
	if host == nil {
		return nil, unavailable
	}
	if _, ok := exec.(WorkspaceExecutor); !ok {
		return nil, unavailable
	}
	root := filepath.Dir(turn.Home)
	folder, session := filepath.Join(root, helperFilesDir), filepath.Join(root, helperToolsDir)
	if job != nil {
		folder = filepath.Join(job.root, helperFilesDir)
	}
	for _, dir := range []string{folder, session, filepath.Join(folder, loopv1.HelperFilesFolder)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, unavailable
		}
	}
	resolved, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return nil, unavailable
	}
	sessionResolved, err := filepath.EvalSymlinks(session)
	if err != nil {
		return nil, unavailable
	}
	skills := filepath.Join(resolved, loopv1.HelperSkillsFolder)
	if job != nil && os.RemoveAll(skills) != nil {
		// The copies of an earlier leg give way to the ones this leg was told to run by.
		return nil, unavailable
	}
	note, copied := w.copyHelperSkills(parent.SkillKeyList(), skills)
	// What the result may carry is decided by this record, kept outside the helper's folder (IMPL-085 review F05, F06).
	files, fileBytes, streamBytes := helperFileLimits(parent)
	run := helperRun{SkillFiles: copied, Files: files, FileBytes: fileBytes, StreamBytes: streamBytes}
	if job != nil {
		if w.changeJob(job.root, func(s *jobState) {
			for _, sum := range copied {
				s.Skills = addDigest(s.Skills, sum)
			}
			run.Job, run.SkillFiles, run.Sent = true, s.Skills, s.Sent
		}) != nil {
			return nil, unavailable
		}
	}
	if w.saveHelperRun(env.AttemptID, run) != nil {
		return nil, unavailable
	}
	ws = &orch.WorkspaceProfile{
		Mode: workbridgev1.WorkspaceWrite, Folder: resolved, Session: sessionResolved, ReadRoots: existing(host.ReadRoots),
		DenyPaths: existing(append(slices.Clone(host.DenyPaths), orch.SystemTmp())),
		DenyGlobs: orch.WorkspaceDenyGlobs(), NoWriteGlobs: orch.WorkspaceNoWriteGlobs(),
	}
	if protected, err := orch.ProtectedInside(resolved, true); err == nil {
		ws.ReadOnly = protected
	}
	if ws.Validate() != nil {
		return nil, unavailable
	}
	for _, dir := range ws.SessionDirs() {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, unavailable
		}
	}
	return ws, note
}

// removeHelperWorkspace removes the folder and the session area of a helper once its run ended; the folder of a job stays for its next leg.
func removeHelperWorkspace(ws *orch.WorkspaceProfile, job *jobLeg) {
	if ws == nil {
		return
	}
	if job == nil {
		_ = os.RemoveAll(ws.Folder)
	}
	_ = os.RemoveAll(ws.Session)
}

// helperFoldersDir names, under the state directory, the runs whose folder of files stayed after the run because a file of its out
// folder could not be kept elsewhere; the sweep of the kept copies removes such a folder after [helperKeptFor].
const helperFoldersDir = "helper-folders"

// markHelperFolder records that the working folder of a helper stays after its run.
func (w *Worker) markHelperFolder(folder string) {
	marks := filepath.Join(w.cfg.StateRoot, helperFoldersDir)
	err := os.MkdirAll(marks, 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(marks, filepath.Base(filepath.Dir(folder))), nil, 0o600)
	}
	if err != nil {
		w.log.Warn("kept helper folder not recorded", slog.Any("error", withoutPlace(err)))
	}
}

// trimToHelperFolder removes everything a finished run holds under its root except the folder of files of its helper.
func trimToHelperFolder(root string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Name() != helperFilesDir {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}

// helperRunsDir keeps, under the state directory and outside every helper's folder, what the computer knows of each helper run: the
// digests of the skill files it copied in and the limits of the files of its result.
const helperRunsDir = "helper-runs"

// helperRun is what the computer keeps of one helper run until its result is made.
type helperRun struct {
	// SkillFiles are the SHA-256 digests (hex) of every file of the skills of this computer copied into the helper's folder: a file of
	// the result with the same bytes is not sent (IMPL-085 review F05).
	SkillFiles []string `json:"skillFiles"`
	// Files and FileBytes are the limits Messenger applies to the files of the result (IMPL-085 review F06).
	Files     int `json:"files"`
	FileBytes int `json:"fileBytes"`
	// StreamBytes is the largest file that may be streamed to Core instead of going inside the result; zero streams nothing.
	StreamBytes int64 `json:"streamBytes,omitempty"`
	// Job marks a leg of a job (D-238): what its helper left stays in its folder, and a file with a digest of Sent is not sent again.
	Job  bool     `json:"job,omitempty"`
	Sent []string `json:"sent,omitempty"`
	// send streams one file of this run to Core; nil when this computer cannot.
	send helperSend
}

// helperRunPath is where the record of the helper run of attemptID is kept.
func (w *Worker) helperRunPath(attemptID string) string {
	return filepath.Join(w.cfg.StateRoot, helperRunsDir, filepath.Base(attemptID)+".json")
}

// saveHelperRun keeps the record of a helper run.
func (w *Worker) saveHelperRun(attemptID string, run helperRun) error {
	data, err := json.Marshal(run)
	if err != nil {
		return err
	}
	path := w.helperRunPath(attemptID)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// loadHelperRun reads the record of a helper run; ok is false when there is none or it cannot be read.
func (w *Worker) loadHelperRun(attemptID string) (helperRun, bool) {
	data, err := os.ReadFile(w.helperRunPath(attemptID))
	var run helperRun
	if err != nil || json.Unmarshal(data, &run) != nil || run.Files < 0 || run.FileBytes < 0 || run.StreamBytes < 0 {
		return helperRun{}, false
	}
	return run, true
}

// helperFileLimits are the limits of the files of a helper's result: the ones Messenger gave in the helper's provenance, within the
// helper bounds of loopv1 (IMPL-085 review F06). fileBytes bounds the file that goes inside the result. A Messenger that takes
// streamed files names a larger FileMaxBytes, and streamBytes is then the largest file this computer streams to Core; an older
// one names at most the inline bound, and nothing is streamed.
func helperFileLimits(parent *orchv1.LoopParent) (files, fileBytes int, streamBytes int64) {
	files, fileBytes = loopv1.HelperFilesMax, loopv1.HelperFileMaxBytes
	if parent != nil && parent.FilesMax > 0 {
		files = min(files, parent.FilesMax)
	}
	switch {
	case parent == nil || parent.FileMaxBytes <= 0:
	case parent.FileMaxBytes > loopv1.HelperFileMaxBytes:
		streamBytes = min(int64(parent.FileMaxBytes), loopv1.HelperStreamFileMaxBytes)
	default:
		fileBytes = parent.FileMaxBytes
	}
	return files, fileBytes, streamBytes
}

// copyHelperSkills copies the folder of each named skill of this computer into dst/<key>: regular files and folders only, never a link
// and never a file whose name says it holds a secret, within bounds. Each entry is "<key>:<hex digest>": the copy is kept only while
// the files of the skill are the ones the parent turn read, by the fingerprint of all of them (IMPL-085 review F08). The text of the
// skill stays on this computer. It returns a note for the helper about a skill it did not get, and the digests of the files copied.
func (w *Worker) copyHelperSkills(entries []string, dst string) (note string, copied []string) {
	if len(entries) == 0 {
		return "", nil
	}
	w.localSkillsMu.Lock()
	local := w.localSkills
	w.localSkillsMu.Unlock()
	var missing, changed []string
	for _, entry := range entries {
		key, digest, _ := strings.Cut(entry, ":")
		target := filepath.Join(dst, key)
		var tree skillTree
		err := errLocalSkillGone
		if local != nil {
			var src *os.Root
			if src, _, err = local.openSkill(key); err == nil {
				tree, err = copySkillTree(src, target)
				_ = src.Close()
			}
		}
		if err != nil {
			_ = os.RemoveAll(target)
			missing = append(missing, key)
			continue
		}
		if tree.fingerprint != "sha256:"+digest {
			_ = os.RemoveAll(target)
			changed = append(changed, key)
			continue
		}
		copied = append(copied, tree.files...)
	}
	if len(missing) > 0 {
		note += "\nThese skills of the owner's computer could not be copied into the folder skills (moved, removed or too large): " + strings.Join(missing, ", ") + ". Say so in your report."
	}
	if len(changed) > 0 {
		note += "\nThese skills of the owner's computer changed since they were read, so you were not given them: " + strings.Join(changed, ", ") +
			". Say in your report that each changed since it was read and must be read again with skill_read before a new computer task."
	}
	return note, copied
}

// skillTree is what a walk of the folder of a skill found: the fingerprint of all its files a helper may get, and the digest of each.
type skillTree struct {
	// fingerprint is "sha256:<hex>" over the path and the SHA-256 of every file, in the order of the walk.
	fingerprint string
	// files are the SHA-256 digests (hex) of the files, in the order of the walk.
	files []string
	// sums are the digests by path.
	sums map[string][]byte
}

// treeFingerprint is the fingerprint of the files of a skill, by their paths and digests in the order of the walk.
func treeFingerprint(paths []string, sums map[string][]byte) string {
	h := sha256.New()
	for _, p := range paths {
		_, _ = io.WriteString(h, p)
		_, _ = h.Write([]byte{0})
		_, _ = io.WriteString(h, hex.EncodeToString(sums[p]))
		_, _ = h.Write([]byte{'\n'})
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// walkSkillTree visits the regular files of the folder of a skill a helper may get, through the root pinned at it, in lexical order:
// never a link, never a version-control folder, never a file or folder named as a secret (IMPL-085 review F01), and it fails past the
// bounds of one skill. dir is called for each folder, file for each regular file with what Lstat said of it.
func walkSkillTree(in *os.Root, dir func(p string) error, file func(p string, info fs.FileInfo) error) error {
	var total int64
	entries := 0
	return fs.WalkDir(in.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		entries++
		if entries > helperSkillCopyEntries {
			return errors.New("skill folder has too many entries")
		}
		if p == "." {
			return nil
		}
		if secretFileName(d.Name()) || d.IsDir() && d.Name() == ".git" {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		switch {
		case d.IsDir():
			return dir(p)
		case !d.Type().IsRegular():
			return nil // a link or a device is not taken
		}
		info, err := in.Lstat(p)
		if err != nil || !info.Mode().IsRegular() {
			return nil //nolint:nilerr // it changed since it was listed: not taken
		}
		total += info.Size()
		if total > helperSkillCopyBytes {
			return errors.New("skill folder is too large")
		}
		return file(p, info)
	})
}

// skillTreeOf reads every file of the folder of a skill a helper may get and returns their fingerprint (IMPL-085 review F08); the
// skill's text, its file skillFile, must be among them.
func skillTreeOf(in *os.Root, skillFile string) (skillTree, error) {
	tree := skillTree{sums: map[string][]byte{}}
	var paths []string
	err := walkSkillTree(in, func(string) error { return nil }, func(p string, info fs.FileInfo) error {
		f, err := openSame(in, p, info)
		if err != nil {
			return err
		}
		defer f.Close() //nolint:errcheck // read-only
		sum := sha256.New()
		n, err := io.Copy(sum, io.LimitReader(f, info.Size()+1))
		if err != nil {
			return err
		}
		if n != info.Size() {
			return errors.New("the file changed while it was read")
		}
		tree.sums[p] = sum.Sum(nil)
		paths = append(paths, p)
		tree.files = append(tree.files, hex.EncodeToString(tree.sums[p]))
		return nil
	})
	if err != nil {
		return skillTree{}, err
	}
	if _, ok := tree.sums[skillFile]; !ok {
		return skillTree{}, errLocalSkillGone
	}
	tree.fingerprint = treeFingerprint(paths, tree.sums)
	return tree, nil
}

// secretFileName reports whether the name of a file or folder of a skill says it holds a secret: such a file is never opened or copied
// into a helper's folder (IMPL-085 review F01).
func secretFileName(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "auth.json", ".netrc", ".npmrc", ".pypirc", ".ssh", ".aws", ".gnupg", ".docker", ".kube":
		return true
	}
	for _, prefix := range []string{".env", "id_", "credentials"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	for _, suffix := range []string{".pem", ".key", ".p12", ".pfx", ".kdbx", ".keystore", ".jks"} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return strings.Contains(lower, "token") || strings.Contains(lower, "secret") || strings.Contains(lower, "password")
}

// copySkillTree copies the regular files and folders a helper may get of the folder of a skill, pinned as the root src, into dst through
// a root pinned there (see [walkSkillTree]): each file is read only inside src, as the same file it was listed as, and the copy is
// checked by its SHA-256. It returns the fingerprint of what it copied, computed as [skillTreeOf] computes the one of a read.
func copySkillTree(src *os.Root, dst string) (skillTree, error) {
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return skillTree{}, err
	}
	out, err := os.OpenRoot(dst)
	if err != nil {
		return skillTree{}, err
	}
	defer out.Close() //nolint:errcheck // closed after the writes it holds were closed
	tree := skillTree{sums: map[string][]byte{}}
	var paths []string
	err = walkSkillTree(src, func(p string) error { return out.Mkdir(p, 0o700) }, func(p string, info fs.FileInfo) error {
		sum, err := copyWithin(context.Background(), src, p, info, out, p, info.Mode().Perm()&0o755)
		if err != nil {
			return err
		}
		tree.sums[p] = sum
		paths = append(paths, p)
		tree.files = append(tree.files, hex.EncodeToString(sum))
		return nil
	})
	if err != nil {
		return skillTree{}, err
	}
	tree.fingerprint = treeFingerprint(paths, tree.sums)
	return tree, nil
}

// copyWithin copies the regular file name of from, which must still be the file listed as info, to a new file to of into, in full:
// the copy is checked by size and by its SHA-256 read back, and removed when it is not exact or ctx ended. It returns the digest.
func copyWithin(ctx context.Context, from *os.Root, name string, info fs.FileInfo, into *os.Root, to string, mode fs.FileMode) ([]byte, error) {
	f, err := openSame(from, name, info)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	dst, err := into.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode|0o600)
	if err != nil {
		return nil, err
	}
	sum := sha256.New()
	n, err := io.Copy(dst, io.TeeReader(contextReader{ctx, io.LimitReader(f, info.Size()+1)}, sum))
	if cerr := dst.Close(); err == nil {
		err = cerr
	}
	want := sum.Sum(nil)
	if err == nil && n != info.Size() {
		err = errors.New("the file changed while it was copied")
	}
	if err == nil {
		err = sameDigest(ctx, into, to, want)
	}
	if err != nil {
		_ = into.Remove(to)
		return nil, err
	}
	return want, nil
}

// openSame opens name inside root only while it is still the regular file listed as info.
func openSame(root *os.Root, name string, info fs.FileInfo) (*os.File, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || !os.SameFile(st, info) {
		_ = f.Close()
		return nil, errors.New("the file is not the one that was listed")
	}
	return f, nil
}

// fileDigest is the SHA-256 (hex) of the regular file name of root while it is the one listed as info.
func fileDigest(ctx context.Context, root *os.Root, name string, info fs.FileInfo) (string, error) {
	f, err := openSame(root, name, info)
	if err != nil {
		return "", err
	}
	defer f.Close() //nolint:errcheck // read-only
	sum := sha256.New()
	if _, err := io.Copy(sum, contextReader{ctx, f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// sameDigest reads name of root back and checks its SHA-256.
func sameDigest(ctx context.Context, root *os.Root, name string, want []byte) error {
	f, err := root.Open(name)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck // read-only
	sum := sha256.New()
	if _, err := io.Copy(sum, contextReader{ctx, f}); err != nil {
		return err
	}
	if !bytes.Equal(sum.Sum(nil), want) {
		return errors.New("the copy differs from the file")
	}
	return nil
}

// withHelperFiles makes the result of a helper of a computer task: whatever its model wrote under "files", in any spelling of the key, is
// dropped, and the host-owned result field is always set, also empty, so only this computer names files (IMPL-085 review N01). The
// files the helper left in its out folder go there whatever the format of the report: within the limits Messenger applies (review
// F06), regular files with their bytes or streamed to Core by send, a subfolder packed into one archive, every other one kept under
// the state directory, or left in place when keeping it failed, and named with its size and verified place. A file named as a secret is never opened, and a file whose bytes are those of a file of a
// skill of this computer copied in is not sent (review F01, F05): the reply says why. keep is true when a file stays in the out folder,
// so the folder must stay too. folder is empty for a helper without a working folder. All the work with the files ends with ctx.
func (w *Worker) withHelperFiles(ctx context.Context, attemptID, folder string, result ports.TurnResult, send helperSend) (out ports.TurnResult, keep bool) {
	var output map[string]json.RawMessage
	if json.Unmarshal(result.Output, &output) == nil && output != nil {
		dropped := false
		for key := range output {
			if strings.EqualFold(key, "files") {
				delete(output, key)
				dropped = true
			}
		}
		if dropped {
			if encoded, err := json.Marshal(output); err == nil {
				result.Output = encoded
			}
		}
	}
	if report := strings.TrimSpace(result.RawText); output == nil && report != "" {
		// A report that is not the agreed JSON is a report all the same, also when the helper left no file: without it the owner would read
		// that the task was cut off after it had done its work.
		output = map[string]json.RawMessage{}
		if encoded, err := json.Marshal(map[string]string{"reply": report}); err == nil && json.Unmarshal(encoded, &output) == nil {
			result.Output = encoded
		}
	}
	result.Files = json.RawMessage("[]")
	if folder == "" {
		return result, false
	}
	run, known := w.loadHelperRun(attemptID)
	_ = os.Remove(w.helperRunPath(attemptID))
	run.send = send
	files, notes, keep := w.collectHelperFiles(ctx, attemptID, folder, run)
	if !known && len(files) > 0 {
		notes = append(notes, "This computer lost the record of the helper's run, so no file was sent to the chat: each is kept on the computer.")
	}
	if len(files) > 0 {
		raw, err := json.Marshal(files)
		if err != nil {
			return result, keep
		}
		result.Files = raw
	}
	if len(files) == 0 && len(notes) == 0 {
		return result, keep
	}
	var reply string
	if raw, ok := output["reply"]; !ok || json.Unmarshal(raw, &reply) != nil {
		// A report that is not the agreed JSON still carries its files: its text becomes the reply.
		output = map[string]json.RawMessage{}
		reply = result.RawText
	}
	if reply = strings.TrimSpace(reply); reply == "" {
		// A reply that is null or blank is a missing one: Messenger refuses an empty reply, and with it the files, so a fixed line
		// stands in (IMPL-085 review N06). The raw text of an agreed report is that JSON itself, so it never becomes the reply.
		reply = "The helper wrote no report."
		if len(files) > 0 {
			reply = "The computer collected file records without a written report."
		}
	}
	if len(notes) > 0 {
		reply = strings.TrimSpace(reply + "\n\n" + strings.Join(notes, "\n"))
	}
	encoded, err := json.Marshal(reply)
	if err != nil {
		return result, keep
	}
	output["reply"] = encoded
	if encoded, err := json.Marshal(output); err == nil {
		result.Output = encoded
	}
	return result, keep
}

// readSame reads the regular file name of root, of at most [loopv1.HelperFileMaxBytes], while it is the file listed as info.
func readSame(root *os.Root, name string, info fs.FileInfo) ([]byte, error) {
	f, err := openSame(root, name, info)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck // read-only
	data, err := io.ReadAll(io.LimitReader(f, loopv1.HelperFileMaxBytes+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, errors.New("the file changed while it was read")
	}
	return data, nil
}

// keepHelperFile moves a returned file under the kept folder of its run and returns its new place: renamed when it can be, otherwise
// copied in full, checked by size and SHA-256, and only then removed from out. An error leaves the file in out.
func keepHelperFile(ctx context.Context, out *os.Root, name string, info fs.FileInfo, keepDir string) (string, error) {
	if err := os.MkdirAll(keepDir, 0o700); err != nil {
		return "", err
	}
	keep, err := os.OpenRoot(keepDir)
	if err != nil {
		return "", err
	}
	defer keep.Close() //nolint:errcheck // closed after the copy it holds was closed
	if _, err := copyWithin(ctx, out, name, info, keep, name, 0o600); err != nil {
		return "", err
	}
	if err := out.Remove(name); err != nil {
		// The copy is exact; the original staying is no loss.
		return filepath.Join(keepDir, name), nil //nolint:nilerr // the kept copy is verified
	}
	return filepath.Join(keepDir, name), nil
}

// copyHelperToKept copies the listed file name of out under keepDir, verified as [copyWithin] copies, and returns its place and
// SHA-256. The original stays in out.
func copyHelperToKept(ctx context.Context, out *os.Root, name string, info fs.FileInfo, keepDir string) (place string, sum []byte, err error) {
	if err := os.MkdirAll(keepDir, 0o700); err != nil {
		return "", nil, err
	}
	keep, err := os.OpenRoot(keepDir)
	if err != nil {
		return "", nil, err
	}
	defer keep.Close() //nolint:errcheck // closed after the copy it holds was closed
	if sum, err = copyWithin(ctx, out, name, info, keep, name, 0o600); err != nil {
		return "", nil, err
	}
	return filepath.Join(keepDir, name), sum, nil
}

// digestHex is the SHA-256 of data in lower-case hex.
func digestHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// copyHelperFile keeps a copy of the bytes of a file that goes to the chat under the kept folder of its run and returns its
// place, or "" when it could not be written.
func copyHelperFile(keepDir, name string, data []byte) string {
	if err := os.MkdirAll(keepDir, 0o700); err != nil {
		return ""
	}
	keep, err := os.OpenRoot(keepDir)
	if err != nil {
		return ""
	}
	defer keep.Close() //nolint:errcheck // closed after the copy was written
	if err := keep.WriteFile(name, data, 0o600); err != nil {
		_ = keep.Remove(name)
		return ""
	}
	return filepath.Join(keepDir, name)
}
