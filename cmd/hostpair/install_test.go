package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/adapters/serviceauth"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/hostv1"

	orch "github.com/shanja-glinka/agent-threads/services/main/internal/domain/orchestration"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/personalv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/adapters/personalkey"
)

// fakeInstallAPI plays the Orchestrator for the program: it checks the proofs the program signs and answers the polls from a
// script.
type fakeInstallAPI struct {
	t        *testing.T
	public   ed25519.PublicKey
	started  *personalv1.InstallStartRequest
	answers  []personalv1.InstallPollResponse
	pollErrs int
	polls    int
	enrolled *personalv1.EnrollRequest
	// enrollErrs makes the first enrollments fail the way a lost answer does: the call errors although the server committed.
	enrollErrs int
}

func (f *fakeInstallAPI) InstallStart(_ context.Context, in personalv1.InstallStartRequest) (personalv1.InstallStarted, error) {
	signed := personalv1.InstallStartSigningBytes(in.Token, in.HostID, in.PublicKey, in.MachineName, in.OS)
	if len(in.PublicKey) != ed25519.PublicKeySize || !ed25519.Verify(in.PublicKey, signed, in.Signature) {
		f.t.Fatal("the start request is not signed by the machine key")
	}
	f.started = &in
	return personalv1.InstallStarted{ID: "req-1", UserCode: "ABCD-EFGH", ExpiresAt: time.Date(2026, 11, 24, 12, 10, 0, 0, time.UTC)}, nil
}

func (f *fakeInstallAPI) InstallPoll(_ context.Context, in personalv1.InstallPollRequest) (personalv1.InstallPollResponse, error) {
	if time.Since(time.UnixMilli(in.IssuedAt)).Abs() > time.Minute || !ed25519.Verify(f.public, personalv1.InstallPollSigningBytes(in.ID, in.IssuedAt), in.Signature) {
		f.t.Fatal("the poll is not signed by the machine key or is stale")
	}
	f.polls++
	if f.pollErrs > 0 {
		f.pollErrs--
		return personalv1.InstallPollResponse{}, wire.NewError(wire.CodeUnavailable, "network")
	}
	answer := f.answers[0]
	if len(f.answers) > 1 {
		f.answers = f.answers[1:]
	}
	return answer, nil
}

func (f *fakeInstallAPI) Enroll(_ context.Context, in personalv1.EnrollRequest) (personalv1.Worker, error) {
	f.enrolled = &in
	if f.enrollErrs > 0 {
		f.enrollErrs--
		return personalv1.Worker{}, wire.NewError(wire.CodeUnavailable, "answer lost")
	}
	return personalv1.Worker{HostID: in.HostID, State: "active"}, nil
}

func installIdentity(t *testing.T) (personalkey.Identity, ed25519.PrivateKey) {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return personalkey.Identity{HostID: "my-computer-abc123", PublicKey: public}, private
}

func TestInstallStartPrintsTheRequestAndSignsWithTheMachineKey(t *testing.T) {
	identity, key := installIdentity(t)
	api := &fakeInstallAPI{t: t, public: identity.PublicKey}
	var out bytes.Buffer
	if err := installStart(context.Background(), api, identity, key, nil, "ci1.token", &out); err != nil {
		t.Fatal(err)
	}
	var printed installStartOut
	if err := json.Unmarshal(out.Bytes(), &printed); err != nil || printed.ID != "req-1" || printed.UserCode != "ABCD-EFGH" {
		t.Fatalf("printed %q, %v", out.String(), err)
	}
	if api.started == nil || api.started.Token != "ci1.token" || api.started.HostID != identity.HostID || api.started.OS == "" {
		t.Fatalf("started %+v", api.started)
	}
	if err := installStart(context.Background(), api, identity, key, nil, "", &out); err == nil {
		t.Fatal("an empty token started a request")
	}
}

func TestInstallWaitEnrollsOnceTheOwnerConfirmed(t *testing.T) {
	identity, key := installIdentity(t)
	api := &fakeInstallAPI{t: t, public: identity.PublicKey, pollErrs: 2, answers: []personalv1.InstallPollResponse{
		{State: "pending"},
		{State: "approved", Challenge: &personalv1.ChallengeResponse{Header: wire.V1(), ID: "ch-1", Token: "tok", HostID: identity.HostID, OwnerID: "owner-1", ExpiresAt: time.Now().Add(time.Minute)}},
	}}
	var out bytes.Buffer
	if err := installWait(context.Background(), api, identity, key, "req-1", time.Millisecond, time.Minute, &out); err != nil {
		t.Fatal(err)
	}
	if api.enrolled == nil || api.enrolled.ChallengeID != "ch-1" || api.enrolled.OwnerID != "owner-1" || api.enrolled.OwnLoginConsent {
		t.Fatalf("enrolled %+v: a computer with its program alone asks for no sign-in consent", api.enrolled)
	}
	enrolled := orch.PersonalEnrollment{ChallengeID: api.enrolled.ChallengeID, Token: api.enrolled.Token, OwnerID: api.enrolled.OwnerID, HostID: api.enrolled.HostID, PublicKey: api.enrolled.PublicKey, Signature: api.enrolled.Signature}
	if !enrolled.Proves() {
		t.Fatal("the enrollment proof does not verify")
	}
	if api.polls != 4 || !strings.Contains(out.String(), identity.HostID) {
		t.Fatalf("polls %d, printed %q", api.polls, out.String())
	}
}

func TestInstallWaitStopsOnExpiryForeignApprovalAndLostNetwork(t *testing.T) {
	identity, key := installIdentity(t)
	expired := &fakeInstallAPI{t: t, public: identity.PublicKey, answers: []personalv1.InstallPollResponse{{State: "expired"}}}
	if err := installWait(context.Background(), expired, identity, key, "req-1", time.Millisecond, time.Minute, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired request: %v", err)
	}
	foreign := &fakeInstallAPI{t: t, public: identity.PublicKey, answers: []personalv1.InstallPollResponse{{State: "approved", Challenge: &personalv1.ChallengeResponse{ID: "c", Token: "t", HostID: "another", OwnerID: "o"}}}}
	if err := installWait(context.Background(), foreign, identity, key, "req-1", time.Millisecond, time.Minute, &bytes.Buffer{}); err == nil || foreign.enrolled != nil {
		t.Fatalf("an approval for another machine enrolled: %v", err)
	}
	down := &fakeInstallAPI{t: t, public: identity.PublicKey, pollErrs: 1 << 20, answers: []personalv1.InstallPollResponse{{State: "pending"}}}
	err := installWait(context.Background(), down, identity, key, "req-1", time.Microsecond, time.Minute, &bytes.Buffer{})
	var we *wire.Error
	if err == nil || !errors.As(err, &we) || down.polls != installPollFailures {
		t.Fatalf("a lost network: %v after %d polls", err, down.polls)
	}
	if err := installWait(context.Background(), down, identity, key, "", time.Millisecond, time.Minute, &bytes.Buffer{}); err == nil {
		t.Fatal("an empty request id was followed")
	}
}

func TestInstallWaitRecoversFromALostEnrollmentAnswer(t *testing.T) {
	identity, key := installIdentity(t)
	approved := personalv1.InstallPollResponse{State: "approved", Challenge: &personalv1.ChallengeResponse{Header: wire.V1(), ID: "ch-1", Token: "tok", HostID: identity.HostID, OwnerID: "owner-1", ExpiresAt: time.Now().Add(time.Minute)}}
	// The enrollment committed on the server, its answer was lost; the next signed poll says the computer is connected.
	lost := &fakeInstallAPI{t: t, public: identity.PublicKey, enrollErrs: 1, answers: []personalv1.InstallPollResponse{approved, {State: "connected"}}}
	var out bytes.Buffer
	if err := installWait(context.Background(), lost, identity, key, "req-1", time.Millisecond, time.Minute, &out); err != nil {
		t.Fatalf("a lost enrollment answer stranded the computer: %v", err)
	}
	if !strings.Contains(out.String(), identity.HostID) || lost.polls != 2 {
		t.Fatalf("printed %q after %d polls", out.String(), lost.polls)
	}
	// Nothing was enrolled: the next poll hands out a fresh approval and the enrollment is tried again.
	retried := &fakeInstallAPI{t: t, public: identity.PublicKey, enrollErrs: 1, answers: []personalv1.InstallPollResponse{approved}}
	if err := installWait(context.Background(), retried, identity, key, "req-1", time.Millisecond, time.Minute, &bytes.Buffer{}); err != nil || retried.polls != 2 {
		t.Fatalf("a failed enrollment was not retried: %v after %d polls", err, retried.polls)
	}
	// An enrollment that keeps failing ends with an error, not an endless loop.
	broken := &fakeInstallAPI{t: t, public: identity.PublicKey, enrollErrs: 1 << 20, answers: []personalv1.InstallPollResponse{approved}}
	if err := installWait(context.Background(), broken, identity, key, "req-1", time.Microsecond, time.Minute, &bytes.Buffer{}); err == nil || broken.polls != installPollFailures {
		t.Fatalf("a broken enrollment: %v after %d polls", err, broken.polls)
	}
}

func TestResumeReplacementRequiresLiveAuthorityForStagedKey(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := personalkey.Identity{HostID: "fixture", Generation: 1, PublicKey: pub}
	verifier := serviceauth.NewPersonalVerifier(func(_ context.Context, host string) (serviceauth.PersonalPeer, bool, error) {
		return serviceauth.PersonalPeer{PublicKey: pub, Generation: 1, State: "active"}, host == id.HostID, nil
	}, nil)
	mux := http.NewServeMux()
	mux.Handle(personalv1.ScopePath, verifier.VerifyHTTP(hostv1.RouteClass, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(personalv1.ScopeResponse{Header: wire.V1(), State: "active"}); err != nil {
			t.Error(err)
		}
	})))
	server := httptest.NewServer(mux)
	defer server.Close()
	if err := verifyReplacement(t.Context(), server.URL, id, key); err != nil {
		t.Fatal(err)
	}
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if verifyReplacement(t.Context(), server.URL, id, other) == nil {
		t.Fatal("unregistered key confirmed")
	}
}
