package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// TestSendIDsAreDerivedFromTheCommandID checks that a send which names no message or item id derives both from its
// command id, so a repeated send with the same command id names the same message and item, and that an id the
// flags name is kept.
func TestSendIDsAreDerivedFromTheCommandID(t *testing.T) {
	msg, item := sendIDs("c1", "", "")
	if msg != "msg-c-c1" || item != "item-c-c1" {
		t.Fatalf("derived ids: %q, %q; want msg-c-c1, item-c-c1", msg, item)
	}
	repeatMsg, repeatItem := sendIDs("c1", "", "")
	if repeatMsg != msg || repeatItem != item {
		t.Fatalf("a repeated send names other ids: %q, %q", repeatMsg, repeatItem)
	}
	if otherMsg, _ := sendIDs("c2", "", ""); otherMsg == msg {
		t.Fatalf("another command id derives the same message id %q", otherMsg)
	}
	if m, i := sendIDs("c1", "m-given", ""); m != "m-given" || i != "item-c-c1" {
		t.Fatalf("given message id: %q, %q", m, i)
	}
	if m, i := sendIDs("c1", "", "i-given"); m != "msg-c-c1" || i != "i-given" {
		t.Fatalf("given item id: %q, %q", m, i)
	}
}

// TestCommandIDIsPrintedBeforeTheSend checks that a given command id is printed to stderr as it is, and that a
// generated one is printed too, so a retry can pass it back with --command-id.
func TestCommandIDIsPrintedBeforeTheSend(t *testing.T) {
	var stderr bytes.Buffer
	id, err := commandID("c-given", &stderr)
	if err != nil || id != "c-given" {
		t.Fatalf("given command id: %q, %v", id, err)
	}
	if stderr.String() != "command id: c-given\n" {
		t.Fatalf("stderr: %q", stderr.String())
	}

	stderr.Reset()
	generated, err := commandID("", &stderr)
	if err != nil || generated == "" {
		t.Fatalf("generated command id: %q, %v", generated, err)
	}
	if !strings.HasPrefix(stderr.String(), "command id: "+generated+"\n") {
		t.Fatalf("stderr does not print the generated id %q: %q", generated, stderr.String())
	}
}

// TestPageRequestSendsOnlyTheGivenFields checks that a page request names the cursor and the limit only when they
// are given, so that the work core applies its defaults to the rest.
func TestPageRequestSendsOnlyTheGivenFields(t *testing.T) {
	empty, err := pageRequest("", 0)
	if err != nil || string(empty) != "{}" {
		t.Fatalf("empty page request: %q, %v", empty, err)
	}
	full, err := pageRequest("i4", 2)
	if err != nil || string(full) != `{"after":"i4","limit":2}` {
		t.Fatalf("page request: %q, %v", full, err)
	}
}

// TestHistoryRequestSendsOnlyTheGivenFields checks that a history request names the item and the list, and the cursor
// and the limit only when they are given.
func TestHistoryRequestSendsOnlyTheGivenFields(t *testing.T) {
	bare, err := historyRequest("i1", "attempts", "", 0)
	if err != nil || string(bare) != `{"item_id":"i1","kind":"attempts"}` {
		t.Fatalf("bare history request: %q, %v", bare, err)
	}
	full, err := historyRequest("i1", "questions", "q2", 3)
	if err != nil || string(full) != `{"after":"q2","item_id":"i1","kind":"questions","limit":3}` {
		t.Fatalf("history request: %q, %v", full, err)
	}
}

// TestRebindNeedsTheWorkAndKnownFlags checks that rebind refuses a call without --work, and a call with a flag it does
// not know, before it reads the configuration.
func TestRebindNeedsTheWorkAndKnownFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"rebind"}, &stdout, &stderr); code != exitUsage || !strings.Contains(stderr.String(), "--work is needed") {
		t.Fatalf("rebind without a work: exit %d, stderr %q", code, stderr.String())
	}
	stderr.Reset()
	if code := run(context.Background(), []string{"rebind", "--work", "w1", "--unknown"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("rebind with an unknown flag: exit %d, stderr %q", code, stderr.String())
	}
}

// TestRebindPrintsTheCommandIDAndNeedsTheCore checks that rebind reads --command-id, prints the id before the send, and
// that a core which does not answer is exit 4 with the hint that the move needs --executor=core.
func TestRebindPrintsTheCommandIDAndNeedsTheCore(t *testing.T) {
	t.Setenv("WORKCORE_DATA_DIR", t.TempDir())
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"rebind", "--work", "w1", "--command-id", "mv-9"}, &stdout, &stderr)
	if code != exitUnreachable {
		t.Fatalf("rebind without a core: exit %d, stderr %q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "command id: mv-9\n") || !strings.Contains(stderr.String(), "--executor=core") {
		t.Fatalf("stderr does not print the id and the hint: %q", stderr.String())
	}
}

// TestUsageNamesRebind checks that the help text names the rebind subcommand.
func TestUsageNamesRebind(t *testing.T) {
	var stdout bytes.Buffer
	if code := run(context.Background(), []string{"help"}, &stdout, &bytes.Buffer{}); code != exitOK || !strings.Contains(stdout.String(), "rebind    move a work bound to another computer") {
		t.Fatalf("help: exit %d, text does not name rebind", code)
	}
}
