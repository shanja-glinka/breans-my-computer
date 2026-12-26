package workruntime

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// CreationOutcome tells what one pass over a creation attempt did.
type CreationOutcome string

// Outcomes of ProcessCreation.
const (
	// CreationBuilt: the local work was built and its registration is queued for Core.
	CreationBuilt CreationOutcome = "built"
	// CreationRegistered: the registration of the attempt reached Core.
	CreationRegistered CreationOutcome = "registered"
	// CreationSkipped: the attempt needs nothing now, because it is built and registers by itself, is closed, or is
	// older than the attempt this computer holds.
	CreationSkipped CreationOutcome = "skipped"
	// CreationFailed: the attempt cannot succeed here and Core was told so.
	CreationFailed CreationOutcome = "failed"
	// CreationAbandoned: Core closed the attempt; the local work, if any, is marked abandoned and kept.
	CreationAbandoned CreationOutcome = "abandoned"
)

// CreationResult is the outcome of one pass; Code is the failure code reported to Core with CreationFailed.
type CreationResult struct {
	Outcome CreationOutcome
	Code    string
}

// creationCloseCode is the registration refusal code of a closed attempt.
const creationCloseCode = string(workbridgev1.CodeCreationClosed)

// ProcessCreation handles one creation attempt Core asked of this computer (IMPL-067 B5, R3-2). It builds the local
// work from the assembly revision once per work id and registers it as the success of the attempt; it reports to Core
// an attempt that cannot succeed here and writes nothing for it. Core hands an attempt out again after its lease, so
// every step is idempotent by the work id and the attempt: a second pass finds the memo and the work and builds
// nothing twice. Passes over one work id run one at a time. The local work is never deleted: a closed attempt only
// marks it abandoned, a new attempt on this computer returns it to open with the same revision, and another computer
// builds a work of its own.
type ProcessCreation struct {
	memoR     ports.CreationMemoReader
	memoW     ports.CreationMemoWriter
	states    workstate.Store
	create    *CreateFromRevision
	registrar workstate.Registrar
	reporter  ports.WorkCreationReporter
	locks     keyedLock
	// book, noteFolders and noteClock read and attach the note a creation continues (IMPL-071 Z7); nil without WithContinuations.
	book        workstate.NoteBook
	noteFolders FolderReader
	noteClock   ports.Clock
}

// NewProcessCreation wires the scenario to the memo, the store of the works, the build, the registrar of this
// computer (a CreationRegistrar, so a closed attempt marks the work abandoned) and the reporter of failures.
func NewProcessCreation(memoR ports.CreationMemoReader, memoW ports.CreationMemoWriter, states workstate.Store, create *CreateFromRevision, registrar workstate.Registrar, reporter ports.WorkCreationReporter) *ProcessCreation {
	return &ProcessCreation{memoR: memoR, memoW: memoW, states: states, create: create, registrar: registrar, reporter: reporter, locks: keyedLock{held: map[string]*lockEntry{}}}
}

// Execute handles one creation of the owner ownerID. An error is not final and leaves the attempt as it was, so Core's
// redelivery after the lease asks again.
func (uc *ProcessCreation) Execute(ctx context.Context, c ports.WorkCreation, ownerID string) (CreationResult, error) {
	if c.WorkID == "" || c.Attempt <= 0 || c.AssemblyRevisionID == "" {
		return CreationResult{}, fmt.Errorf("%w: a creation needs a work, an attempt and an assembly revision", work.ErrInvalid)
	}
	defer uc.locks.lock(c.WorkID)()
	memo, known, err := uc.memoR.CreationMemo(ctx, c.WorkID)
	if err != nil {
		return CreationResult{}, err
	}
	if known && (memo.Attempt > c.Attempt || memo.State == ports.CreationRegistered || (memo.Attempt == c.Attempt && memo.State != ports.CreationOpen)) {
		return CreationResult{Outcome: CreationSkipped}, nil
	}
	st, err := uc.states.Load(ctx, c.WorkID)
	exists := err == nil
	if err != nil && !errors.Is(err, workstate.ErrUnknownWork) {
		return CreationResult{}, fmt.Errorf("load work %q: %w", c.WorkID, err)
	}
	folder := c.ProjectFolder
	if folder.TrialOf != "" || folder.TrialDraft != "" || folder.TrialSource != "" || folder.TrialAttempt != 0 || st.Trial.Active() {
		if !folder.Valid() || folder.TrialOf == "" || folder.TrialOf == c.WorkID || c.ContinueFromWorkID != "" ||
			c.OwnerID != "" && c.OwnerID != ownerID || exists && (st.Work.OwnerID != ownerID || !sameTrial(st.Trial, trialOf(folder))) {
			return uc.fail(ctx, c, workbridgev1.CreationFailAssembly)
		}
	}
	// The note the owner asked to continue is read before anything is built: a note that cannot be read fails the creation and builds nothing.
	// A work that holds its continuation already needs no read.
	var note *continuationNote
	if !exists || st.Continuation == nil {
		var code string
		if note, code, err = uc.readContinuation(ctx, c); err != nil {
			return CreationResult{}, err
		} else if code != "" {
			return uc.fail(ctx, c, code)
		}
	}
	if exists && st.Continuation == nil && c.ContinueFromWorkID == "" && folderWish(c).SameAsWorkID != "" && st.Work.OwnerID == ownerID {
		note, err = uc.create.projects.previousNote(ctx, c.WorkID, ownerID, c.ProjectFolder.SameAsWorkID)
		if err != nil {
			return CreationResult{}, err
		}
	}
	if known && memo.Attempt == c.Attempt {
		return uc.resume(ctx, c, ownerID, memo, st, exists, note)
	}
	if exists && st.Work.ConfigRevision != c.AssemblyRevisionID {
		// A new attempt never changes the assembly of the work; another assembly is another conversation.
		return uc.fail(ctx, c, workbridgev1.CreationFailAssembly)
	}
	var plan CreationPlan
	if !exists {
		if plan, err = uc.create.Prepare(ctx, c.WorkID, ownerID, c.AssemblyRevisionID, hostCapabilities(c), folderWish(c), c.WantStack); err != nil {
			return uc.refusal(ctx, c, err)
		}
	}
	begun, err := uc.memoW.BeginCreation(ctx, c.WorkID, c.Attempt, c.AssemblyRevisionID, exists)
	if err != nil {
		return CreationResult{}, err
	}
	if !begun {
		return CreationResult{Outcome: CreationSkipped}, nil
	}
	if exists {
		if err := uc.attachContinuation(ctx, c, note); err != nil {
			return CreationResult{}, err
		}
		return uc.registerDirect(ctx, st.Work)
	}
	return uc.build(ctx, c, plan, note)
}

// resume continues the open attempt this computer holds: it builds the work when the build did not finish, and
// registers a work the creation registers itself. A work built for the outbox registers by delivery.
func (uc *ProcessCreation) resume(ctx context.Context, c ports.WorkCreation, ownerID string, memo ports.CreationMemo, st work.State, exists bool, note *continuationNote) (CreationResult, error) {
	switch {
	case !exists:
		plan, err := uc.create.Prepare(ctx, c.WorkID, ownerID, c.AssemblyRevisionID, hostCapabilities(c), folderWish(c), c.WantStack)
		if err != nil {
			return uc.refusal(ctx, c, err)
		}
		return uc.build(ctx, c, plan, note)
	case memo.Direct:
		if err := uc.attachContinuation(ctx, c, note); err != nil {
			return CreationResult{}, err
		}
		return uc.registerDirect(ctx, st.Work)
	}
	// A work built for the outbox registers by delivery; a note that was not attached before a stop is attached now.
	if err := uc.attachContinuation(ctx, c, note); err != nil {
		return CreationResult{}, err
	}
	return CreationResult{Outcome: CreationSkipped}, nil
}

// build writes the local work of the plan; a refusal is reported to Core.
func (uc *ProcessCreation) build(ctx context.Context, c ports.WorkCreation, plan CreationPlan, note *continuationNote) (CreationResult, error) {
	if source := folderWish(c).SameAsWorkID; c.ContinueFromWorkID == "" && source != "" && plan.Workspace != "" {
		// Core can confirm the audience of a new Work only after it has a registration.
		if err := uc.rememberProject(ctx, c, source); err != nil {
			return CreationResult{}, err
		}
	}
	plan.NoService = c.NoCooperation // the switch of the creation, frozen by Core, is the same on every redelivery
	if err := uc.create.Build(ctx, plan); err != nil {
		return uc.refusal(ctx, c, err)
	}
	if err := uc.attachContinuation(ctx, c, note); err != nil {
		return CreationResult{}, err
	}
	return CreationResult{Outcome: CreationBuilt}, nil
}

// registerDirect registers a work that existed before the attempt. The registrar marks the attempt registered, or
// abandoned when Core closed it.
func (uc *ProcessCreation) registerDirect(ctx context.Context, w work.Work) (CreationResult, error) {
	err := uc.registrar.Register(ctx, w)
	if err == nil {
		return CreationResult{Outcome: CreationRegistered}, nil
	}
	if refused, ok := errors.AsType[*workstate.RefusedError](err); ok && refused.Reason == creationCloseCode {
		return CreationResult{Outcome: CreationAbandoned}, nil
	}
	return CreationResult{}, fmt.Errorf("register work %q: %w", w.ID, err)
}

// refusal reports a *CreationRefusal to Core; any other error is returned as it is.
func (uc *ProcessCreation) refusal(ctx context.Context, c ports.WorkCreation, err error) (CreationResult, error) {
	if refused, ok := errors.AsType[*CreationRefusal](err); ok {
		return uc.fail(ctx, c, refused.Code)
	}
	return CreationResult{}, err
}

// fail tells Core that the attempt cannot succeed here and closes it in the memo. An attempt Core has closed already
// is abandoned, not failed again.
func (uc *ProcessCreation) fail(ctx context.Context, c ports.WorkCreation, code string) (CreationResult, error) {
	if err := uc.reporter.FailCreation(ctx, c.WorkID, c.Attempt, code); err != nil {
		if !errors.Is(err, ports.ErrCreationClosed) {
			return CreationResult{}, fmt.Errorf("report failed creation of work %q: %w", c.WorkID, err)
		}
		if err := uc.memoW.AbandonCreation(ctx, c.WorkID, c.Attempt); err != nil {
			return CreationResult{}, err
		}
		return CreationResult{Outcome: CreationAbandoned}, nil
	}
	if err := uc.memoW.AbandonCreation(ctx, c.WorkID, c.Attempt); err != nil {
		return CreationResult{}, err
	}
	return CreationResult{Outcome: CreationFailed, Code: code}, nil
}

// CreationRegistrar is the registrar of a computer that also builds works from creations. A registration of a work
// whose creation attempt is open carries the attempt (the bridge reads it from the memo) and marks it registered when
// Core confirms it. When Core closes the attempt, or the work is bound to another host before its first registration,
// the work is marked abandoned and the registration is refused for good (creation_closed), so the delivery stops and
// the work is kept, never deleted. A work with no open attempt registers as before.
type CreationRegistrar struct {
	projects *ProcessCreation
	inner    workstate.Registrar
	memoR    ports.CreationMemoReader
	memoW    ports.CreationMemoWriter
}

var _ workstate.Registrar = (*CreationRegistrar)(nil)

// NewCreationRegistrar wraps the registrar of this computer with the creation memo.
func NewCreationRegistrar(inner workstate.Registrar, memoR ports.CreationMemoReader, memoW ports.CreationMemoWriter) *CreationRegistrar {
	return &CreationRegistrar{inner: inner, memoR: memoR, memoW: memoW}
}

// Register registers w with Core, as the success of its open creation attempt when it has one.
func (r *CreationRegistrar) Register(ctx context.Context, w work.Work) error {
	memo, known, err := r.memoR.CreationMemo(ctx, w.ID)
	if err != nil {
		return err
	}
	if !known || memo.State == ports.CreationRegistered {
		return r.inner.Register(ctx, w)
	}
	if memo.State == ports.CreationAbandoned {
		return &workstate.RefusedError{Reason: creationCloseCode}
	}
	err = r.inner.Register(ctx, w)
	switch {
	case err == nil:
		if r.projects != nil {
			if err := r.projects.attachProject(ctx, w, memo.Attempt); err != nil {
				return err
			}
		}
		return r.memoW.RegisteredCreation(ctx, w.ID, memo.Attempt)
	case creationClosed(err):
		if aerr := r.memoW.AbandonCreation(ctx, w.ID, memo.Attempt); aerr != nil {
			return aerr
		}
		return &workstate.RefusedError{Reason: creationCloseCode}
	}
	return err
}

// creationClosed reports whether err is the end of a creation attempt: Core closed it, or the work is bound to another
// host before it ever registered.
func creationClosed(err error) bool {
	if errors.Is(err, workstate.ErrBoundElsewhere) {
		return true
	}
	we, ok := errors.AsType[*wire.Error](err)
	return ok && we.Code == workbridgev1.CodeCreationClosed
}

// keyedLock serializes the callers of one key and lets the others pass.
type keyedLock struct {
	mu   sync.Mutex
	held map[string]*lockEntry
}

// lockEntry is the lock of one key with the number of callers that hold or wait for it.
type lockEntry struct {
	mu   sync.Mutex
	refs int
}

// lock takes the lock of key and returns the function that releases it.
func (k *keyedLock) lock(key string) func() {
	k.mu.Lock()
	e := k.held[key]
	if e == nil {
		e = &lockEntry{}
		k.held[key] = e
	}
	e.refs++
	k.mu.Unlock()
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		k.mu.Lock()
		e.refs--
		if e.refs == 0 {
			delete(k.held, key)
		}
		k.mu.Unlock()
	}
}

// hostCapabilities returns what Core says the computer announced, as the creation carries it.
func hostCapabilities(c ports.WorkCreation) ports.HostCapabilities {
	return ports.HostCapabilities{
		Known: c.CapabilitiesKnown, Names: c.Capabilities,
		LoginKnown: c.LoginKnown, Required: c.RequiredProviders, LoggedIn: c.LoggedInProviders,
	}
}
