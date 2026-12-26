package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/loopv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/skillcatalogv1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/toolv1"
)

func skillTestDirs(paths ...string) []LocalSkillRoot {
	dirs := make([]LocalSkillRoot, len(paths))
	for i, path := range paths {
		dirs[i] = LocalSkillRoot{Path: path, Origin: "codex"}
	}
	return dirs
}

func skillTestRoots(paths ...string) func() ([]LocalSkillRoot, bool) {
	return func() ([]LocalSkillRoot, bool) { return skillTestDirs(paths...), true }
}

func localSkillsWithPermission(paths ...string) *LocalSkills {
	local := NewLocalSkills(LocalSkillsConfig{Roots: skillTestRoots(paths...), Sink: &fakeSkillSink{off: []string{}}})
	local.confirmSwitches([]string{})
	return local
}

// writeSkill writes a SKILL.md under dir.
func writeSkill(t *testing.T, dir, text string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, LocalSkillFile), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

// fakeSkillSink is a catalog that applies the protocol the way Core does: deltas on its version, full scans replace the list.
type fakeSkillSink struct {
	off     []string
	version int64
	skills  map[string]string
	staged  map[string]string
	scan    string
	parts   []skillcatalogv1.ComputerReport
	needAll bool
}

func (f *fakeSkillSink) SyncSkills(_ context.Context, r skillcatalogv1.ComputerReport) (skillcatalogv1.ComputerSyncResponse, error) {
	f.parts = append(f.parts, r)
	if f.skills == nil {
		f.skills = map[string]string{}
	}
	switch {
	case r.Reset:
		f.scan, f.staged, f.needAll = r.ScanID, map[string]string{}, false
	case r.ScanID != "":
		if r.ScanID != f.scan {
			return skillcatalogv1.ComputerSyncResponse{Status: skillcatalogv1.SyncNeedFull}, nil
		}
	case f.needAll || r.Base != f.version:
		return skillcatalogv1.ComputerSyncResponse{Status: skillcatalogv1.SyncNeedFull}, nil
	}
	target := f.skills
	if r.ScanID != "" {
		target = f.staged
	}
	for _, u := range r.Upserts {
		target[u.Key] = u.Name
	}
	for _, k := range r.Removes {
		delete(target, k)
	}
	if r.Done {
		f.skills, f.scan = f.staged, ""
	}
	if r.Done || r.ScanID == "" && (len(r.Upserts) > 0 || len(r.Removes) > 0) {
		f.version++
	}
	return skillcatalogv1.ComputerSyncResponse{Status: skillcatalogv1.SyncApplied, Version: f.version, Skills: len(f.skills), Off: f.off}, nil
}

func TestLocalSkillsDiscoverReadAndContainment(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, ".claude-work", "skills")
	writeSkill(t, filepath.Join(root, "xlsx"), "---\nname: xlsx\ndescription: >\n  Build Excel\n  workbooks.\ntags: [excel, sheets]\n---\nUse openpyxl.\n")
	writeSkill(t, filepath.Join(root, "plain"), "# Plain\nNo header.\n")
	writeSkill(t, filepath.Join(root, "deep", "a", "b", "c", "d", "too-deep"), "---\nname: deep\n---\n")
	writeSkill(t, filepath.Join(root, "big"), "---\nname: big\n---\n"+strings.Repeat("x", localSkillMaxFileBytes))
	// A link inside the folders is followed; a link that leads out of them is not.
	shared := filepath.Join(home, ".codex", "skills")
	writeSkill(t, filepath.Join(shared, "docx"), "---\nname: docx\ndescription: Word files.\n---\n")
	outside := filepath.Join(home, "secret")
	writeSkill(t, outside, "---\nname: outside\n---\n")
	if err := os.Symlink(filepath.Join(shared, "docx"), filepath.Join(root, "docx-link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "outside-link")); err != nil {
		t.Fatal(err)
	}
	skills := localSkillsWithPermission(root, shared, filepath.Join(home, "missing"))
	found, _ := skills.scan(context.Background())
	names := map[string]localSkill{}
	for _, s := range found {
		names[s.Name] = s
	}
	x, ok := names["xlsx"]
	if !ok || x.Description != "Build Excel workbooks." || !strings.HasPrefix(x.Digest, "sha256:") {
		t.Fatalf("the header is read: %+v", x)
	}
	if _, ok := names["plain"]; !ok {
		t.Fatalf("a skill without a header is named by its folder: %v", names)
	}
	for _, name := range []string{"deep", "big", "outside"} {
		if _, ok := names[name]; ok {
			t.Fatalf("%s is not indexed: %v", name, names)
		}
	}
	if len(found) != 4 { // xlsx, plain, docx through its folder and through the link
		t.Fatalf("found %d skills: %v", len(found), names)
	}
	text, dir, digest, err := skills.readLocal(x.Key)
	if err != nil || !strings.Contains(text, "openpyxl") || dir != filepath.Join(root, "xlsx") && !strings.HasSuffix(dir, filepath.Join("skills", "xlsx")) || digest != x.Digest {
		t.Fatalf("read: %q %q %v", dir, digest, err)
	}
	// The file replaced by a link out of the folders is refused at the read.
	file := filepath.Join(root, "xlsx", LocalSkillFile)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, LocalSkillFile), file); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := skills.readLocal(x.Key); err == nil {
		t.Fatal("a SKILL.md replaced by a link is not read")
	}
	select {
	case <-skills.wake:
	default:
		t.Fatal("a changed skill asks for a scan")
	}
}

func TestLocalSkillsSyncFullDeltaAndNeedFull(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, "a"), "---\nname: a\n---\n")
	writeSkill(t, filepath.Join(root, "b"), "---\nname: b\n---\n")
	sink := &fakeSkillSink{}
	state := filepath.Join(t.TempDir(), "sync.json")
	cfg := LocalSkillsConfig{Roots: skillTestRoots(root), Sink: sink, StatePath: state}
	ctx := context.Background()
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(sink.skills) != 2 || !sink.parts[0].Reset || !sink.parts[len(sink.parts)-1].Done {
		t.Fatalf("the first report is the whole list: %+v %v", sink.parts, err)
	}
	// A restart sends only the change, on the version it kept.
	if err := os.RemoveAll(filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}
	writeSkill(t, filepath.Join(root, "c"), "---\nname: c\n---\n")
	sink.parts = nil
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(sink.parts) != 1 || sink.parts[0].Reset || len(sink.parts[0].Upserts) != 1 || len(sink.parts[0].Removes) != 1 {
		t.Fatalf("a delta: %+v %v", sink.parts, err)
	}
	if sink.skills[sink.parts[0].Upserts[0].Key] != "c" || len(sink.skills) != 2 {
		t.Fatalf("the catalog holds a and c: %v", sink.skills)
	}
	// The catalog lost the computer's list: the delta is refused and the whole list follows.
	sink.needAll, sink.parts = true, nil
	writeSkill(t, filepath.Join(root, "d"), "---\nname: d\n---\n")
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(sink.skills) != 3 || !sink.parts[len(sink.parts)-1].Done {
		t.Fatalf("need_full falls back to the whole list: %+v %v", sink.parts, err)
	}
}

func TestLocalSkillsIncompleteScanKeepsWhatItDidNotReach(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, "a"), "---\nname: a\n---\n")
	writeSkill(t, filepath.Join(root, "b"), "---\nname: b\n---\n")
	clock := time.Now()
	s := NewLocalSkills(LocalSkillsConfig{Roots: skillTestRoots(root), Now: func() time.Time { return clock }})
	if got, _ := s.scan(context.Background()); len(got) != 2 {
		t.Fatalf("first scan: %d", len(got))
	}
	// Every later look at the clock is past the budget: the scan stops at once and keeps the skills it did not verify.
	calls := 0
	s.cfg.Now = func() time.Time {
		calls++
		if calls == 1 {
			return clock
		}
		return clock.Add(time.Hour)
	}
	if got, complete := s.scan(context.Background()); len(got) != 2 || complete {
		t.Fatalf("an interrupted scan keeps the last state: %d %v", len(got), s.index.complete)
	}
}

// A skill folder that discovery could not list is not an absence: the skills found there before stay, and only a complete discovery
// removes them (IMPL-085 review F09).
func TestLocalSkillsIncompleteDiscoveryRemovesNothing(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	writeSkill(t, filepath.Join(first, "a"), "---\nname: a\n---\n")
	writeSkill(t, filepath.Join(second, "b"), "---\nname: b\n---\n")
	sink := &fakeSkillSink{}
	roots, complete := []string{first, second}, true
	cfg := LocalSkillsConfig{Roots: func() ([]LocalSkillRoot, bool) { return skillTestDirs(roots...), complete }, Sink: sink, StatePath: filepath.Join(t.TempDir(), "sync.json")}
	ctx := context.Background()
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(sink.skills) != 2 {
		t.Fatalf("first report: %v %v", sink.skills, err)
	}
	// The listing that found the second folder failed: a restart does not remove b.
	roots, complete = []string{first}, false
	sink.parts = nil
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(sink.skills) != 2 {
		t.Fatalf("an incomplete discovery removed a skill: %v %+v %v", sink.skills, sink.parts, err)
	}
	// A complete discovery without the folder establishes that b is gone.
	complete = true
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(sink.skills) != 1 {
		t.Fatalf("a complete discovery keeps a gone skill: %v %v", sink.skills, err)
	}
}

// hasReset reports whether a whole list was started.
func hasReset(parts []skillcatalogv1.ComputerReport) bool {
	for _, p := range parts {
		if p.Reset {
			return true
		}
	}
	return false
}

// A host that lost what the catalog acknowledged and cannot see every skill folder never sends the whole list: it would sweep from
// the catalog the skills it could not verify. An empty catalog gets what the scan found, without removals (IMPL-085 review F09,
// round 4).
func TestLocalSkillsIncompleteScanWithoutStateNeverReplaces(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	writeSkill(t, filepath.Join(first, "a"), "---\nname: a\n---\n")
	writeSkill(t, filepath.Join(second, "b"), "---\nname: b\n---\n")
	sink := &fakeSkillSink{}
	statePath := filepath.Join(t.TempDir(), "sync.json")
	roots, complete := []string{first, second}, true
	cfg := LocalSkillsConfig{Roots: func() ([]LocalSkillRoot, bool) { return skillTestDirs(roots...), complete }, Sink: sink, StatePath: statePath}
	ctx := context.Background()
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(sink.skills) != 2 {
		t.Fatalf("first report: %v %v", sink.skills, err)
	}
	// The host lost its acknowledged state, and discovery misses the second folder: b stays in the catalog.
	if err := os.Remove(statePath); err != nil {
		t.Fatal(err)
	}
	roots, complete, sink.parts = []string{first}, false, nil
	if err := NewLocalSkills(cfg).Sync(ctx); !errors.Is(err, errSkillsScanIncomplete) || len(sink.skills) != 2 || hasReset(sink.parts) {
		t.Fatalf("an incomplete scan without state replaced the list: %v %+v %v", sink.skills, sink.parts, err)
	}
	// A complete scan sends the whole list again, and only then is the catalog's list replaced.
	roots, complete = []string{first, second}, true
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(sink.skills) != 2 || !hasReset(sink.parts) {
		t.Fatalf("a complete scan after the gap: %v %+v %v", sink.skills, sink.parts, err)
	}

	// An empty catalog takes what an incomplete scan found, as a change without removals; the rest comes with a complete scan.
	fresh := &fakeSkillSink{}
	cfg.Sink, cfg.StatePath = fresh, filepath.Join(t.TempDir(), "sync.json")
	roots, complete = []string{first}, false
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(fresh.skills) != 1 || hasReset(fresh.parts) {
		t.Fatalf("an empty catalog gets what was found: %v %+v %v", fresh.skills, fresh.parts, err)
	}
	roots, complete = []string{first, second}, true
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(fresh.skills) != 2 || hasReset(fresh.parts) {
		t.Fatalf("a complete scan adds the rest: %v %+v %v", fresh.skills, fresh.parts, err)
	}
}

func TestLocalSkillsUnreadableFolderAndRestartRemoveNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, "a"), "---\nname: a\n---\n")
	writeSkill(t, filepath.Join(root, "locked", "b"), "---\nname: b\n---\n")
	sink := &fakeSkillSink{}
	cfg := LocalSkillsConfig{Roots: skillTestRoots(root), Sink: sink, StatePath: filepath.Join(t.TempDir(), "sync.json")}
	ctx := context.Background()
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(sink.skills) != 2 {
		t.Fatalf("first report: %v %v", sink.skills, err)
	}
	// After a restart a folder cannot be read: the skill under it is not removed, the gap is not an absence.
	locked := filepath.Join(root, "locked")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	sink.parts = nil
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(sink.skills) != 2 {
		t.Fatalf("an unreadable folder removes nothing: %v %+v %v", sink.skills, sink.parts, err)
	}
	for _, p := range sink.parts {
		if len(p.Removes) != 0 {
			t.Fatalf("no removal is reported: %+v", p)
		}
	}
	// The catalog asks for the whole list while the folder is unreadable: the whole list waits for a complete scan, the catalog keeps
	// its list (review F09, round 4).
	// A new skill makes the report a change, which is how the host learns that the catalog wants the whole list.
	writeSkill(t, filepath.Join(root, "c"), "---\nname: c\n---\n")
	sink.needAll, sink.parts = true, nil
	if err := NewLocalSkills(cfg).Sync(ctx); !errors.Is(err, errSkillsScanIncomplete) || len(sink.skills) != 2 || len(sink.parts) == 0 ||
		hasReset(sink.parts) {
		t.Fatalf("an incomplete scan sent the whole list: %v %+v %v", sink.skills, sink.parts, err)
	}
	if err := os.RemoveAll(filepath.Join(root, "c")); err != nil {
		t.Fatal(err)
	}
	// Once the folder is readable and the skill is really gone, it is removed.
	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(locked); err != nil {
		t.Fatal(err)
	}
	if err := NewLocalSkills(cfg).Sync(ctx); err != nil || len(sink.skills) != 1 {
		t.Fatalf("an absent skill is removed: %v %v", sink.skills, err)
	}
}

func TestLocalSkillsReadNoticesAChangeTheScanMissed(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "a")
	writeSkill(t, dir, "---\nname: a\ndescription: one\n---\n")
	file := filepath.Join(dir, LocalSkillFile)
	st, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	s := localSkillsWithPermission(root)
	found, _ := s.scan(context.Background())
	var key, before string
	for k, sk := range found {
		key, before = k, sk.Digest
	}
	// The same size and the same time: only the read sees the change.
	if err := os.WriteFile(file, []byte("---\nname: a\ndescription: two\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if again, _ := s.scan(context.Background()); again[key].Digest != before {
		t.Fatal("the scan alone trusts the kept identity")
	}
	if _, _, digest, err := s.readLocal(key); err != nil || digest == before {
		t.Fatalf("the read sees the new text: %v", err)
	}
	if again, _ := s.scan(context.Background()); again[key].Digest == before || again[key].Description != "two" {
		t.Fatalf("the next scan reports the change: %+v", again[key])
	}
}

// skillLoops is an assistant loop with one open thread "th" for the skill tools.
func skillLoops(t *testing.T, link ports.LoopBarrierLink, local *LocalSkills) *AssistantLoops {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "loop-state"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := &loopSession{key: "k", st: loopState{ThreadID: "th"}}
	return &AssistantLoops{cfg: AssistantLoopsConfig{Root: root, Link: link}, threads: map[string]*loopSession{"th": s}, skills: local, syncState: func(*os.File) error { return nil }}
}

func TestDeliveredRevisionIsMarkedOnceAndPerThread(t *testing.T) {
	l := skillLoops(t, nil, nil)
	if got := l.deliveredRevision("th", "skill:x"); got != "" {
		t.Fatalf("nothing delivered yet: %q", got)
	}
	if !l.markDelivered("th", "skill:x", "sha256:1") || l.deliveredRevision("th", "skill:x") != "sha256:1" {
		t.Fatal("the first read is delivered")
	}
	if !l.markDelivered("th", "skill:x", "sha256:2") || l.deliveredRevision("th", "skill:x") != "sha256:2" {
		t.Fatal("a changed revision is delivered")
	}
	if l.markDelivered("other", "skill:x", "sha256:2") || l.deliveredRevision("other", "skill:x") != "" {
		t.Fatal("a thread not open here is refused")
	}
	if l.refreshSkillRead("th", "skill:x", "sha256:3") {
		t.Fatal("a proof the thread does not keep is not refreshed")
	}
}

// skillReadLink is Orchestrator answering the skill reads with reply and counting them.
type skillReadLink struct {
	ports.LoopBarrierLink
	mu    sync.Mutex
	reads []loopv1.ReadRequest
	reply func(loopv1.ReadRequest) loopv1.SkillReply
}

func (f *skillReadLink) Read(_ context.Context, in loopv1.ReadRequest) (toolv1.Response, error) {
	f.mu.Lock()
	f.reads = append(f.reads, in)
	f.mu.Unlock()
	data, err := json.Marshal(f.reply(in))
	if err != nil {
		return toolv1.Response{}, err
	}
	return toolv1.Response{Header: wire.V1(), Result: toolv1.Result{MIME: loopv1.SkillDataMIME, Representation: "content", Data: data}}, nil
}

func (f *skillReadLink) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.reads)
}

// skillReadCall is the n-th skill_read call of ref in thread "th".
func skillReadCall(ref string, n int) (loopv1.ActRequest, ports.ToolCall) {
	callID := "c" + strconv.Itoa(n)
	req := loopv1.ActRequest{SessionID: "s", ConversationID: "conv", AgentID: "agent", CommandIDs: []string{"cmd"}, ActionKey: loopv1.ActionKey("th", "turn", callID)}
	return req, ports.ToolCall{ThreadID: "th", TurnID: "turn", CallID: callID, Tool: loopv1.ToolSkillRead, Arguments: json.RawMessage(`{"ref":"` + ref + `"}`)}
}

// A Breans skill read again in the same thread is answered with a reminder once the catalog says the revision the thread was given
// is unchanged (IMPL-085 review F10); a read whose text could not be built records nothing, so the next call gets the text (review N05).
func TestSkillReadRecordsTheRevisionOnlyWithItsText(t *testing.T) {
	const ref = "skill:0b1c2d3e-0000-4000-8000-000000000001"
	entry := skillcatalogv1.Entry{Ref: ref, Source: skillcatalogv1.SourceLibrary, Trust: skillcatalogv1.TrustBreans, Name: "xlsx", Digest: "sha256:aaa", Revision: 1}
	unchanged := true
	link := &skillReadLink{reply: func(loopv1.ReadRequest) loopv1.SkillReply {
		if unchanged {
			return loopv1.SkillReply{Status: loopv1.SkillReplyUnchanged, Skill: &skillcatalogv1.ReadResponse{Header: wire.V1(), Entry: entry}}
		}
		return loopv1.SkillReply{Status: loopv1.SkillReplyOK, Skill: &skillcatalogv1.ReadResponse{Header: wire.V1(), Entry: entry, Body: "Open a workbook."}}
	}}
	l := skillLoops(t, link, nil)
	req, call := skillReadCall(ref, 1)
	if got := l.skillCall(context.Background(), req, call, false); got.Success || l.deliveredRevision("th", ref) != "" {
		t.Fatalf("an unchanged answer without the text at hand records nothing: %+v", got)
	}
	unchanged = false
	req, call = skillReadCall(ref, 2)
	if got := l.skillCall(context.Background(), req, call, false); !got.Success || !strings.Contains(got.Text, "Open a workbook.") || l.deliveredRevision("th", ref) != entry.Digest {
		t.Fatalf("the next call gets the text: %+v", got)
	}
	unchanged = true
	req, call = skillReadCall(ref, 3)
	got := l.skillCall(context.Background(), req, call, false)
	if !got.Success || !strings.Contains(got.Text, "already in your context") || link.reads[2].Skill.HaveDigest != entry.Digest {
		t.Fatalf("the same revision is a reminder, asked with the revision the thread holds: %+v %q", got, link.reads[2].Skill.HaveDigest)
	}
}

// A skill of this computer read again with the same files is answered with a reminder before its text is read and before the catalog
// is asked; a changed script delivers it again, and the proof carries the fingerprint of all its files (IMPL-085 review F08, F10).
func TestComputerSkillReadChecksTheRevisionFirst(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "xlsx")
	writeSkill(t, dir, "---\nname: xlsx\n---\nRun make.py.")
	if err := os.WriteFile(filepath.Join(dir, "make.py"), []byte("print(1)"), 0o600); err != nil {
		t.Fatal(err)
	}
	local := localSkillsWithPermission(root)
	found, _ := local.scan(context.Background())
	var key string
	for k := range found {
		key = k
	}
	ref := skillcatalogv1.ComputerRefPrefix + key
	link := &skillReadLink{reply: func(loopv1.ReadRequest) loopv1.SkillReply {
		return loopv1.SkillReply{Status: loopv1.SkillReplyOK, Skill: &skillcatalogv1.ReadResponse{Header: wire.V1(), Entry: skillcatalogv1.Entry{
			Ref: ref, Source: skillcatalogv1.SourceComputer, Trust: skillcatalogv1.TrustUntrusted, Name: "xlsx", Digest: found[key].Digest,
		}}}
	}}
	l := skillLoops(t, link, local)
	proof := func() string {
		s := l.threads["th"]
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, p := range s.st.SkillReads {
			if p.Ref == ref {
				return p.Digest
			}
		}
		return ""
	}
	tree, _, err := local.skillRevision(key)
	if err != nil {
		t.Fatal(err)
	}
	req, call := skillReadCall(ref, 1)
	if got := l.skillCall(context.Background(), req, call, false); !got.Success || !strings.Contains(got.Text, "Run make.py.") || proof() != tree || link.count() != 1 {
		t.Fatalf("first read: %+v proof %q", got, proof())
	}
	req, call = skillReadCall(ref, 2)
	if got := l.skillCall(context.Background(), req, call, false); !strings.Contains(got.Text, "already in your context") || link.count() != 1 {
		t.Fatalf("the same files are a reminder without the catalog: %+v %d", got, link.count())
	}
	if err := os.WriteFile(filepath.Join(dir, "make.py"), []byte("print(2)"), 0o600); err != nil {
		t.Fatal(err)
	}
	req, call = skillReadCall(ref, 3)
	got := l.skillCall(context.Background(), req, call, false)
	if !got.Success || !strings.Contains(got.Text, "Run make.py.") || link.count() != 2 || proof() == tree || proof() == "" {
		t.Fatalf("a changed script delivers the skill again with the new fingerprint: %+v %q", got, proof())
	}
}

// A read that finds a file changed while a scan runs neither races with the scan nor loses the change (IMPL-085 review N02).
func TestLocalSkillsReadAndScanDoNotRace(t *testing.T) {
	root := t.TempDir()
	var files []string
	for i := range 40 {
		dir := filepath.Join(root, "s"+strconv.Itoa(i))
		writeSkill(t, dir, "---\nname: a\ndescription: one\n---\n")
		files = append(files, filepath.Join(dir, LocalSkillFile))
	}
	s := localSkillsWithPermission(root)
	found, _ := s.scan(context.Background())
	for _, file := range files {
		st, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("---\nname: a\ndescription: two\n---\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, st.ModTime(), st.ModTime()); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 10 {
			s.scan(context.Background())
		}
	})
	wg.Go(func() {
		for range 10 {
			for key := range found {
				_, _, _, _ = s.readLocal(key)
			}
		}
	})
	wg.Wait()
	again, _ := s.scan(context.Background())
	for key, sk := range again {
		if sk.Description != "two" {
			t.Fatalf("a change a read found is reported by the next scan: %s %+v", key, sk)
		}
	}
}

// A scan that did not see everything keeps every skill it did not verify before it admits a new one (IMPL-085 review F09).
func TestKeepUnverifiedGivesWayToNewSkillsAtTheBound(t *testing.T) {
	kept := map[string]string{"a": "a1", "b": "b1"}
	found := map[string]string{"b": "b2", "c": "c1", "d": "d1"}
	got := keepUnverified(found, kept, 3)
	if len(got) != 3 || got["a"] != "a1" || got["b"] != "b2" || got["c"] != "c1" {
		t.Fatalf("merge: %v", got)
	}
}

// A skill folder that may exist but cannot be resolved makes the scan incomplete; a missing one is an absence (IMPL-085 review F09).
func TestRealSkillRootsUnresolvableIsIncomplete(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every folder")
	}
	home := t.TempDir()
	locked := filepath.Join(home, "locked")
	writeSkill(t, filepath.Join(locked, "skills", "a"), "---\nname: a\n---\n")
	if _, _, complete := realSkillRoots(skillTestDirs(filepath.Join(home, "missing"))); !complete {
		t.Fatal("a missing folder is an absence")
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	if roots, _, complete := realSkillRoots(skillTestDirs(filepath.Join(locked, "skills"))); complete || len(roots) != 0 {
		t.Fatalf("an unresolvable folder is a gap: %v %v", roots, complete)
	}
}
