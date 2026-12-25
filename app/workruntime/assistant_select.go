package workruntime

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/shanja-glinka/agent-threads/services/main/internal/domain/attachment"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workleasev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// AssistantLeases reads the verified lease of a Work scope from the protected local lane. The Host verifies Core's
// signature and freshness before it answers; an answer that does not belong to the scope is refused here as well.
type AssistantLeases interface {
	Lease(ctx context.Context, scope workleasev1.WorkScope) (workleasev1.Lease, error)
}

// AssistantSelectJournal is the part of the journal the route selector reads and writes.
type AssistantSelectJournal interface {
	SaveAssistantGrant(ctx context.Context, grant workleasev1.RouteGrant) error
	AssistantStartsOfLease(ctx context.Context, leaseID string) (int64, error)
	AssistantStopEpoch(ctx context.Context, workID string) (int64, error)
}

// ErrAssistantNoRoute reports an owner message the local lane cannot take: the lease does not name exactly one participant with
// its manifest, its turns are used up, the message has neither text nor files, or it carries files.
// The command stays accepted; nothing is started.
var ErrAssistantNoRoute = errors.New("assistant route: the local lane cannot take this input")

// AssistantSelector takes an accepted owner message of a managed Work to one local start of its representative (IMPL-083 phase 4 §4.4,
// §5.1): it reads the verified lease of the scope, keeps its grant in the journal and reserves the Start with its outbox.
type AssistantSelector struct {
	leases   AssistantLeases
	journal  AssistantSelectJournal
	dispatch *AssistantDispatch
	newID    func() (string, error)
	clock    ports.Clock
	refresh  atomic.Pointer[ScopeRefresh]
}

// ScopeRefresh asks Core for the current route of the Work of scope, records it, and reports whether the Work moved to a later route
// epoch (IMPL-083 phase 4 rotation).
type ScopeRefresh func(ctx context.Context, scope workleasev1.WorkScope) (bool, error)

// WithScopeRefresh lets a claim whose lease the Host no longer gives ask Core whether the Work moved to a later route epoch; a claim of
// a Work that moved is routed again under the new scope instead of going back to the schedule. It may be set while the lane runs, and
// returns s.
func (s *AssistantSelector) WithScopeRefresh(f ScopeRefresh) *AssistantSelector {
	s.refresh.Store(&f)
	return s
}

// moved reports whether the Work of scope moved to a later route epoch; without a refresh it never did.
func (s *AssistantSelector) moved(ctx context.Context, scope workleasev1.WorkScope) bool {
	f := s.refresh.Load()
	if f == nil || *f == nil {
		return false
	}
	ok, err := (*f)(ctx, scope)
	return err == nil && ok
}

// NewAssistantSelector wires the selector; every dependency is required.
func NewAssistantSelector(leases AssistantLeases, journal AssistantSelectJournal, dispatch *AssistantDispatch, newID func() (string, error), clock ports.Clock) *AssistantSelector {
	return &AssistantSelector{leases: leases, journal: journal, dispatch: dispatch, newID: newID, clock: clock}
}

// lease returns the verified lease of exactly this scope.
func (s *AssistantSelector) lease(ctx context.Context, scope workleasev1.WorkScope) (workleasev1.Lease, error) {
	l, err := s.leases.Lease(ctx, scope)
	if err != nil {
		return l, err
	}
	if l.Grant.Scope != scope || l.Grant.Route != workleasev1.RouteLocal {
		return workleasev1.Lease{}, workleasev1.ErrInvalid
	}
	return l, nil
}

// EnsureScope records the local grant of a scope the journal does not know yet, so that the ordered intake can take its inputs.
func (s *AssistantSelector) EnsureScope(ctx context.Context, scope workleasev1.WorkScope) error {
	l, err := s.lease(ctx, scope)
	if err != nil {
		return err
	}
	return s.journal.SaveAssistantGrant(ctx, l.Grant)
}

// AssistantClaims is the journal of the local claims (IMPL-083 phase 4 L4W): the claim of an owner message the route could not take is
// retried later, and a claim the local lane cannot take goes back to the general schedule.
type AssistantClaims interface {
	DueLocalClaims(ctx context.Context, limit int) ([]workstate.LocalClaim, error)
	DeferLocalClaim(ctx context.Context, claim workstate.LocalClaim, maxTries int) error
	ReleaseLocalClaim(ctx context.Context, claim workstate.LocalClaim) error
}

// assistantClaimTries is how many times the route tries a claim before it gives the item back to the general schedule.
const assistantClaimTries = 6

// RouteOwnerInput reserves one local start for an accepted owner message. A replay of the same input finds its earlier start and
// reserves nothing again: the item has an open attempt, so the journal refuses a second one. When the journal keeps local claims,
// a claim the lane cannot take is released and any other failure is retried later (RetryClaims).
func (s *AssistantSelector) RouteOwnerInput(ctx context.Context, input workbridgev1.WorkInput, command workstate.SiteCommand) error {
	claim, err := ownerInputClaim(input, command)
	if err != nil {
		return err
	}
	return s.settleClaim(ctx, claim, s.RouteClaim(ctx, claim))
}

// RetryClaims routes up to limit claims whose retry is due and returns how many it reserved. Without a journal of claims it does nothing.
func (s *AssistantSelector) RetryClaims(ctx context.Context, limit int) (int, error) {
	claims, ok := s.journal.(AssistantClaims)
	if !ok {
		return 0, nil
	}
	due, err := claims.DueLocalClaims(ctx, limit)
	if err != nil {
		return 0, err
	}
	var routed int
	var failed []error
	for _, c := range due {
		if ctx.Err() != nil {
			break
		}
		if err := s.settleClaim(ctx, c, s.RouteClaim(ctx, c)); err != nil {
			failed = append(failed, err)
			continue
		}
		routed++
	}
	return routed, errors.Join(failed...)
}

// settleClaim records the outcome of a route of claim in the journal of claims, when there is one, and returns err.
func (s *AssistantSelector) settleClaim(ctx context.Context, claim workstate.LocalClaim, err error) error {
	claims, ok := s.journal.(AssistantClaims)
	if err == nil || !ok || ctx.Err() != nil {
		return err
	}
	if errors.Is(err, ErrAssistantNoRoute) {
		return errors.Join(err, claims.ReleaseLocalClaim(ctx, claim))
	}
	return errors.Join(err, claims.DeferLocalClaim(ctx, claim, assistantClaimTries))
}

// RouteClaim reserves one local start for the claim of an owner message. A message with files goes back to the general schedule at once:
// the Bridge turn copies its files into the session of the turn and lets the model read them (IMPL-071 P7), the local turn does not yet.
func (s *AssistantSelector) RouteClaim(ctx context.Context, claim workstate.LocalClaim) error {
	text, itemID := claim.Text, claim.ItemID
	if (text == "" && len(claim.Files) == 0) || itemID == "" {
		return fmt.Errorf("%w: a claim without text, files or item", ErrAssistantNoRoute)
	}
	if attachment.IsImageRequest(text) {
		return fmt.Errorf("%w: image requests need the file output of a Bridge turn", ErrAssistantNoRoute)
	}
	if len(claim.Files) > 0 {
		return fmt.Errorf("%w: the message carries %d files, which only the Bridge turn stages", ErrAssistantNoRoute, len(claim.Files))
	}
	l, err := s.lease(ctx, claim.Scope)
	if err != nil && s.moved(ctx, claim.Scope) {
		// The claim is routed again from the journal, under the scope the Work moved to.
		return fmt.Errorf("assistant route: work %q moved to a later route epoch: %w", claim.Scope.WorkID, err)
	}
	if errors.Is(err, workleasev1.ErrInvalid) {
		// The verified lease of the scope is not a local one any more, such as after a rotation to Bridge.
		return errors.Join(ErrAssistantNoRoute, err)
	}
	if err != nil {
		return err
	}
	if len(l.Participants) != 1 {
		return fmt.Errorf("%w: the lease names %d participants", ErrAssistantNoRoute, len(l.Participants))
	}
	participant := l.Participants[0]
	manifest, ok := l.ManifestOf(participant)
	if !ok {
		return fmt.Errorf("%w: the lease carries no manifest", ErrAssistantNoRoute)
	}
	if err := s.journal.SaveAssistantGrant(ctx, l.Grant); err != nil {
		return err
	}
	used, err := s.journal.AssistantStartsOfLease(ctx, l.LeaseID)
	if err != nil {
		return err
	}
	counter := l.Grant.FirstCounter + used
	if counter > l.Grant.LastCounter {
		return fmt.Errorf("%w: the turns of the lease are used up", ErrAssistantNoRoute)
	}
	executionID, err := workleasev1.ExecutionID(l.Grant.Scope.WorkID, l.Grant.Scope.RouteEpoch, workleasev1.RouteLocal, counter)
	if err != nil {
		return err
	}
	stopEpoch, err := s.journal.AssistantStopEpoch(ctx, claim.Scope.WorkID)
	if err != nil {
		return err
	}
	turnID, err := s.newID()
	if err != nil {
		return err
	}
	payload := workleasev1.LocalInput{Text: text}
	if payload.Digest, err = payload.InputDigest(); err != nil {
		return err
	}
	req := workleasev1.StartRequest{
		Header: wire.V1(),
		Scope:  l.Grant.Scope, LeaseID: l.LeaseID, ExecutionRequestID: executionID,
		Grant: l.Grant, TurnID: turnID, ItemID: itemID, InputID: claim.InputID, WorkSeq: claim.WorkSeq,
		StopEpoch: stopEpoch, Participant: participant,
		Context: workleasev1.ContextKey{
			WorkID: l.Grant.Scope.WorkID, ItemID: itemID, ParticipantID: participant.ParticipantID, PrincipalID: l.Host.PrincipalID,
			WorkspaceID: l.Grant.Scope.ContainerID, ManifestDigest: participant.ManifestDigest, Class: workleasev1.OwnerDialogue,
		},
		TokenCap: l.Budget.TokensPerTurn, ResourceIDs: append([]string{}, l.ResourceIDs...),
		LocalVersion: workleasev1.LocalInputVersion, Payload: &payload, Manifest: &manifest,
	}
	if req.RequestDigest, err = req.StartDigest(); err != nil {
		return err
	}
	if err := req.ValidateForLocalVersion(workleasev1.LocalInputVersion); err != nil {
		return err
	}
	return s.dispatch.Reserve(ctx, req, nowMs(s.clock))
}

// ownerInputClaim is the claim of an accepted message of the owner that the local lane starts: its text, its files and the item it makes
// ready, which is the item of the message for an owner's message and the item that asked the question for a linked reply (IMPL-083 phase 4 Q).
func ownerInputClaim(input workbridgev1.WorkInput, command workstate.SiteCommand) (workstate.LocalClaim, error) {
	message, err := ownerMessage(command)
	if err != nil {
		return workstate.LocalClaim{}, err
	}
	// Do not reserve a local text-only turn for a request that needs a file in its reply.
	if attachment.IsImageRequest(message.Text) {
		return workstate.LocalClaim{}, fmt.Errorf("%w: image requests need the file output of a Bridge turn", ErrAssistantNoRoute)
	}
	itemID := message.ItemID
	switch input.Origin.SourceKind {
	case workleasev1.OwnerMessage:
	case workleasev1.LinkedReply:
		itemID = input.ItemID
	default:
		return workstate.LocalClaim{}, fmt.Errorf("%w: not a message of the owner", ErrAssistantNoRoute)
	}
	return workstate.LocalClaim{
		Scope: input.Scope, ItemID: itemID, InputID: input.Origin.InputID, WorkSeq: input.Origin.WorkSeq,
		Text: message.Text, Files: message.Files,
	}, nil
}

// ownerMessageOf reads the text and the item of an owner message from its command. A message of files alone has an empty text.
func ownerMessageOf(c workstate.SiteCommand) (text, itemID string, err error) {
	message, err := ownerMessage(c)
	if err != nil {
		return "", "", err
	}
	return message.Text, message.ItemID, nil
}

// ownerMessage reads an owner message of an item from its command. A message carries text, files or both; one with neither is refused.
func ownerMessage(c workstate.SiteCommand) (work.AcceptMessageInput, error) {
	op, err := siteInput(c.Op, sitePrefix+c.CommandID, c.Args)
	if err != nil {
		return work.AcceptMessageInput{}, err
	}
	message, ok := op.(work.AcceptMessageInput)
	if !ok || message.ItemID == "" {
		return work.AcceptMessageInput{}, fmt.Errorf("%w: not an owner message of an item", ErrAssistantNoRoute)
	}
	if message.Text == "" && len(message.Files) == 0 {
		return work.AcceptMessageInput{}, fmt.Errorf("%w: a message without text or files", ErrAssistantNoRoute)
	}
	return message, nil
}
