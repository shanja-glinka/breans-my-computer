package hostworker

import (
	"cmp"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
)

// The bounds of owner_skills in one attempt (D-251).
const (
	ownerSkillsListed           = 40
	ownerSkillsMatched          = 10
	ownerSkillDescriptionRunes  = 160
	ownerSkillReadsPerAttempt   = 3
	ownerSkillReadBytes         = 32 << 10
	ownerSkillAttemptBytes      = 48 << 10
	ownerSkillCopiesDir         = "skills"
	ownerSkillStagingDir        = "skill-copies"
	ownerSkillReadTries         = 2
	ownerSkillNameWeight        = 3
	ownerSkillExactWordRunes    = 3
	ownerSkillSharedStartRunes  = 4
	ownerSkillWordEndingRunes   = 2
	ownerSkillSmallestWordRunes = 2
)

// The codes of the refusals of owner_skills.
const (
	codeSkillNotFound     = "skill_not_found"
	codeSkillTooLarge     = "skill_too_large"
	codeSkillLimit        = "skill_limit"
	codeSkillsUnavailable = "skills_unavailable"
)

// ownerSkillRunNote tells the participant where the files of a skill lie and how its commands may run.
const ownerSkillRunNote = "The files of the skill are copied to folder for this run. Read them and run its commands only with your own shell in this run; work_tool does not run them."

// ownerSkillTextOnlyNote tells a participant without a work folder that it has the text alone.
const ownerSkillTextOnlyNote = "This run has no work folder, so only the text of the skill is available, not its files or commands."

// ownerSkillNoFilesNote tells the participant that the folder of the skill did not fit or could not be copied.
const ownerSkillNoFilesNote = "The files of the skill could not be copied for this run (too large, or not readable), so only its text is available. Do what the text allows without them."

// errOwnerSkillChanged means the text of a skill and its copied folder are not of one moment.
var errOwnerSkillChanged = errors.New("the skill changed while it was read")

// catalogHasRoleTool reports whether names is a participant catalog with work_tool, whichever version it is.
func catalogHasRoleTool(names []string) bool {
	_, known := workskillv1.IsCatalog(names)
	return known && slices.Contains(names, workskillv1.OperationTool)
}

// catalogHasOwnerSkills reports whether names is a participant catalog with owner_skills.
func catalogHasOwnerSkills(names []string) bool {
	_, known := workskillv1.IsCatalog(names)
	return known && slices.Contains(names, workskillv1.OperationOwnerSkills)
}

// startsOwnerSkills reports whether the tool server of this host can offer owner_skills.
func (w *Worker) startsOwnerSkills() bool {
	_, ok := w.cfg.WorkParticipantTools.(ports.WorkOptionsToolServerFactory)
	return ok
}

// servesOwnerSkills reports whether this computer announces the participant catalog with owner_skills for a CLI with features.
func (w *Worker) servesOwnerSkills(features []string) bool {
	return w.cfg.Personal && w.startsOwnerSkills() && w.skillsOfComputer() != nil && slices.Contains(features, workParticipantMCPFeature)
}

// skillsOfComputer returns the skills of this computer, or nil when it indexes none.
func (w *Worker) skillsOfComputer() *LocalSkills {
	w.localSkillsMu.Lock()
	defer w.localSkillsMu.Unlock()
	return w.localSkills
}

// ownerSkillReads serves owner_skills for one attempt: it reads the index and the files of this computer, counts what the attempt was
// given and owns the copies of the skill folders in the session of the turn. A skill stays unverified text: nothing of it becomes a tool
// of the role or runs outside the sandbox of the participant.
type ownerSkillReads struct {
	// local is nil when the skills are not served to this attempt; every call is then refused as unavailable.
	local *LocalSkills
	// session is the session folder the skill folders are copied into; empty for a turn without a work folder.
	session string

	start  sync.Once
	mu     sync.Mutex
	closed bool
	given  map[string]json.RawMessage
	bytes  int
}

// ownerSkillsFor returns the server of owner_skills for the attempt of env. Core offers the catalog only in a Work whose only person is the
// owner; an attempt that does not carry that confirmation gets no skill here either.
func (w *Worker) ownerSkillsFor(env ports.Envelope, ws *orch.WorkspaceProfile) *ownerSkillReads {
	r := &ownerSkillReads{given: map[string]json.RawMessage{}}
	if w.cfg.Personal && env.Payload.WorkAttempt != nil && env.Payload.WorkAttempt.Personal {
		r.local = w.skillsOfComputer()
	}
	if ws != nil && (ws.Mode == workbridgev1.WorkspaceRead || ws.Mode == workbridgev1.WorkspaceWrite) {
		r.session = roleToolTurnDir(ws)
	}
	return r
}

// OwnerSkills serves one call of owner_skills.
func (r *ownerSkillReads) OwnerSkills(ctx context.Context, call ports.WorkOwnerSkillsCall) ports.WorkParticipantResponse {
	if r.local != nil {
		first := false
		r.start.Do(func() {
			first = true
			r.local.refresh(ctx, true)
		})
		if !first {
			r.local.Refresh(ctx)
		}
	}
	var data json.RawMessage
	var refusal *ownerSkillRefusal
	if call.Action == "read" {
		data, refusal = r.read(strings.TrimSpace(call.Skill))
	} else {
		data, refusal = r.list(call.Words)
	}
	if refusal != nil {
		return ports.WorkParticipantResponse{
			RequestID: call.RequestID, Status: string(workskillv1.StatusRefused), Effect: string(workskillv1.EffectNone),
			Code: refusal.code, Message: refusal.message, Recovery: []string{refusal.recovery},
		}
	}
	return ports.WorkParticipantResponse{RequestID: call.RequestID, Status: string(workskillv1.StatusApplied), Effect: string(workskillv1.EffectNone), Data: data}
}

// ownerSkillRefusal is a refused call: its code, its reason and what to do next.
type ownerSkillRefusal struct{ code, message, recovery string }

func ownerSkillsUnavailable(message string) *ownerSkillRefusal {
	return &ownerSkillRefusal{codeSkillsUnavailable, message, "Work without a skill; this does not block the assignment."}
}

// installed returns the skills of the index in the order of their keys, the same skill installed twice only once; seen is false until a scan
// has found something or has seen every folder.
func (s *LocalSkills) installed() (skills []localSkill, seen bool) {
	skills, seen = s.Visible()
	type identity struct{ name, digest string }
	known := map[identity]bool{}
	skills = slices.DeleteFunc(skills, func(sk localSkill) bool {
		id := identity{sk.Name, sk.Digest}
		again := known[id]
		known[id] = true
		return again
	})
	return skills, seen
}

// list answers with every skill when they are few, with the best matches of words, or with their number and a request for words.
func (r *ownerSkillReads) list(words string) (json.RawMessage, *ownerSkillRefusal) {
	if r.local == nil {
		return nil, ownerSkillsUnavailable("The skills of the owner are not available in this run.")
	}
	skills, seen := r.local.installed()
	if !seen {
		return nil, ownerSkillsUnavailable("The computer has not finished looking for the skills of the owner yet.")
	}
	type entry struct {
		Skill       string `json:"skill"`
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
	}
	out := struct {
		Total  int     `json:"total"`
		Skills []entry `json:"skills"`
		Note   string  `json:"note"`
	}{Total: len(skills), Skills: []entry{}, Note: "Read the one that fits the task with action=read. If none fits, work without a skill."}
	query := skillWords(words)
	switch {
	case len(query) > 0:
		skills = matchSkills(skills, query)
		if len(skills) == 0 {
			out.Note = "No skill matches. Skill names are often in English: try other words once, or work without a skill."
		}
	case len(skills) == 0:
		out.Note = "The owner keeps no skills on this computer. Work without a skill."
	case len(skills) > ownerSkillsListed:
		skills = nil
		out.Note = "There are too many skills to list. Call list again with words: two or three words of the task, in English too when the task is in another language."
	}
	for _, sk := range skills {
		out.Skills = append(out.Skills, entry{sk.Key, sk.Name, clipRunes(sk.Description, ownerSkillDescriptionRunes)})
	}
	return ownerSkillData(out)
}

// read hands over the text of one skill within the bounds of the attempt and copies its folder when the turn has a work folder. The calls of
// an attempt are served one at a time, so parallel ones never pass a bound together; a skill already given is given again as it was.
func (r *ownerSkillReads) read(key string) (json.RawMessage, *ownerSkillRefusal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.local == nil || r.closed {
		return nil, ownerSkillsUnavailable("The skills of the owner are not available in this run.")
	}
	if _, _, visible := r.local.visibleSkill(key); !visible {
		return nil, &ownerSkillRefusal{codeSkillNotFound, "This skill is unavailable or turned off.", "List the available skills again or work without it."}
	}
	if given, ok := r.given[key]; ok {
		return given, nil
	}
	const other = "Follow a skill you have already read, or work without one."
	if len(r.given) >= ownerSkillReadsPerAttempt {
		return nil, &ownerSkillRefusal{codeSkillLimit, fmt.Sprintf("This run has already read %d skills, which is the limit.", ownerSkillReadsPerAttempt), other}
	}
	var text, folder, note string
	err := errOwnerSkillChanged
	for try := 0; try < ownerSkillReadTries && errors.Is(err, errOwnerSkillChanged); try++ {
		var digest string
		if text, _, digest, err = r.local.readLocal(key); err != nil {
			return nil, &ownerSkillRefusal{codeSkillNotFound, "There is no such skill on this computer now.", "Call owner_skills with action=list and copy the exact skill key, or work without a skill."}
		}
		if len(text) > ownerSkillReadBytes {
			return nil, &ownerSkillRefusal{codeSkillTooLarge, fmt.Sprintf("The text of this skill is %d KB; a run reads a skill of up to %d KB.", (len(text)+1023)>>10, ownerSkillReadBytes>>10), "Choose another skill or work without one."}
		}
		if r.bytes+len(text) > ownerSkillAttemptBytes {
			return nil, &ownerSkillRefusal{codeSkillLimit, fmt.Sprintf("This skill does not fit: the skills one run reads may hold %d KB together.", ownerSkillAttemptBytes>>10), other}
		}
		folder, note, err = r.copyFolder(key, digest)
	}
	if err != nil {
		return nil, ownerSkillsUnavailable("The skill is being changed on the computer right now, so it was not read.")
	}
	data, refusal := ownerSkillData(struct {
		Skill  string `json:"skill"`
		Name   string `json:"name"`
		Trust  string `json:"trust"`
		Folder string `json:"folder,omitempty"`
		Files  string `json:"files"`
		Text   string `json:"text"`
	}{key, r.local.skillName(key), skillNoteUntrusted, folder, note, text})
	if refusal != nil {
		return nil, refusal
	}
	r.given[key] = data
	r.bytes += len(text)
	return data, nil
}

// copyFolder copies the folder of the skill named by key into the session of the turn and returns its place with the note about its files. A
// folder that cannot be copied leaves the text alone, said in the note; the error is [errOwnerSkillChanged] when the copied SKILL.md is not the
// text with digest.
func (r *ownerSkillReads) copyFolder(key, digest string) (folder, note string, err error) {
	if r.session == "" {
		return "", ownerSkillTextOnlyNote, nil
	}
	src, name, err := r.local.openSkill(key)
	if err != nil {
		return "", "", errOwnerSkillChanged
	}
	defer src.Close() //nolint:errcheck // read-only
	// The participant writes in its session while this runs, so the folder is copied beside the session, where the sandbox does not reach.
	staging := filepath.Join(filepath.Dir(r.session), ownerSkillStagingDir)
	defer os.RemoveAll(staging) //nolint:errcheck // the next start of a turn removes what is left
	_ = os.RemoveAll(staging)
	tree, err := copySkillTree(src, filepath.Join(staging, key))
	if err != nil {
		return "", ownerSkillNoFilesNote, nil //nolint:nilerr // the text is still good, and the note says the files are missing
	}
	if "sha256:"+hex.EncodeToString(tree.sums[name]) != digest {
		return "", "", errOwnerSkillChanged
	}
	if err := moveSkillCopy(staging, r.session, key); err != nil {
		return "", ownerSkillNoFilesNote, nil //nolint:nilerr // as above
	}
	return filepath.Join(r.session, ownerSkillCopiesDir, key), ownerSkillRunNote, nil
}

// moveSkillCopy moves the folder key of staging into the skills folder of session. Both ends are held open and the skills folder is opened
// inside the session, so a link the participant puts in its place cannot lead the move out of the session.
func moveSkillCopy(staging, session, key string) error {
	area, err := os.OpenRoot(session)
	if err != nil {
		return err
	}
	defer area.Close() //nolint:errcheck // nothing was written through it
	if err := area.MkdirAll(ownerSkillCopiesDir, 0o700); err != nil {
		return err
	}
	copies, err := area.OpenRoot(ownerSkillCopiesDir)
	if err != nil {
		return err
	}
	defer copies.Close() //nolint:errcheck // nothing was written through it
	if err := copies.RemoveAll(key); err != nil {
		return err
	}
	to, err := copies.Open(".")
	if err != nil {
		return err
	}
	defer to.Close() //nolint:errcheck // a folder
	source, err := os.OpenRoot(staging)
	if err != nil {
		return err
	}
	defer source.Close() //nolint:errcheck // nothing was written through it
	from, err := source.Open(".")
	if err != nil {
		return err
	}
	defer from.Close() //nolint:errcheck // a folder
	return unix.Renameat(int(from.Fd()), key, int(to.Fd()), key)
}

// close ends the reads of the attempt; ended says its CLI has provably stopped, and the copies then go.
func (r *ownerSkillReads) close(ended bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	if ended {
		removeSkillCopies(r.session)
	}
}

// removeSkillCopies removes the copies of the skill folders of an ended turn from session, and nothing else there. The session of a task
// outlives a turn, so a later turn, which may be one with other people, never finds them.
func removeSkillCopies(session string) {
	if session == "" {
		return
	}
	_ = os.RemoveAll(filepath.Join(filepath.Dir(session), ownerSkillStagingDir))
	area, err := os.OpenRoot(session)
	if err != nil {
		return
	}
	defer area.Close() //nolint:errcheck // only removals
	dir, err := area.Open(ownerSkillCopiesDir)
	if err != nil {
		return
	}
	names, _ := dir.Readdirnames(-1)
	_ = dir.Close()
	for _, name := range names {
		if isLocalSkillKey(name) {
			_ = area.RemoveAll(path.Join(ownerSkillCopiesDir, name))
		}
	}
	_ = area.Remove(ownerSkillCopiesDir) // stays when the participant keeps its own files there
}

// isLocalSkillKey reports whether name has the form of a key of [localSkillKey].
func isLocalSkillKey(name string) bool {
	return len(name) == 24 && strings.Trim(name, "0123456789abcdef") == ""
}

// ownerSkillData renders v for the participant with the image text guard every read result passes.
func ownerSkillData(v any) (json.RawMessage, *ownerSkillRefusal) {
	result := sanitizedSkillResult(v)
	if !result.Success {
		return nil, ownerSkillsUnavailable("The skill could not be shown.")
	}
	return json.RawMessage(result.Text), nil
}

// clipRunes cuts s to at most n characters, the mark of the cut included.
func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:n-1])) + "…"
}

// skillWords are the words of s for a search, in lower case and without single letters.
func skillWords(s string) []string {
	words := strings.FieldsFunc(strings.ReplaceAll(strings.ToLower(s), "ё", "е"), func(c rune) bool { return !unicode.IsLetter(c) && !unicode.IsDigit(c) })
	return slices.DeleteFunc(words, func(word string) bool { return utf8.RuneCountInString(word) < ownerSkillSmallestWordRunes })
}

// matchSkills returns the skills that match query best: a word found in the name counts three times one found in the description.
func matchSkills(skills []localSkill, query []string) []localSkill {
	type match struct {
		skill localSkill
		score int
	}
	var found []match
	for _, sk := range skills {
		name, description := skillWords(sk.Name), skillWords(sk.Description)
		score := 0
		for _, word := range query {
			same := func(other string) bool { return sameWordStart(word, other) }
			if slices.ContainsFunc(name, same) {
				score += ownerSkillNameWeight
			}
			if slices.ContainsFunc(description, same) {
				score++
			}
		}
		if score > 0 {
			found = append(found, match{sk, score})
		}
	}
	slices.SortStableFunc(found, func(a, b match) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.skill.Name, b.skill.Name))
	})
	out := make([]localSkill, 0, ownerSkillsMatched)
	for _, m := range found[:min(len(found), ownerSkillsMatched)] {
		out = append(out, m.skill)
	}
	return out
}

// sameWordStart reports whether other begins with word, or both share their start and differ only in a short ending, as the forms of one word do.
// A word of up to three letters must be the same word: it begins too many others.
func sameWordStart(word, other string) bool {
	a, b := []rune(word), []rune(other)
	if len(a) <= ownerSkillExactWordRunes {
		return word == other
	}
	shared := 0
	for shared < min(len(a), len(b)) && a[shared] == b[shared] {
		shared++
	}
	return shared == len(a) || shared >= ownerSkillSharedStartRunes && len(a)-shared <= ownerSkillWordEndingRunes && len(b)-shared <= ownerSkillWordEndingRunes
}
