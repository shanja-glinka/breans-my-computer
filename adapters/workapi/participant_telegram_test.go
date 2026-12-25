package workapi

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workskillv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/app/workruntime"
)

type telegramFixture struct {
	binding workskillv1.Binding
	call    workruntime.TelegramAuthorizeCall
	report  workruntime.TelegramReportCall
	err     error
}

func (f *telegramFixture) TelegramAuthorize(_ context.Context, b workskillv1.Binding, c workruntime.TelegramAuthorizeCall) (workruntime.TelegramGrant, error) {
	f.binding, f.call = b, c
	if f.err != nil {
		return workruntime.TelegramGrant{}, f.err
	}
	return workruntime.TelegramGrant{GrantID: "work-grant", RandomID: 42}, nil
}

func (f *telegramFixture) TelegramReport(_ context.Context, b workskillv1.Binding, r workruntime.TelegramReportCall) error {
	f.binding, f.report = b, r
	return f.err
}

func telegramBinding() workskillv1.Binding {
	return workskillv1.Binding{Ref: workskillv1.AttemptRef{WorkID: "work", ExecutionRequestID: "execution"}, HostAttemptID: "host-attempt", HostFence: "fence", HostGeneration: 3}
}

func TestParticipantTelegramSocketCarriesTheGrantAndTheReceipt(t *testing.T) {
	fixture := &telegramFixture{}
	deps := nopDeps()
	deps.ParticipantTelegram = fixture
	client := NewClient(startServer(t, deps), time.Second)
	grant, err := client.TelegramAuthorize(t.Context(), telegramBinding(), TelegramAuthorizeRequest{Tool: "telegram_send", ActionKey: "attempt:telegram_send:ab", Peer: "@andrea", Summary: "send to @andrea: hi"})
	if err != nil || grant.GrantID != "work-grant" || grant.RandomID != 42 {
		t.Fatalf("grant %+v, %v", grant, err)
	}
	if fixture.binding != telegramBinding() || fixture.call.ActionKey != "attempt:telegram_send:ab" || fixture.call.Peer != "@andrea" || fixture.call.Tool != "telegram_send" {
		t.Fatalf("the work core saw %+v %+v", fixture.binding, fixture.call)
	}
	if err := client.TelegramReport(t.Context(), telegramBinding(), TelegramReportRequest{GrantID: "work-grant", Status: "confirmed", MessageIDs: []int{5}}); err != nil {
		t.Fatal(err)
	}
	if fixture.report.GrantID != "work-grant" || fixture.report.Status != "confirmed" || len(fixture.report.MessageIDs) != 1 || fixture.report.MessageIDs[0] != 5 {
		t.Fatalf("report %+v", fixture.report)
	}
}

func TestParticipantTelegramSocketKeepsARefusalTyped(t *testing.T) {
	fixture := &telegramFixture{err: &workruntime.TelegramRefusal{Code: workruntime.TelegramCodeHeld, Message: "wait"}}
	deps := nopDeps()
	deps.ParticipantTelegram = fixture
	client := NewClient(startServer(t, deps), time.Second)
	_, err := client.TelegramAuthorize(t.Context(), telegramBinding(), TelegramAuthorizeRequest{Tool: "telegram_send", ActionKey: "k", Peer: "p", Summary: "s"})
	if refusal, ok := errors.AsType[*TelegramRefusal](err); !ok || refusal.Code != workruntime.TelegramCodeHeld || refusal.Message != "wait" {
		t.Fatalf("a refusal lost its type: %v", err)
	}
	// A failure of the work core's own store is a remote error, not a refusal: the host then sends nothing.
	fixture.err = errors.New("store down")
	_, err = client.TelegramAuthorize(t.Context(), telegramBinding(), TelegramAuthorizeRequest{Tool: "telegram_send", ActionKey: "k", Peer: "p", Summary: "s"})
	if _, refused := errors.AsType[*TelegramRefusal](err); refused || err == nil {
		t.Fatalf("a store failure was taken for a refusal: %v", err)
	}
}

func TestParticipantTelegramWithoutAGateRefusesEveryWrite(t *testing.T) {
	client := NewClient(startServer(t, nopDeps()), time.Second)
	_, err := client.TelegramAuthorize(t.Context(), telegramBinding(), TelegramAuthorizeRequest{Tool: "telegram_send", ActionKey: "k", Peer: "p", Summary: "s"})
	if _, ok := errors.AsType[*TelegramRefusal](err); !ok {
		t.Fatalf("a core without the gate did not refuse: %v", err)
	}
}

func TestParticipantTelegramRequestBounds(t *testing.T) {
	for name, req := range map[string]TelegramAuthorizeRequest{
		"no tool": {ActionKey: "k", Peer: "p", Summary: "s"}, "no key": {Tool: "telegram_send", Peer: "p", Summary: "s"},
		"no peer": {Tool: "telegram_send", ActionKey: "k", Summary: "s"}, "no summary": {Tool: "telegram_send", ActionKey: "k", Peer: "p"},
		"long key": {Tool: "telegram_send", ActionKey: string(make([]byte, 600)), Peer: "p", Summary: "s"},
	} {
		if err := validateTelegramRequest(participantTelegramRequest{Binding: telegramBinding(), Phase: TelegramPhaseAuthorize, Authorize: &req}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	for name, req := range map[string]TelegramReportRequest{
		"no grant": {Status: "confirmed"}, "bad status": {GrantID: "g", Status: "sent"}, "bad id": {GrantID: "g", Status: "confirmed", MessageIDs: []int{0}},
		"long peer": {GrantID: "g", Status: "failed", Peer: strings.Repeat("п", 65)}, "peer with a newline": {GrantID: "g", Status: "failed", Peer: "@a\nb"},
		"bad code": {GrantID: "g", Status: "failed", Code: "Flood Wait"}, "long code": {GrantID: "g", Status: "failed", Code: strings.Repeat("a", 33)},
	} {
		if err := validateTelegramRequest(participantTelegramRequest{Binding: telegramBinding(), Phase: TelegramPhaseReport, Report: &req}); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if err := validateTelegramRequest(participantTelegramRequest{Binding: telegramBinding(), Phase: "other"}); err == nil {
		t.Error("an unknown phase was accepted")
	}
	for name, req := range map[string]TelegramReportRequest{
		"plain":       {GrantID: "g", Status: "confirmed", MessageIDs: []int{5}},
		"with labels": {GrantID: "g", Status: "failed", Peer: "@andrea", Code: "flood_wait"},
		"title":       {GrantID: "g", Status: "failed", Peer: "Andrea Rossini"},
		"64 runes":    {GrantID: "g", Status: "failed", Peer: strings.Repeat("п", 64)},
	} {
		if err := validateTelegramRequest(participantTelegramRequest{Binding: telegramBinding(), Phase: TelegramPhaseReport, Report: &req}); err != nil {
			t.Errorf("%s was refused: %v", name, err)
		}
	}
}

func TestParticipantTelegramSocketCarriesTheReportLabels(t *testing.T) {
	fixture := &telegramFixture{}
	deps := nopDeps()
	deps.ParticipantTelegram = fixture
	client := NewClient(startServer(t, deps), time.Second)
	if err := client.TelegramReport(t.Context(), telegramBinding(), TelegramReportRequest{GrantID: "work-grant", Status: "failed", Peer: "@andrea", Code: "flood_wait"}); err != nil {
		t.Fatal(err)
	}
	if fixture.report.Peer != "@andrea" || fixture.report.Code != "flood_wait" || fixture.report.Status != "failed" {
		t.Fatalf("report %+v", fixture.report)
	}
}
