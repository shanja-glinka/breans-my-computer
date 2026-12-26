package hostworker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/providerlogins"
	ports "github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/skillcatalogv1"
)

func TestLocalSkillsSwitchesRequireFreshConfirmation(t *testing.T) {
	root, state := t.TempDir(), filepath.Join(t.TempDir(), "skills-sync.json")
	writeSkill(t, filepath.Join(root, "first"), "---\nname: first\n---\nprivate instructions")
	writeSkill(t, filepath.Join(root, "second"), "---\nname: second\n---\nother instructions")
	clock := time.Now()
	sink := &fakeSkillSink{off: []string{}}
	folders := []skillcatalogv1.ComputerFolder{{Name: "Exports", Writable: true}}
	cfg := LocalSkillsConfig{
		Roots: skillTestRoots(root), StatePath: state, Sink: sink, Now: func() time.Time { return clock },
		Folders: func() ([]skillcatalogv1.ComputerFolder, error) { return folders, nil },
	}
	local := NewLocalSkills(cfg)
	if err := local.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := sink.parts[0]
	if !first.Switches || !slices.Equal(first.Folders, folders) || len(first.Upserts) != 2 || first.Upserts[0].Origin != "codex" {
		t.Fatalf("unexpected report: %+v", first)
	}
	if raw, err := json.Marshal(first); err != nil || strings.Contains(string(raw), root) || strings.Contains(string(raw), "instructions") {
		t.Fatalf("private skill data in report: %s (%v)", raw, err)
	}
	visible, ready := local.Visible()
	if !ready || len(visible) != 2 {
		t.Fatalf("initial skills: %+v", visible)
	}
	hidden := visible[0].Key
	reads := &ownerSkillReads{local: local, given: map[string]json.RawMessage{}}
	if got := readSkill(reads, hidden); got.Status != "applied" {
		t.Fatalf("first read: %+v", got)
	}
	sink.off = []string{hidden}
	clock = clock.Add(21 * time.Second)
	if got := readSkill(reads, hidden); got.Status != "refused" || len(got.Data) > 0 {
		t.Fatalf("a cached read bypassed the switch: %+v", got)
	}
	if len(sink.parts) != 3 || sink.parts[2].Base != 1 || len(sink.parts[2].Upserts)+len(sink.parts[2].Removes) != 0 ||
		!slices.Equal(local.loadState().Off, sink.off) {
		t.Fatalf("the empty refresh did not keep switches: %+v", sink.parts)
	}
	if _, _, _, err := local.readLocal(hidden); !errors.Is(err, errLocalSkillGone) {
		t.Fatal("disabled text was readable")
	}
	if dir, _, err := local.openSkill(hidden); dir != nil || !errors.Is(err, errLocalSkillGone) {
		t.Fatal("the disabled folder could be copied")
	}
	if got := reads.OwnerSkills(t.Context(), ports.WorkOwnerSkillsCall{Action: "list"}); strings.Contains(string(got.Data), hidden) || !strings.Contains(string(got.Data), visible[1].Key) {
		t.Fatalf("listed the wrong keys: %s", got.Data)
	}
	entries := []skillcatalogv1.Entry{{Ref: "pc:" + hidden, Source: skillcatalogv1.SourceComputer}, {Ref: "pc:" + visible[1].Key, Source: skillcatalogv1.SourceComputer}}
	if got := skillSearchResult(entries, local); strings.Contains(got.Text, hidden) || !strings.Contains(got.Text, visible[1].Key) {
		t.Fatalf("stale search disclosed a disabled entry: %s", got.Text)
	}
	sink.needAll = true
	if err := local.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, ok := local.Visible(); !ok || len(got) != 1 || got[0].Key == hidden {
		t.Fatal("a full report reset the switch")
	}
	restarted := NewLocalSkills(cfg)
	restarted.scan(t.Context())
	if got, ok := restarted.Visible(); ok || len(got) != 0 {
		t.Fatal("a saved answer granted access after restart")
	}
	sink.off = nil
	if err := local.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, ok := local.Visible(); ok || len(got) > 0 || !slices.Equal(local.loadState().Off, []string(nil)) {
		t.Fatal("a legacy acknowledgement granted access")
	}
	sink.off = []string{}
	local.Refresh(t.Context())
	if got, ok := local.Visible(); !ok || len(got) != 2 {
		t.Fatal("an explicit empty list did not restore the skills")
	}
	clock = clock.Add(time.Minute)
	local.syncMu <- struct{}{}
	expired, cancel := context.WithCancel(t.Context())
	cancel()
	local.Refresh(expired)
	<-local.syncMu
	if got, ok := local.Visible(); ok || len(got) != 0 {
		t.Fatal("an expired wait exposed stale skills")
	}
}

type skillHandsLauncher struct{ roots []string }

func (l *skillHandsLauncher) Launch(_ context.Context, spec ports.AgentServerSpec) (ports.AgentServer, error) {
	l.roots = slices.Clone(spec.SkillRoots)
	return &handsTreeServer{fakeAgentServer: newFakeAgentServer()}, nil
}

func TestHandsLocalSkillsChangeBetweenTurns(t *testing.T) {
	for _, executor := range []string{"claude", "codex"} {
		t.Run(executor, func(t *testing.T) {
			l, session, _, _ := handsFixture(t)
			launcher := &skillHandsLauncher{}
			l.cfg.Backends = map[string]AssistantBackend{executor: {
				Launcher: launcher,
				Server: func(context.Context, string) (ports.AgentServerSpec, func() error, error) {
					return ports.AgentServerSpec{}, nil, errors.New("unexpected ordinary launch")
				},
			}}
			l.cfg.HandsServer = func(context.Context, string, string, providerlogins.Login, bool) (ports.AgentServerSpec, func() error, error) {
				return ports.AgentServerSpec{Dir: l.cfg.ComputerHome, SkillRoots: []string{"unfiltered"}}, nil, nil
			}
			session.principal, session.st.ActiveTurn = "owner", ""
			root := t.TempDir()
			text := "---\nname: visible\ndescription: Read a sample\n---\nSample"
			writeSkill(t, filepath.Join(root, "sample"), text)
			local := localSkillsWithPermission(root)
			local.scan(t.Context())
			visible, _ := local.Visible()
			setup := loopSetup{local: local, skills: visible, skillDigest: skillSetDigest(visible)}
			current, err := l.serverForProfile(t.Context(), session, executor, false, &setup, true)
			if err != nil || len(launcher.roots) != 1 || !strings.HasPrefix(launcher.roots[0], filepath.Join(l.cfg.Root, "skills-visible")+string(filepath.Separator)) {
				t.Fatalf("filtered launch: %v, %v", launcher.roots, err)
			}
			projected := filepath.Join(launcher.roots[0], visible[0].Key)
			body, err := os.ReadFile(filepath.Join(projected, LocalSkillFile))
			if err != nil || !strings.HasPrefix(string(body), text) {
				t.Fatalf("projected skill: %q, %v", body, err)
			}
			if executor == "claude" && !strings.Contains(string(body), "Source: codex computer skill") {
				t.Fatal("missing source on the Claude copy")
			}
			if executor == "codex" {
				if _, err := os.Readlink(projected); err != nil {
					t.Fatalf("expected a linked skill: %v", err)
				}
			}
			local.confirmSwitches([]string{visible[0].Key})
			session.st.ActiveTurn = "active"
			steered, err := l.serverForProfile(t.Context(), session, executor, false, &loopSetup{}, true)
			if err != nil || current != steered {
				t.Fatalf("a running turn lost its server: %v", err)
			}
			session.st.ActiveTurn = ""
			next, err := l.serverForProfile(t.Context(), session, executor, false, &loopSetup{}, true)
			if err != nil || current == next || len(launcher.roots) != 0 || session.st.ThreadID != "thread" {
				t.Fatalf("next turn reused hidden skills or lost its thread: %v, %v", launcher.roots, err)
			}
			if _, err := os.Stat(projected); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("the closed process kept its projection")
			}
			if raw, err := os.ReadFile(filepath.Join(root, "sample", LocalSkillFile)); err != nil || string(raw) != text {
				t.Fatal("the source file changed")
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
