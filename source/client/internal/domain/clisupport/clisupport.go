// Package clisupport is the single registry of the provider CLI versions the
// product runs and reads (D-152, D-172). Every check of a CLI version — the
// adapters' probes, the session journal parser, the answer passport, the
// cross-person gate and the host installation — takes its numbers from here.
//
// A CLI is supported as a range "from .. to" (D-172): any stable version in the
// range runs, on the owner's computer and on the platform host alike, and a
// release build installs the newest one of the range. The versions the
// adapters, journals and deny profiles were actually checked on stay listed
// separately: what is not checked is not trusted as evidence (the answer
// passport, resume across models, the cross-person gate degrade or refuse), and
// a new version is added to those lists after it was checked with the tools in
// projects/ops/cli-versions.
package clisupport

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
)

// IsClaudeWorkExecutable identifies the explicitly selected personal profile launcher: claude-work or one of its numbered
// variants (claude-work-2), which share the profile directory ~/.claude-work and choose their sign-in inside the launcher.
func IsClaudeWorkExecutable(path string) bool {
	name := filepath.Base(path)
	if name == "claude-work" {
		return true
	}
	n, ok := strings.CutPrefix(name, "claude-work-")
	return ok && decimal(n)
}

// decimal reports whether s is a non-empty run of ASCII decimal digits (no sign, no space).
func decimal(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Executor names of the two provider CLIs.
const (
	Claude = "claude"
	Codex  = "codex"
)

// ClaudeFrom is the first supported Claude Code version (D-172 п. 1). personal-feed.sh reads the Claude and Codex range
// constants by name (one const per line) to key its manifest cache.
const ClaudeFrom = "2.1.337"

// ClaudeTo is the last supported Claude Code version; empty, the major version of ClaudeFrom has no upper bound.
const ClaudeTo = ""

// CodexFrom is the first supported Codex version (D-172 п. 1).
const CodexFrom = "0.174.0"

// CodexTo is the last supported Codex version; empty, the major version of CodexFrom has no upper bound.
const CodexTo = ""

// ClaudeChecked is the newest Claude Code version the adapter, journals and profiles were checked on (D-152 п. 3).
// It is not a pin: a release build installs the newest version of the range.
const ClaudeChecked = "2.1.353"

// CodexChecked is the newest Codex version the adapter, journals and profiles were checked on (D-152 п. 3).
// It is not a pin: a release build installs the newest version of the range.
const CodexChecked = "0.179.0"

// Range is the supported range of one CLI (D-172 п. 1): every stable x.y.z version from From up to To. An empty To
// leaves the range open inside the major version of From; a version of another major version needs a To that names it.
type Range struct {
	// From is the first supported version.
	From string
	// To is the last supported version; empty for no upper bound inside the major version of From.
	To string
}

// Contains reports whether version is a stable x.y.z version inside the range; a prerelease or a malformed number is not.
func (r Range) Contains(version string) bool {
	v, ok := parse(version)
	from, okFrom := parse(r.From)
	if !ok || !okFrom || before(v, from) {
		return false
	}
	if r.To == "" {
		return v[0] == from[0]
	}
	to, okTo := parse(r.To)
	return okTo && !before(to, v)
}

// Spec is the range as an npm semver range, for the manual command and for the build host: ">=2.1.325 <3.0.0" while the
// range is open, ">=2.1.325 <=2.1.400" when it has a last version.
func (r Range) Spec() string {
	if r.To != "" {
		return ">=" + r.From + " <=" + r.To
	}
	from, ok := parse(r.From)
	if !ok {
		return ">=" + r.From
	}
	return ">=" + r.From + " <" + strconv.Itoa(from[0]+1) + ".0.0"
}

// before reports whether a is an older version than b.
func before(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// entry is the support record of one CLI.
type entry struct {
	// rng is the supported range: any stable version inside it may run (D-172 п. 1).
	rng Range
	// checked are the versions the adapter and its probes were checked on, oldest first; the last is the newest one.
	checked []string
	// journals are the versions whose session journals the parser reads with a verified format: the checked ones,
	// the older formats of sessions that still continue their journals, and — by the range — a newer version
	// (D-172 п. 3).
	journals []string
	// journalPrefixes are version prefixes whose journals keep a format of journals (Codex 0.160.x).
	journalPrefixes []string
	// runtime are the older journal versions whose explicit model and effort are evidence of a turn's runtime; a version
	// inside the range is evidence by the range, because the readers take only explicit, exactly shaped values.
	runtime []string
	// modelOnly are the journal versions whose model, but not effort, is evidence (Claude before 2.1.293).
	modelOnly []string
	// crossPerson are the older versions whose deny profile for a cross-person run was checked by hand (D-92 п. 8); a
	// version inside the range runs the same profile by the range (D-172 п. 4).
	crossPerson []string
	// resumeFrom is the first version verified to resume a native session with a different model; every version of
	// the range from it on resumes (D-172 п. 4).
	resumeFrom string
	// liveFrom is the first version checked to serve a live assistant session (IMPL-083 F12, Ф1b): long-lived threads, inputs
	// into a running turn, host tools with a stable call id and the client id of an input in the CLI's own history. Every
	// version of the range from it on serves one (D-190).
	liveFrom string
}

// entryOf is the support record of executor; the zero entry for an unknown executor.
func entryOf(executor string) entry {
	switch executor {
	case Claude:
		return entry{
			rng:       Range{From: ClaudeFrom, To: ClaudeTo},
			checked:   []string{"2.1.325", "2.1.326", "2.1.331", "2.1.335", "2.1.337", ClaudeChecked},
			journals:  []string{"2.1.285", "2.1.289", "2.1.293", "2.1.325", "2.1.326", "2.1.331", "2.1.335", "2.1.337", ClaudeChecked},
			runtime:   []string{"2.1.293", "2.1.325", "2.1.326", "2.1.331", "2.1.335", "2.1.337", ClaudeChecked},
			modelOnly: []string{"2.1.285", "2.1.289"},
			// The deny profile was checked on 2.1.293 (IMPL-059 B13); the versions of D-152 are not checked yet.
			crossPerson: []string{"2.1.293"},
			// Verified 18 Nov 2026 on Viena with the stand's login: `claude --resume <id> --model <successor>` of 2.1.326, both
			// in print mode and in the interactive TUI, continued the session with its history. 2.1.325 is installed nowhere to
			// check it, so it keeps the honest fresh start.
			resumeFrom: "2.1.326",
			// Checked 5 Dec 2026 on Claude Code 2.1.333 and 2.1.337 (IMPL-083 Ф1b): -p with stream-json input and output keeps one
			// session, an input written during a turn joins it (command_lifecycle started), MCP tools/call carries
			// _meta["claudecode/toolUseId"], and the session journal keeps the input's uuid.
			liveFrom: "2.1.337",
		}
	case Codex:
		return entry{
			rng:             Range{From: CodexFrom, To: CodexTo},
			checked:         []string{"0.168.0", "0.169.0", "0.172.0", "0.173.0", "0.174.0", CodexChecked},
			journals:        []string{"0.159.2", "0.161.0", "0.168.0", "0.169.0", "0.172.0", "0.173.0", "0.174.0", CodexChecked},
			journalPrefixes: []string{"0.160."},
			runtime:         []string{"0.161.0", "0.168.0", "0.169.0", "0.172.0", "0.173.0", "0.174.0", CodexChecked},
			// The deny profile was checked on 0.161.0 (IMPL-059 B13); the versions of D-152 are not checked yet.
			crossPerson: []string{"0.161.0"},
			// Verified 18 Nov 2026: the interactive `codex resume <id> … -m` of 0.168.0 and 0.169.0 continued a thread of a retired
			// model on both successors of D-159 with its history (D-160 п. 5).
			resumeFrom: "0.168.0",
			// Checked 5 Dec 2026 on codex-cli 0.174.0 (IMPL-083): thread/start with dynamicTools and a per-thread MCP server,
			// turn/steer into a running turn, item/tool/call with thread, turn and call ids, thread/items/list with clientId.
			liveFrom: "0.174.0",
		}
	}
	return entry{}
}

// Exact versions of the in-process adapters allowed to serve a protected loop.
// Neither is a CLI to install, upgrade or resume from a provider journal.
const (
	GeminiSDK   = "1.85.0"
	DeepSeekSDK = "3.111.0"
)

// AppServer reports whether version of executor serves the live assistant session of IMPL-083: a version of the range from
// the first one checked for it (a host announces the loop capability only for these versions, D-152 п. 2, D-190).
func AppServer(executor, version string) bool {
	switch executor {
	case wire.KeyProviderGemini:
		return version == GeminiSDK
	case wire.KeyProviderDeepSeek:
		return version == DeepSeekSDK
	}
	e := entryOf(executor)
	v, ok := parse(version)
	from, okFrom := parse(e.liveFrom)
	return ok && okFrom && e.rng.Contains(version) && !before(v, from)
}

// Install is the newest version of executor the registry was checked on; "" for an unknown executor. It names a
// version for labels, fakes and the fallback report of a host without a signed list; it does not say what a build
// installs: the release build installs the newest version of [RangeOf] (cmd/personalclis, D-172 п. 2).
func Install(executor string) string {
	if c := entryOf(executor).checked; len(c) > 0 {
		return c[len(c)-1]
	}
	return ""
}

// Known reports whether executor is one of the provider CLIs the product supports (D-173: the list a personal computer's
// providers are chosen from; Gemini, DeepSeek and others join it here).
func Known(executor string) bool { return Install(executor) != "" }

// RangeOf is the supported range of executor; the zero range for an unknown executor, which contains no version.
func RangeOf(executor string) Range { return entryOf(executor).rng }

// Minimum is the first supported version of executor; "" for an unknown executor.
func Minimum(executor string) string { return entryOf(executor).rng.From }

// IsRunnable reports whether version of executor is inside its supported range, for the platform host and the
// owner's computer alike (D-172 п. 1).
func IsRunnable(executor, version string) bool { return entryOf(executor).rng.Contains(version) }

// Candidates picks from versions the stable ones inside the range of executor, newest first: the first is what a
// release build installs (D-172 п. 2). Prereleases, malformed numbers and repeated entries are dropped.
func Candidates(executor string, versions []string) []string {
	r := entryOf(executor).rng
	out := make([]string, 0, len(versions))
	for _, v := range versions {
		if r.Contains(v) && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		pa, _ := parse(a)
		pb, _ := parse(b)
		switch {
		case before(pb, pa):
			return -1
		case before(pa, pb):
			return 1
		}
		return 0
	})
	return out
}

// JournalReadable reports whether the session journal of executor written by version is read. The journals of the
// checked versions and of the older formats are listed; a version inside the supported range is read by the same
// parser (D-172 п. 3): the parser takes only the exact entry types it knows and skips the rest, and the evidence of
// a turn's runtime is taken only from explicit values of the exact shape ([RuntimeEvidence]), so a changed format of a
// newer version loses evidence, not truth.
func JournalReadable(executor, version string) bool {
	e := entryOf(executor)
	if slices.Contains(e.journals, version) || e.rng.Contains(version) {
		return true
	}
	for _, p := range e.journalPrefixes {
		if strings.HasPrefix(version, p) {
			return true
		}
	}
	return false
}

// RuntimeEvidence reports whether a journal of executor written by version records the model and effort of a turn
// explicitly enough to stand as evidence of its runtime: the listed older versions and every version of the supported
// range (D-172 п. 4). The protection is the reader's, not a list of versions: it records only explicit values of the
// exact record shape (the settings event of Codex, the model and effort fields of Claude's assistant entry), drops
// them on a conflict, and a journal without such a record gives no evidence.
func RuntimeEvidence(executor, version string) bool {
	e := entryOf(executor)
	return slices.Contains(e.runtime, version) || e.rng.Contains(version)
}

// ModelOnlyEvidence reports whether a journal of executor written by version records the model of a turn, but not its
// effort, as evidence.
func ModelOnlyEvidence(executor, version string) bool {
	return slices.Contains(entryOf(executor).modelOnly, version)
}

// ResumeAcrossModels reports whether the CLI version resumes a native session with a different model: every version of
// the range from the first verified one (D-172 п. 4).
func ResumeAcrossModels(executor, version string) bool {
	e := entryOf(executor)
	v, ok := parse(version)
	from, okFrom := parse(e.resumeFrom)
	return ok && okFrom && e.rng.Contains(version) && !before(v, from)
}

// CrossPersonSafe reports whether the deny profile for a cross-person run applies to the CLI version: the listed older
// versions checked by hand and every version of the supported range (D-172 п. 4). The protection is the profile
// itself, applied by the adapter to every such run, not a list of versions: a version that does not honour it fails
// the run, and a host announces the capability only when its configuration turns it on (cmd/hostworker).
func CrossPersonSafe(executor, version string) bool {
	e := entryOf(executor)
	return version != "" && (slices.Contains(e.crossPerson, version) || e.rng.Contains(version))
}

// Block names why executor at actual version may not run, or "" when it may: a version inside the supported range runs
// on the platform host and on the owner's own computer alike (D-172 п. 1). Outside it the platform host reports an
// unverified version; the owner's computer gets the words that tell the owner what to do.
func Block(executor, actual string, ownComputer bool) string {
	r := RangeOf(executor)
	if r.Contains(actual) {
		return ""
	}
	if !ownComputer {
		return "unverified " + executor + " version " + actual
	}
	switch {
	case compare(actual, r.From) == older:
		return "обновите " + executor + " до ≥ " + r.From + " (установлена " + actual + ")"
	case r.To != "" && compare(actual, r.To) == newer:
		return executor + " " + actual + " новее поддерживаемой: нужна версия не выше " + r.To
	default:
		return executor + " " + actual + " не поддерживается: нужна версия ≥ " + r.From + " той же мажорной версии"
	}
}

// Verified is the version a probe reports as checked for executor at actual: actual itself when the adapter was checked
// on exactly it, otherwise the newest version it was checked on. A newer version inside the range runs, but is not
// reported as checked.
func Verified(executor, actual string) string {
	if slices.Contains(entryOf(executor).checked, actual) {
		return actual
	}
	return Install(executor)
}

// order is how a version compares with another of the same major version.
type order int

const (
	unsupported order = iota
	same
	newer
	older
)

// compare places actual against base: unsupported when either is not x.y.z or the major versions differ.
func compare(actual, base string) order {
	a, okA := parse(actual)
	b, okB := parse(base)
	if !okA || !okB || a[0] != b[0] {
		return unsupported
	}
	for i := 1; i < 3; i++ {
		if a[i] != b[i] {
			if a[i] > b[i] {
				return newer
			}
			return older
		}
	}
	return same
}

// parse reads x.y.z with non-negative decimal parts and no leading zeros.
func parse(v string) ([3]int, bool) {
	var out [3]int
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, part := range parts {
		if !decimal(part) || (len(part) > 1 && part[0] == '0') {
			return out, false
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
