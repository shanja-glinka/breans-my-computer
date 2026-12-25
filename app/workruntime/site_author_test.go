package workruntime

import (
	"context"
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// runSite applies the leased commands once and returns the acknowledgements and the rig of the work.
func runSite(t *testing.T, rg *rig, cmds ...workstate.SiteCommand) []workstate.CommandAck {
	t.Helper()
	p := &fakeProjector{leased: cmds}
	if _, err := NewSiteCommands(rg.st, &fakeJournal{receipts: rg.st}, p).Execute(context.Background(), workbridgev1.MaxCommandsPerPoll); err != nil {
		t.Fatalf("execute: %v", err)
	}
	return p.acks
}

// TestSiteAcceptMessageRecordsTheDelegatedAuthor checks D-114: accept_message with an authorId runs under that person,
// so the message and the item it opens carry the real author and not the owner of the work, and the owner's own message
// without the member keeps the owner as author.
func TestSiteAcceptMessageRecordsTheDelegatedAuthor(t *testing.T) {
	rg := newRig()
	rg.register(t)
	acks := runSite(t, rg,
		siteCmd("c-1", workbridgev1.OpAcceptMessage, `{"text":"first","authorId":"user-1"}`),
		siteCmd("c-2", workbridgev1.OpAcceptMessage, `{"text":"second","authorId":"user-2"}`),
		siteCmd("c-3", workbridgev1.OpAcceptMessage, `{"text":"third"}`),
	)
	for _, a := range acks {
		if a.Outcome != workstate.AckAccepted {
			t.Fatalf("acks %+v, want all accepted", acks)
		}
	}
	st := rg.st.states[testWorkID]
	authors := map[string]string{}
	for _, m := range st.Messages {
		authors[m.Text] = m.AuthorID
	}
	if authors["first"] != "user-1" || authors["second"] != "user-2" || authors["third"] != "owner" || len(st.Messages) != 3 {
		t.Fatalf("message authors %v, want user-1, user-2 and the owner", authors)
	}
	for _, it := range st.Items {
		if it.AuthorID == "" {
			t.Fatalf("item %+v has no author", it)
		}
	}
}

// TestSiteAcceptMessageRefusesAnAuthorThatIsNotAPerson checks that the host refuses an authorId that names an agent, a
// participant, the representative, a service actor, an empty or an over-long value, with invalid and before the store.
func TestSiteAcceptMessageRefusesAnAuthorThatIsNotAPerson(t *testing.T) {
	rg := newRig()
	rg.register(t)
	before := rg.st.applies
	bad := map[string]string{
		"agent":          `"agent-a"`,
		"participant":    `"bob"`,
		"representative": `"alice"`,
		"duty":           `"system:duty"`,
		"system":         `"system:other"`,
		"host owner":     `"host:h-1"`,
		"empty":          `""`,
		"blank":          `"   "`,
		"too long":       `"` + strings.Repeat("u", workbridgev1.MaxIDBytes+1) + `"`,
	}
	var cmds []workstate.SiteCommand
	for name, id := range bad {
		cmds = append(cmds, siteCmd("c-"+strings.ReplaceAll(name, " ", "-"), workbridgev1.OpAcceptMessage, `{"text":"x","authorId":`+id+`}`))
	}
	acks := runSite(t, rg, cmds...)
	if len(acks) != len(bad) {
		t.Fatalf("acks %+v, want %d", acks, len(bad))
	}
	for _, a := range acks {
		if a.Outcome != workstate.AckRefused || a.Code != "invalid" {
			t.Fatalf("ack %+v, want refused with invalid", a)
		}
	}
	if rg.st.applies != before {
		t.Fatalf("a refused author reached the store: %d applies, %d before", rg.st.applies, before)
	}
}

// TestSiteAcceptMessageRefusesAPresentAuthorWithoutAValue checks that a member authorId that is present with no value
// (null, empty, any letter case the decoder matches) is invalid and never makes the owner the actor, while the absent
// member keeps the owner as author.
func TestSiteAcceptMessageRefusesAPresentAuthorWithoutAValue(t *testing.T) {
	rg := newRig()
	rg.register(t)
	before := rg.st.applies
	var cmds []workstate.SiteCommand
	for name, args := range map[string]string{
		"null":            `{"text":"x","authorId":null}`,
		"empty":           `{"text":"x","authorId":""}`,
		"other case null": `{"text":"x","AuthorId":null}`,
		"upper case":      `{"text":"x","AUTHORID":""}`,
		"pascal empty":    `{"text":"x","AuthorID":""}`,
		"blank":           `{"text":"x","authorid":"  "}`,
	} {
		cmds = append(cmds, siteCmd("c-"+strings.ReplaceAll(name, " ", "-"), workbridgev1.OpAcceptMessage, args))
	}
	acks := runSite(t, rg, cmds...)
	if len(acks) != len(cmds) {
		t.Fatalf("acks %+v, want %d", acks, len(cmds))
	}
	for _, a := range acks {
		if a.Outcome != workstate.AckRefused || a.Code != "invalid" {
			t.Fatalf("ack %+v, want refused with invalid", a)
		}
	}
	if rg.st.applies != before {
		t.Fatalf("a refused author reached the store: %d applies, %d before", rg.st.applies, before)
	}
	// The member absent is the owner's own message, and a name that only resembles the member is no member at all.
	acks = runSite(t, rg, siteCmd("c-own", workbridgev1.OpAcceptMessage, `{"text":"mine"}`))
	if len(acks) != 1 || acks[0].Outcome != workstate.AckAccepted {
		t.Fatalf("absent member: %+v", acks)
	}
}

// TestSiteAuthorIDIsAnArgumentOfAcceptMessageOnly checks that the other site operations keep their strict arguments:
// accept_result, stop and clarify with an authorId are invalid, so the owner stays their only actor.
func TestSiteAuthorIDIsAnArgumentOfAcceptMessageOnly(t *testing.T) {
	rg := newRig()
	rg.register(t)
	before := rg.st.applies
	acks := runSite(t, rg,
		siteCmd("c-1", workbridgev1.OpAcceptResult, `{"itemId":"i","authorId":"user-1"}`),
		siteCmd("c-2", workbridgev1.OpStop, `{"itemId":"i","authorId":"user-1"}`),
		siteCmd("c-3", workbridgev1.OpClarify, `{"messageId":"m","addressedTo":"alice","authorId":"user-1"}`),
		siteCmd("c-4", workbridgev1.OpAnswer, `{"questionId":"q","text":"t","authorId":"user-1"}`),
	)
	if len(acks) != 4 {
		t.Fatalf("acks %+v, want four", acks)
	}
	for _, a := range acks {
		if a.Outcome != workstate.AckRefused || a.Code != "invalid" {
			t.Fatalf("ack %+v, want refused with invalid", a)
		}
	}
	if rg.st.applies != before {
		t.Fatalf("a refused argument reached the store")
	}
}

// TestSiteDelegatedCommandIsIdempotentPerAuthor checks that a redelivery with the same author is a receipt replay and
// the same command id with another author is a conflict, so the author of a recorded message is never rewritten.
func TestSiteDelegatedCommandIsIdempotentPerAuthor(t *testing.T) {
	rg := newRig()
	rg.register(t)
	args := `{"text":"again","authorId":"user-1"}`
	acks := runSite(t, rg, siteCmd("c-1", workbridgev1.OpAcceptMessage, args))
	if len(acks) != 1 || acks[0].Outcome != workstate.AckAccepted {
		t.Fatalf("first delivery %+v", acks)
	}
	acks = runSite(t, rg, siteCmd("c-1", workbridgev1.OpAcceptMessage, args))
	if len(acks) != 1 || acks[0].Outcome != workstate.AckAlreadyAccepted {
		t.Fatalf("redelivery %+v, want already accepted", acks)
	}
	acks = runSite(t, rg, siteCmd("c-1", workbridgev1.OpAcceptMessage, `{"text":"again","authorId":"user-2"}`))
	if len(acks) != 1 || acks[0].Outcome != workstate.AckRefused || acks[0].Code != "conflict" {
		t.Fatalf("another author %+v, want refused with conflict", acks)
	}
	if msgs := rg.st.states[testWorkID].Messages; len(msgs) != 1 || msgs[0].AuthorID != "user-1" {
		t.Fatalf("messages %+v, want one by user-1", msgs)
	}
}

// TestSiteOwnerAuthorEqualToOwnerKeepsTheOwnerCommand checks that an authorId equal to the owner is the owner's own
// message, with the same receipt fingerprint as a command without the member.
func TestSiteOwnerAuthorEqualToOwnerKeepsTheOwnerCommand(t *testing.T) {
	rg := newRig()
	rg.register(t)
	acks := runSite(t, rg, siteCmd("c-1", workbridgev1.OpAcceptMessage, `{"text":"mine"}`))
	if len(acks) != 1 || acks[0].Outcome != workstate.AckAccepted {
		t.Fatalf("owner command %+v", acks)
	}
	acks = runSite(t, rg, siteCmd("c-1", workbridgev1.OpAcceptMessage, `{"text":"mine","authorId":"owner"}`))
	if len(acks) != 1 || acks[0].Outcome != workstate.AckAlreadyAccepted {
		t.Fatalf("owner as author %+v, want the same receipt", acks)
	}
}
