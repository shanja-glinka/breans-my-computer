package workruntime

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

func TestProjectDeliveryReceiptRequiresAnExactVersionScopeAndEachMilestone(t *testing.T) {
	publicKey, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	scope := work.ProjectDeliveryScope{
		Repository: "github.com/test/repo", Ref: "refs/heads/released", Environment: "production", Job: "deploy",
	}
	const nowMs = 123456789
	digest := strings.Repeat("1", 64)
	commit := strings.Repeat("a", 40)
	good := fmt.Sprintf(`{"monitor":%q,"version":%q,"repository":%q,"ref":%q,"environment":"production","job":"deploy","observed_at_ms":%d,"run_id":"run-15","published":true,"ci_passed":true,"installed":true,"healthy":true}`,
		digest, commit, scope.Repository, scope.Ref, nowMs)
	sign := func(payload string) []byte {
		t.Helper()
		envelope, err := json.Marshal(deliveryEnvelope{Payload: []byte(payload), Signature: ed25519.Sign(key, []byte(deliverySignatureDomain+payload))})
		if err != nil {
			t.Fatal(err)
		}
		return envelope
	}
	for _, target := range []string{"publish", "ci", "install", "health"} {
		t.Run(target, func(t *testing.T) {
			monitor := deliveryMonitor{ProjectDeliveryScope: scope, Version: 1, Milestone: target, PublicKey: publicKey}
			p, why := verifyDeliveryObservation(sign(good), monitor, digest, commit, nowMs)
			if p == nil || p.Failed != "" || !p.Proof.SatisfiesMonitor(target, digest) || p.Proof.Version != commit || p.Proof.Scope != scope || why != "" {
				t.Fatalf("got proof %+v and reason %q", p, why)
			}
		})
	}
	monitor := deliveryMonitor{ProjectDeliveryScope: scope, Version: 1, Milestone: "health", PublicKey: publicKey}
	for _, tc := range []struct{ name, payload, reason string }{
		{"wrong version", strings.Replace(good, commit, strings.Repeat("b", 40), 1), "different commit"},
		{"wrong environment", strings.Replace(good, "production", "staging", 1), "different monitor or delivery destination"},
		{"wrong repo", strings.Replace(good, scope.Repository, "github.com/test/other", 1), "different monitor or delivery destination"},
		{"wrong ref", strings.Replace(good, scope.Ref, "refs/heads/other", 1), "different monitor or delivery destination"},
		{"wrong job", strings.Replace(good, `"deploy"`, `"publish"`, 1), "different monitor or delivery destination"},
		{"wrong monitor", strings.Replace(good, digest, strings.Repeat("2", 64), 1), "different monitor or delivery destination"},
		{"missing CI", strings.Replace(good, `"ci_passed":true,`, "", 1), "CI success"},
		{"expired", strings.Replace(good, "123456789", "23456789", 1), "stale"},
		{"future", strings.Replace(good, "123456789", "223456789", 1), "future"},
		{"null", strings.Replace(good, `"healthy":true`, `"healthy":null`, 1), "malformed"},
		{"extra key", strings.Replace(good, "{", `{"secret":"redacted",`, 1), "malformed"},
		{"duplicate key", strings.Replace(good, "{", `{"healthy":false,`, 1), "malformed"},
		{"trailing text", good + "secret", "malformed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, why := verifyDeliveryObservation(sign(tc.payload), monitor, digest, commit, nowMs)
			if p != nil || !strings.Contains(why, tc.reason) || strings.Contains(why, "secret") {
				t.Fatalf("got proof %+v and reason %q", p, why)
			}
		})
	}
	for _, step := range []struct{ field, milestone string }{
		{"published", "publish"}, {"ci_passed", "ci"}, {"installed", "install"}, {"healthy", "health"},
	} {
		t.Run(step.milestone+"-failed", func(t *testing.T) {
			payload := strings.Replace(good, fmt.Sprintf(`%q:true`, step.field), fmt.Sprintf(`%q:false`, step.field), 1)
			p, why := verifyDeliveryObservation(sign(payload), monitor, digest, commit, nowMs)
			if p == nil || p.Failed != step.milestone || !p.Valid("health", digest, nowMs) || p.Proof.Satisfies("health") || why == "" {
				t.Fatalf("known negative observation lost or accepted as success: %+v %q", p, why)
			}
			if got, _ := verifyDeliveryObservation(sign(payload), monitor, digest, strings.Repeat("b", 40), nowMs); got != nil {
				t.Fatal("negative observation for a different version was accepted")
			}
		})
	}
	monitor.PublicKey = make([]byte, ed25519.PublicKeySize)
	p, why := verifyDeliveryObservation(sign(good), monitor, digest, commit, nowMs)
	if p != nil || !strings.Contains(why, "valid signature") {
		t.Fatalf("wrong signer gave proof %+v and reason %q", p, why)
	}
}

type watchReceiptSource struct {
	config, receipt []byte
	reads           int
	afterRead       func()
}

func (s *watchReceiptSource) ReadProjectDeliveryConfig(context.Context, string) ([]byte, error) {
	s.reads++
	return s.config, nil
}

func (s *watchReceiptSource) ReadProjectDeliveryReceipt(context.Context, string) ([]byte, error) {
	raw := s.receipt
	if f := s.afterRead; f != nil {
		s.afterRead = nil
		f()
	}
	return raw, nil
}

type watchResourceBook struct {
	workstate.ResourceBook
	store *memStore
}

type watchAttemptBook struct {
	projectAttemptStore
	store   *memStore
	session workstate.SkillSession
}

func (b *watchAttemptBook) ReadSkillSession(ctx context.Context, id, _ string) (work.State, workstate.SkillSession, error) {
	st, err := b.store.Load(ctx, id)
	return st, b.session, err
}

func (b watchResourceBook) Load(ctx context.Context, id string) (work.State, error) {
	return b.store.Load(ctx, id)
}

type watchBoxDisk struct {
	workstate.BoxDisk
	workstate.ProjectBoxDisk
	identity workstate.BoxIdentity
	head     string
}

func (d *watchBoxDisk) Identify(context.Context, string) (workstate.BoxIdentity, error) {
	return d.identity, nil
}

func (d *watchBoxDisk) CleanProjectHead(context.Context, string) (string, error) { return d.head, nil }

func (d *watchBoxDisk) TreeDigest(context.Context, string) (string, error) {
	return "fixture-tree", nil
}

func TestProjectDeliveryTickChecksSignedFailureAgainstCurrentCheckout(t *testing.T) {
	r := newRig()
	clk := &stepClock{now: time.Unix(1_750_000_000, 0).UTC()}
	observedAt := clk.now.UnixMilli()
	scope := work.ProjectDeliveryScope{Repository: "test/site", Ref: "refs/heads/beta", Environment: "beta", Job: "build"}
	publicKey, privateKey, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(deliveryMonitor{ProjectDeliveryScope: scope, Version: 1, Milestone: "ci", PublicKey: publicKey})
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("a", 40)
	monitor := deliveryDigest(config)
	payload := fmt.Sprintf(`{"monitor":%q,"version":%q,"repository":%q,"ref":%q,"environment":%q,"job":%q,"observed_at_ms":%d,"run_id":"run-failed","published":true,"ci_passed":false}`,
		monitor, commit, scope.Repository, scope.Ref, scope.Environment, scope.Job, observedAt)
	signed, err := json.Marshal(deliveryEnvelope{Payload: []byte(payload), Signature: ed25519.Sign(privateKey, []byte(deliverySignatureDomain+payload))})
	if err != nil {
		t.Fatal(err)
	}
	source := &watchReceiptSource{config: config, receipt: signed}
	path := filepath.Join(t.TempDir(), BoxDirName, "work")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	facts := work.BoxFacts{Path: path, GitDir: filepath.Join(path, "admin"), Branch: BoxBranchPrefix + "fixture", RepoIno: 1, DirIno: 1}
	disk := &watchBoxDisk{identity: workstate.BoxIdentity{
		RepoIno: facts.RepoIno, DirIno: facts.DirIno, GitDir: facts.GitDir, BackLinked: true, Head: "refs/heads/" + facts.Branch,
	}, head: strings.Repeat("b", 40)}
	folders := newMemFolders()
	if err := folders.SetFolder(t.Context(), testWorkID, path, workbridgev1.WorkspaceWrite); err != nil {
		t.Fatal(err)
	}
	resources := NewBoxResources(watchResourceBook{store: r.st}, disk, r.ids, clk, nil)
	ws := NewWorkspace(folders, FolderPolicy{UID: os.Getuid()}).WithProjectBoxes(nil, resources, disk)
	checks := NewResultChecks(nil, nil, nil, clk, "").WithProjectWorkspace(ws).WithProjectDelivery(source)
	tick := NewTick(r.st, r.ids, clk).WithProjectDeliveryChecks(checks)
	w := testWork()
	w.Coop, w.Resources, w.LocalCooperatorID = true, true, work.CooperatorID
	proof := &work.ProjectDeliveryProof{
		Target: "ci", Version: commit, ToolDigest: monitor, ReceiptDigest: strings.Repeat("e", 64),
		Scope: scope, ObservedAtMs: observedAt - 1, RunID: "previous", Published: true, CIPassed: true,
	}
	revision := commit + ":fixture-tree"
	r.st.states[testWorkID] = work.State{
		Work: w, NextSeq: 8,
		Project: &work.Project{
			Source: "source", Continuous: true, Boxes: true, Delivery: "ci", DeliveryMonitor: monitor, ObservedRevision: revision,
			Version: 5, NotifiedVersion: 5, NextReviewMs: clk.now.Add(24 * time.Hour).UnixMilli(),
			Needs: []work.ProjectNeed{{Source: "source", Origin: w.OwnerID, Text: "Deliver beta"}}, Pages: []work.ProjectPage{{Numbers: []int{1}, Planned: true, Organizer: "board"}},
			Groups: []work.ProjectGroup{{Numbers: []int{1}, Title: "Beta", Board: "board", VerifiedBy: "accepted", CheckedRevision: revision}},
		},
		Resource: &work.Resource{State: work.ResourceActive, Generation: 1, Facts: facts},
		Messages: []work.Message{{ID: "source", ItemID: "original", AuthorID: w.OwnerID}},
		Items:    []work.Item{{ID: "original", State: work.ItemDone}, {ID: "board", State: work.ItemDone}, {ID: "verifier", ParentID: "board", State: work.ItemDone}},
		Attempts: []work.Attempt{{ID: "accepted", ItemID: "verifier", Outcome: work.OutcomeSubmitted, Result: &work.Result{Evidence: []string{"verified", "#1 observed"}, Delivery: proof}}},
	}
	if _, err := tick.Execute(t.Context(), testWorkID); err != nil || r.st.applies != 0 || source.reads != 1 {
		t.Fatalf("signed receipt for the old checkout changed state: %v, %d commands", err, r.st.applies)
	}
	disk.head = commit
	if _, err := tick.Execute(t.Context(), testWorkID); err != nil {
		t.Fatal(err)
	}
	st := r.st.states[testWorkID]
	if len(st.Project.Reviews) != 1 || st.Project.Reviews[0].DeliveryFailure != deliveryDigest([]byte(payload)) {
		t.Fatalf("idle tick did not open the exact signed failure: %+v", st.Project.Reviews)
	}
	before := r.st.applies
	if _, err := tick.Execute(t.Context(), testWorkID); err != nil || r.st.applies != before {
		t.Fatalf("duplicate file rewrote the journal: %v", err)
	}
	st.Project.Paused = true
	r.st.states[testWorkID] = st
	reads := source.reads
	if _, err := tick.Execute(t.Context(), testWorkID); err != nil || source.reads != reads {
		t.Fatalf("stopped project read the monitor: %v", err)
	}
	st.Project.Paused = false
	r.st.states[testWorkID] = st
	var completedDispatch work.State
	t.Run("notice loses monitor after schedule before dispatch", func(t *testing.T) {
		schedule := NewSchedule(r.st, r.ids).WithClock(clk).WithProjectDeliveryChecks(checks)
		res, err := schedule.Execute(t.Context(), ScheduleRequest{WorkID: testWorkID, ParticipantID: "alice", Origin: threadcore.OriginSystem})
		if err != nil || len(res.State.Attempts) != len(st.Attempts)+1 {
			t.Fatalf("the valid review did not queue: %v", err)
		}
		source.receipt = nil
		r.deliver.WithClock(clk).WithProjectDeliveryChecks(checks)
		out, err := r.deliver.Execute(t.Context())
		if err != nil || len(out.Failed) != 0 || len(r.exec.started) != 0 || len(r.exec.cancelled) == 0 {
			t.Fatalf("dispatch spent a turn without its source: %+v %v", out, err)
		}
		current := r.st.states[testWorkID]
		if current.Project.DeliveryWatch.InvalidatedReceipt == "" || current.Project.DeliveryWatch.Addressed {
			t.Fatal("an unreported notice was recorded as delivered")
		}
		completedDispatch = current
		source.receipt = signed
		r.st.states[testWorkID] = st
	})
	t.Run("a recovery committed during the dispatch read prevents start", func(t *testing.T) {
		defer func() {
			source.receipt = signed
			r.st.states[testWorkID] = st
		}()
		r.st.states[testWorkID] = completedDispatch
		makeReceipt := func(p string, at int64) []byte {
			t.Helper()
			p = strings.Replace(p, fmt.Sprintf(`"observed_at_ms":%d`, observedAt), fmt.Sprintf(`"observed_at_ms":%d`, at), 1)
			raw, err := json.Marshal(deliveryEnvelope{Payload: []byte(p), Signature: ed25519.Sign(privateKey, []byte(deliverySignatureDomain+p))})
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}
		source.receipt = makeReceipt(payload, observedAt+1)
		if _, err := tick.Execute(t.Context(), testWorkID); err != nil {
			t.Fatal(err)
		}
		schedule := NewSchedule(r.st, r.ids).WithClock(clk).WithProjectDeliveryChecks(checks)
		res, err := schedule.Execute(t.Context(), ScheduleRequest{WorkID: testWorkID, ParticipantID: "alice", Origin: threadcore.OriginSystem})
		if err != nil || len(res.State.Attempts) != len(completedDispatch.Attempts)+1 {
			t.Fatalf("the valid review did not queue: %v", err)
		}
		greenPayload := strings.Replace(payload, `"ci_passed":false`, `"ci_passed":true`, 1)
		green := makeReceipt(greenPayload, observedAt+2)
		source.afterRead = func() {
			source.receipt = green
			if _, err := tick.Execute(t.Context(), testWorkID); err != nil {
				t.Fatal(err)
			}
		}
		r.deliver.WithClock(clk).WithProjectDeliveryChecks(checks)
		before := len(r.exec.cancelled)
		out, err := r.deliver.Execute(t.Context())
		if err != nil || len(out.Failed) != 0 || len(r.exec.started) != 0 || len(r.exec.cancelled) <= before {
			t.Fatalf("dispatch started the invalidated review: %+v %v", out, err)
		}
		if latest := r.st.states[testWorkID].Project.DeliveryWatch.Latest; latest.Failed != "" || latest.Proof.ObservedAtMs != observedAt+2 {
			t.Fatal("the test did not commit the raced recovery")
		}
	})
	t.Run("numbered status red uses the same checkout instead of the canonical group ID", func(t *testing.T) {
		basis, ok := st.ProjectDeliveryBasis()
		if !ok {
			t.Fatal("no canonical delivery basis")
		}
		reportedID := "other-group-proof"
		st.Attempts = append(st.Attempts, work.Attempt{ID: reportedID, ExecutionRequestID: "older-verifier-run", Result: &work.Result{Delivery: proof}})
		st.Project.Groups = append(st.Project.Groups, work.ProjectGroup{Numbers: []int{2}, Board: "board-two", VerifiedBy: reportedID, CheckedRevision: revision})
		r.st.states[testWorkID] = st
		attempts := &watchAttemptBook{store: r.st}
		ws.WithProjectBoxes(attempts, resources, disk)
		recorder := NewRecordResult(r.st).WithClock(clk).WithProjectDeliveryChecks(checks)
		tree := acceptTree{projectVersion: &work.ProjectVersionCheck{ProofID: reportedID, Revision: revision, Current: true}}
		recorder.confirmProjectDelivery(t.Context(), st, skillMetadata{}, "numbered-status", &tree)
		v := tree.projectVersion
		if !v.Current || !v.DeliveryUnconfirmed || v.Delivery == nil || v.Delivery.Basis != basis || v.Delivery.Observation.Failed != "ci" {
			t.Fatalf("red delivery was converted to checkout drift: %+v", v)
		}
		st.Attempts = st.Attempts[:len(st.Attempts)-1]
		st.Project.Groups = st.Project.Groups[:len(st.Project.Groups)-1]
		r.st.states[testWorkID] = st
	})
	t.Run("old green is refused at verifier prepare and terminal recheck", func(t *testing.T) {
		makeReceipt := func(run string, at int64) []byte {
			t.Helper()
			p := fmt.Sprintf(`{"monitor":%q,"version":%q,"repository":%q,"ref":%q,"environment":%q,"job":%q,"observed_at_ms":%d,"run_id":%q,"published":true,"ci_passed":true}`,
				monitor, commit, scope.Repository, scope.Ref, scope.Environment, scope.Job, at, run)
			raw, err := json.Marshal(deliveryEnvelope{Payload: []byte(p), Signature: ed25519.Sign(privateKey, []byte(deliverySignatureDomain+p))})
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}
		oldGreen := makeReceipt("original", observedAt-1)
		currentGreen := makeReceipt("recovery", observedAt+1)
		clk.now = clk.now.Add(time.Second)
		source.receipt = currentGreen
		// The leader has opened its one follow-up. Its old verifier remains the anchor while the new check runs.
		g := &st.Project.Groups[0]
		g.DeliveryFollowup = &work.ProjectDeliveryCheckout{Revision: revision, ResourceGeneration: 1, ProofID: "accepted"}
		g.Previous, g.Board, g.Reverify, g.VerifiedBy, g.CheckedRevision = []string{"board"}, "follow-up", "accepted", "", ""
		st.Items = append(st.Items, work.Item{ID: "follow-up", State: work.ItemWaiting},
			work.Item{ID: "independent-check", ParentID: "follow-up", State: work.ItemRunning, AssigneeID: "bob", Generation: 1})
		st.Work.Participants[1].RoleGrants = []work.RoleGrant{{Key: "checker", Workspace: "read"}}
		st.Attempts = append(st.Attempts, work.Attempt{
			ID: "new-check", ExecutionRequestID: "new-check-run", Outcome: work.OutcomeOpen,
			ItemID: "independent-check", ParticipantID: "bob", Generation: 1, Snapshot: work.Snapshot{ConfigRevision: w.ConfigRevision, Schema: true, Role: "checker"},
		})
		// A custom team's originally accepted verifier had an implementation dependency.
		st.Items[2].After = []string{"author"}
		r.st.states[testWorkID] = st
		if _, err := tick.Execute(t.Context(), testWorkID); err != nil {
			t.Fatal(err)
		}
		st = r.st.states[testWorkID]
		if st.Project.DeliveryWatch.Latest.Proof.RunID != "recovery" {
			t.Fatal("the watch did not retain the newer green receipt")
		}
		binding := workskillv1.Binding{
			Ref:           workskillv1.AttemptRef{WorkID: testWorkID, ExecutionRequestID: "new-check-run"},
			HostAttemptID: "attempt", HostFence: "fence", HostGeneration: 1,
		}
		key, integrate := st.ProjectBox("independent-check")
		if !integrate {
			t.Fatal("follow-up did not use the already integrated workspace")
		}
		meta := skillMetadata{Native: true, Binding: binding, Project: &skillProjectWorkspace{
			Key: key, Integrate: true,
			Prepared: &projectWorkspaceVersion{Box: projectBoxKey(st, key), Generation: 1, Commit: commit, Digest: "fixture-tree", Mode: workbridgev1.WorkspaceRead},
		}}
		attempts := &watchAttemptBook{store: r.st}
		setSession := func() {
			t.Helper()
			raw, err := encodeSkillMetadata(meta)
			if err != nil {
				t.Fatal(err)
			}
			attempts.session.Data = raw
		}
		setSession()
		ws.WithProjectBoxes(attempts, resources, disk)
		source.receipt = oldGreen
		verdict, err := checks.runForDelivery(t.Context(), st, binding, "", "ci")
		if err != nil || verdict == nil || !verdict.Refuse || !strings.Contains(verdict.Message, "a newer receipt") {
			t.Fatalf("prepare accepted old green: %+v, %v", verdict, err)
		}
		// An old pending hand-in can exist from before the later observation.
		old, _ := checks.readDelivery(t.Context(), monitor, "ci", commit)
		if old == nil {
			t.Fatal("old fixture receipt is not a valid signature within the freshness window")
		}
		meta.Pending = &pendingSkillAction{Delivery: old}
		setSession()
		recorder := NewRecordResult(r.st).WithClock(clk).WithProjectDeliveryChecks(checks)
		record := func() acceptTree {
			tree := acceptTree{fixed: true, commit: commit, digest: "fixture-tree"}
			recorder.confirmProjectDelivery(t.Context(), st, meta, binding.Ref.ExecutionRequestID, &tree)
			return tree
		}
		if got := record().delivery; got != nil {
			t.Fatalf("terminal reread accepted old green: %+v", got)
		}
		source.receipt = currentGreen
		if got := record().delivery; got == nil || got.RunID != "recovery" {
			t.Fatalf("terminal reread did not accept the exact current green: %+v", got)
		}
		disk.head = strings.Repeat("b", 40)
		if v, err := ws.projectVerifierVersion(t.Context(), binding); err == nil || v.Commit != "" {
			t.Fatalf("follow-up mounted a different checkout: %+v %v", v, err)
		}
		meta.Pending, meta.Project.Prepared = nil, nil
		setSession()
		if v, err := ws.projectFolder(t.Context(), binding, workbridgev1.WorkspaceRead, true); err == nil ||
			!strings.Contains(err.Error(), "project_delivery_followup_checkout_changed") || v.RealPath != "" {
			t.Fatalf("initial follow-up workspace mounted a different checkout: %+v %v", v, err)
		}
	})
}
