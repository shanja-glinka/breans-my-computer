package agentlauncher

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/transferv1"
)

// sessionTransferMode is the one line session-transfer-contract prints when the launcher has the session
// export, import and remove verbs (IMPL-059 B5a).
const sessionTransferMode = "breans-session-transfer-v1"

// sessionTransferTimeout bounds one transfer verb, which walks and copies a whole session tree.
const sessionTransferTimeout = 30 * time.Minute

// sessionContractTimeout bounds the contract probe, which checks nothing but the verb's presence.
const sessionContractTimeout = 20 * time.Second

// transferWaitDelay bounds how long a cut-off verb may keep its output pipes open after sudo is killed. A verb's own
// children can outlive sudo and hold the pipes, and the call must still return.
const transferWaitDelay = 5 * time.Second

// maxTransferOutput bounds what is kept of the stdout and the stderr of a transfer verb: the stdout is one JSON
// line, and the stderr is read only for the notice of an absent item.
const maxTransferOutput = 4 << 10

// maxTransferContent is the largest content a transfer carries, which is the launcher's own bound (4 GiB).
const maxTransferContent int64 = 4 << 30

// transferRefused is the launcher's exit status for a refused transfer verb: nothing changed.
const transferRefused = 126

// nothingThere is the stderr notice of session-remove for an item that is not there.
const nothingThere = "nothing there"

// ErrTransferRefused reports that the launcher refused a session transfer verb (exit 126) and changed nothing.
// The launcher's own words are never returned, because they name the session tree.
var ErrTransferRefused = errors.New("agent isolation: session transfer refused")

// ErrTransferBusy reports that the launcher refused a session transfer verb because the item or its session root is
// held by a unit, a launch or an earlier transfer (exit 126 with a busy reason). The verb changed nothing, but the
// holder may still finish, so the outcome of an earlier verb on the item is not settled by this answer.
var ErrTransferBusy = errors.New("agent isolation: session transfer busy")

// ErrTransferNotRun reports that the launcher could not run or was cut off before it answered.
var ErrTransferNotRun = errors.New("agent isolation: session transfer not run")

// ErrTransferAnswer reports that the launcher answered with something the transfer does not accept.
var ErrTransferAnswer = errors.New("agent isolation: session transfer answer is invalid")

// TransferSkipped counts the entries that session-export left out of the archive.
type TransferSkipped struct {
	Links    int64 `json:"links"`
	Special  int64 `json:"special"`
	Excluded int64 `json:"excluded"`
}

// TransferExport is the answer of session-export: the members and the content they carry, and the size and the
// digest of the archive the launcher wrote.
type TransferExport struct {
	Members int64           `json:"members"`
	Bytes   int64           `json:"bytes"`
	Archive int64           `json:"archive"`
	SHA256  string          `json:"sha256"`
	Skipped TransferSkipped `json:"skipped"`
}

// TransferImport is the answer of session-import: done for a fresh import, already for a repeat of the same
// archive, with the digest of the archive.
type TransferImport struct {
	Imported string `json:"imported"`
	SHA256   string `json:"sha256"`
}

// TransferRemove is the answer of session-remove: the parts it moved into quarantine, each "tree" or "journals".
// Absent reports that nothing was there, which is a success as well.
type TransferRemove struct {
	Removed []string
	Absent  bool
}

// transferRemoveAnswer is the JSON line of session-remove. The pointer tells a missing or null list from an empty one.
type transferRemoveAnswer struct {
	Removed *[]string `json:"removed"`
}

// SessionTransferContract reports whether the launcher has the session export, import and remove verbs. It is
// true only when the launcher prints exactly [sessionTransferMode] and exits 0. An older launcher refuses the
// probe with exit 126, which is false and not an error; any other failure is an error.
func (l *Launcher) SessionTransferContract(ctx context.Context) (bool, error) {
	out, _, err := l.runTransfer(ctx, sessionContractTimeout, "session-transfer-contract")
	if errors.Is(err, ErrTransferRefused) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return strings.TrimSuffix(string(out), "\n") == sessionTransferMode, nil
}

// Export packs the data of one session item into outFile through session-export. kind is "binding" or
// "work_session" (the launcher's work-session), ref is the binding id or the effective workspace key, deny names
// the providers whose content stays off the target ("claude" or "codex"), and maxBytes bounds the content. outFile
// must be an absolute path inside the host worker's transfer folder; the launcher checks the rest. The result is
// refused when the archive is empty or its digest is malformed.
func (l *Launcher) Export(ctx context.Context, kind, ref, outFile string, deny []string, maxBytes int64) (TransferExport, error) {
	args, err := transferArgs(kind, ref)
	if err != nil {
		return TransferExport{}, err
	}
	if !filepath.IsAbs(outFile) {
		return TransferExport{}, errors.New("agent isolation: session export path must be absolute")
	}
	if maxBytes < 1 || maxBytes > maxTransferContent {
		return TransferExport{}, errors.New("agent isolation: session export limit is out of range")
	}
	args = append(args, "--out", outFile)
	for _, provider := range deny {
		if provider != "claude" && provider != "codex" {
			return TransferExport{}, errors.New("agent isolation: session export denies an unknown provider")
		}
		args = append(args, "--deny", provider)
	}
	args = append(args, "--max-bytes", strconv.FormatInt(maxBytes, 10))
	out, _, err := l.runTransfer(ctx, sessionTransferTimeout, "session-export", args...)
	if err != nil {
		return TransferExport{}, err
	}
	var res TransferExport
	if err := decodeTransferAnswer(out, &res); err != nil {
		return TransferExport{}, err
	}
	if res.Archive < 1 || !transferv1.ValidDigest(res.SHA256) {
		return TransferExport{}, ErrTransferAnswer
	}
	return res, nil
}

// Import unpacks the archive inFile into the session item through session-import. inFile must be a file of the
// host worker in its transfer folder, and maxBytes bounds the content. The caller compares the returned digest
// with the one it expects; the launcher reports it as read from the file.
func (l *Launcher) Import(ctx context.Context, kind, ref, inFile string, maxBytes int64) (TransferImport, error) {
	args, err := transferArgs(kind, ref)
	if err != nil {
		return TransferImport{}, err
	}
	if !filepath.IsAbs(inFile) {
		return TransferImport{}, errors.New("agent isolation: session import path must be absolute")
	}
	if maxBytes < 1 || maxBytes > maxTransferContent {
		return TransferImport{}, errors.New("agent isolation: session import limit is out of range")
	}
	args = append(args, "--in", inFile, "--max-bytes", strconv.FormatInt(maxBytes, 10))
	out, _, err := l.runTransfer(ctx, sessionTransferTimeout, "session-import", args...)
	if err != nil {
		return TransferImport{}, err
	}
	var res TransferImport
	if err := decodeTransferAnswer(out, &res); err != nil {
		return TransferImport{}, err
	}
	if (res.Imported != "done" && res.Imported != "already") || !transferv1.ValidDigest(res.SHA256) {
		return TransferImport{}, ErrTransferAnswer
	}
	return res, nil
}

// Remove moves the session item of kind and ref into the launcher's quarantine through session-remove. An item
// that is not there is a success: the result then has Absent set.
func (l *Launcher) Remove(ctx context.Context, kind, ref string) (TransferRemove, error) {
	args, err := transferArgs(kind, ref)
	if err != nil {
		return TransferRemove{}, err
	}
	out, errOut, err := l.runTransfer(ctx, sessionTransferTimeout, "session-remove", args...)
	if err != nil {
		return TransferRemove{}, err
	}
	var res transferRemoveAnswer
	if err := decodeTransferAnswer(out, &res); err != nil {
		return TransferRemove{}, err
	}
	if res.Removed == nil {
		return TransferRemove{}, ErrTransferAnswer
	}
	parts := *res.Removed
	seen := map[string]bool{}
	for _, part := range parts {
		if (part != "tree" && part != "journals") || seen[part] {
			return TransferRemove{}, ErrTransferAnswer
		}
		seen[part] = true
	}
	if len(parts) == 0 {
		// The launcher moves nothing only when nothing is there, and then it says so on stderr.
		if !bytes.Contains(errOut, []byte(nothingThere)) {
			return TransferRemove{}, ErrTransferAnswer
		}
		return TransferRemove{Absent: true}, nil
	}
	return TransferRemove{Removed: parts}, nil
}

// transferArgs returns the arguments that name one session item: --kind and --id in the launcher's spelling.
func transferArgs(kind, ref string) ([]string, error) {
	var launcherKind string
	switch kind {
	case "binding":
		launcherKind = "binding"
	case "work_session":
		launcherKind = "work-session"
	default:
		return nil, errors.New("agent isolation: session transfer kind is unknown")
	}
	if ref == "" || len(ref) > 128 || ref[0] == '-' {
		return nil, errors.New("agent isolation: session transfer reference is invalid")
	}
	for i := range len(ref) {
		if ref[i] <= ' ' || ref[i] > '~' {
			return nil, errors.New("agent isolation: session transfer reference is invalid")
		}
	}
	return []string{"--kind", launcherKind, "--id", ref}, nil
}

// runTransfer runs one launcher verb through sudo with the launcher's own environment and working directory, and
// returns the bounded stdout and stderr. Exit 126 is [ErrTransferRefused]; other failures carry only the verb and
// the exit status. The launcher's stderr is never part of an error.
func (l *Launcher) runTransfer(ctx context.Context, timeout time.Duration, verb string, args ...string) (stdout, stderr []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	argv := append([]string{"-n", l.launcher, verb}, args...)
	cmd := exec.CommandContext(ctx, l.sudo, argv...) //nolint:gosec // deployment-configured sudo and launcher; the launcher validates every argument
	cmd.Env, cmd.Dir = []string{"PATH=/usr/bin:/bin"}, "/"
	cmd.WaitDelay = transferWaitDelay
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &outBuf, left: maxTransferOutput}
	cmd.Stderr = &limitedWriter{w: &errBuf, left: maxTransferOutput}
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, nil, fmt.Errorf("%w: %s stopped", ErrTransferNotRun, verb)
		}
		exit, ok := errors.AsType[*exec.ExitError](err)
		if !ok {
			return nil, nil, fmt.Errorf("%w: %s", ErrTransferNotRun, verb)
		}
		if exit.ExitCode() == transferRefused {
			if busyRefusal(errBuf.Bytes()) {
				return nil, nil, fmt.Errorf("%w: %s", ErrTransferBusy, verb)
			}
			return nil, nil, fmt.Errorf("%w: %s", ErrTransferRefused, verb)
		}
		return nil, nil, fmt.Errorf("agent isolation: session %s failed (exit %d)", verb, exit.ExitCode())
	}
	return outBuf.Bytes(), errBuf.Bytes(), nil
}

// busyRefusal reports whether the stderr of a refused verb names a busy holder of the item: a unit, a launch or an
// earlier transfer of this session root, or the launcher's capacity. Such a refusal changed nothing, and the holder may
// still finish. Only the category is read; the launcher's words never leave this package.
func busyRefusal(stderr []byte) bool {
	notices := [...]string{
		"a unit or a launch of this session root is live",
		"another launch of this session root is under way",
		"supervision capacity exhausted",
	}
	for _, notice := range notices {
		if bytes.Contains(stderr, []byte(notice)) {
			return true
		}
	}
	return false
}

// decodeTransferAnswer parses the one JSON line a transfer verb prints. The text of a bad answer is never
// returned, so a launcher's output cannot reach an error message.
func decodeTransferAnswer(raw []byte, v any) error {
	if err := json.Unmarshal(bytes.TrimSpace(raw), v); err != nil {
		return ErrTransferAnswer
	}
	return nil
}
