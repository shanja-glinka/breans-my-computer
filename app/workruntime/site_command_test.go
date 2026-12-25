package workruntime

import (
	"context"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/app/workids"
	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// siteCmd returns a leased site command for the test work, delivered for the first time.
func siteCmd(id, op, args string) workstate.SiteCommand {
	return workstate.SiteCommand{CommandID: id, WorkID: testWork().ID, Op: op, Args: []byte(args), DeliveryCount: 1}
}

// TestSiteCommandIsAppliedOnceAcrossRedelivery checks that a command delivered twice is applied once: the second
// delivery is a receipt replay, acknowledged already accepted, and the message and item ids are the ones derived from
// the site reference of the command on both deliveries.
func TestSiteCommandIsAppliedOnceAcrossRedelivery(t *testing.T) {
	ctx := context.Background()
	rg := newRig()
	rg.register(t)
	j := &fakeJournal{receipts: rg.st}
	p := &fakeProjector{leased: []workstate.SiteCommand{siteCmd("cmd-1", workbridgev1.OpAcceptMessage, `{"text":"write the summary"}`)}}
	uc := NewSiteCommands(rg.st, j, p)
	out, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Remote != nil || out.Acknowledged != 1 || len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckAccepted {
		t.Fatalf("first delivery: %+v, %v, acks %+v", out, err, p.acks)
	}
	p.leased = []workstate.SiteCommand{siteCmd("cmd-1", workbridgev1.OpAcceptMessage, `{"text":"write the summary"}`)}
	if _, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
		t.Fatalf("second delivery: %v", err)
	}
	if len(p.acks) != 2 || p.acks[1].Outcome != workstate.AckAlreadyAccepted {
		t.Fatalf("second delivery acks %+v, want already accepted", p.acks)
	}
	st, err := rg.st.Load(ctx, testWork().ID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	ref := sitePrefix + "cmd-1"
	if len(st.Messages) != 1 || st.Messages[0].ID != workids.MessageID(ref) || len(st.Items) != 1 || st.Items[0].ID != workids.ItemID(ref) {
		t.Fatalf("messages %+v, items %+v: ids are not the ones derived from the site reference", st.Messages, st.Items)
	}
}

// TestSiteCommandAndCLICommandWithTheSameRawIDDoNotCollide checks review B3b-machine F6: a CLI command "foo" and a site
// command "foo" have different receipts, so the site command is applied on its own, with ids of its own, and neither
// answers with the other's receipt or a domain conflict.
func TestSiteCommandAndCLICommandWithTheSameRawIDDoNotCollide(t *testing.T) {
	ctx := context.Background()
	rg := newRig()
	rg.register(t)
	cli := work.AcceptMessageInput{
		ItemID: workids.ItemID("foo"), MessageID: workids.MessageID("foo"), AuthorID: "human",
		Text: "from the terminal", AddressedTo: "alice",
	}
	if _, err := rg.command(t, "foo", "human", threadcore.OriginHuman, cli); err != nil {
		t.Fatalf("cli command: %v", err)
	}
	p := &fakeProjector{leased: []workstate.SiteCommand{siteCmd("foo", workbridgev1.OpAcceptMessage, `{"text":"from the site"}`)}}
	if _, err := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
		t.Fatalf("site command: %v", err)
	}
	if len(p.acks) != 1 || p.acks[0].Outcome != workstate.AckAccepted {
		t.Fatalf("site command acks %+v, want accepted on its own receipt", p.acks)
	}
	st, err := rg.st.Load(ctx, testWork().ID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(st.Messages) != 2 || len(st.Items) != 2 || st.Messages[0].ID == st.Messages[1].ID || st.Items[0].ID == st.Items[1].ID {
		t.Fatalf("messages %+v, items %+v: the site command did not get its own ids", st.Messages, st.Items)
	}
}

// TestSiteCommandForAnUnknownWorkIsHeldUntilItsLastDelivery checks review B3b-machine F8 and design Assignment: a command for a
// work the computer does not know is left unacknowledged on the first two deliveries, so Core leases it again, and it
// is refused with work_not_registered on the third. No store write follows it.
func TestSiteCommandForAnUnknownWorkIsHeldUntilItsLastDelivery(t *testing.T) {
	ctx := context.Background()
	rg := newRig()
	p := &fakeProjector{}
	uc := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p)
	for delivery := 1; delivery < workbridgev1.UnknownWorkDeliveries; delivery++ {
		p.leased = []workstate.SiteCommand{{
			CommandID: "cmd-2", WorkID: "no-such-work", Op: workbridgev1.OpStop,
			Args: []byte(`{"itemId":"i"}`), DeliveryCount: delivery,
		}}
		out, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll)
		if err != nil || out.Remote != nil || out.Acknowledged != 0 || len(p.acks) != 0 {
			t.Fatalf("delivery %d: %+v, %v, acks %+v; want no acknowledgement", delivery, out, err, p.acks)
		}
	}
	p.leased = []workstate.SiteCommand{{
		CommandID: "cmd-2", WorkID: "no-such-work", Op: workbridgev1.OpStop,
		Args: []byte(`{"itemId":"i"}`), DeliveryCount: workbridgev1.UnknownWorkDeliveries,
	}}
	out, err := uc.Execute(ctx, workbridgev1.MaxCommandsPerPoll)
	if err != nil || out.Acknowledged != 1 || len(p.acks) != 1 {
		t.Fatalf("last delivery: %+v, %v, acks %+v", out, err, p.acks)
	}
	if ack := p.acks[0]; ack.Outcome != workstate.AckRefused || ack.Code != codeWorkNotRegistered {
		t.Fatalf("ack %+v, want refused with work_not_registered", ack)
	}
	if rg.st.applies != 0 {
		t.Fatalf("store was written for an unknown work: %d applies", rg.st.applies)
	}
}

// TestSiteCommandArgumentsAreCheckedBeforeTheStore checks that a missing required argument and an undeclared argument
// are refused with invalid before any transition runs. The arguments are the camelCase members Core stores.
func TestSiteCommandArgumentsAreCheckedBeforeTheStore(t *testing.T) {
	ctx := context.Background()
	rg := newRig()
	rg.register(t)
	before := rg.st.applies
	p := &fakeProjector{leased: []workstate.SiteCommand{
		siteCmd("cmd-3", workbridgev1.OpStop, `{}`),
		siteCmd("cmd-4", workbridgev1.OpStop, `{"itemId":"i","extra":1}`),
		siteCmd("cmd-5", workbridgev1.OpStop, `{"item_id":"i"}`),
	}}
	if _, err := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(p.acks) != 3 {
		t.Fatalf("acks %+v, want three", p.acks)
	}
	for _, ack := range p.acks {
		if ack.Outcome != workstate.AckRefused || ack.Code != "invalid" {
			t.Fatalf("ack %+v, want refused with invalid", ack)
		}
	}
	if rg.st.applies != before {
		t.Fatalf("a refused argument reached the store: %d applies, %d before", rg.st.applies, before)
	}
}

// TestSiteStopDecodesTheArgumentsCoreStores checks review B3b-machine F1 through the use case: a stop with the camelCase
// argument Core stores is decoded and reaches the domain, which answers about the item, not about the argument.
func TestSiteStopDecodesTheArgumentsCoreStores(t *testing.T) {
	ctx := context.Background()
	rg := newRig()
	rg.register(t)
	p := &fakeProjector{leased: []workstate.SiteCommand{siteCmd("cmd-6", workbridgev1.OpStop, `{"itemId":"item-1"}`)}}
	if _, err := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).Execute(ctx, workbridgev1.MaxCommandsPerPoll); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(p.acks) != 1 || p.acks[0].Code == "invalid" {
		t.Fatalf("ack %+v: the stored argument was refused as invalid", p.acks)
	}
}
