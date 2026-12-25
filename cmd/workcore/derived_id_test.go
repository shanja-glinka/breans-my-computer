package main

import (
	"strings"
	"testing"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workv1"
)

// TestDerivedIDsFitTheLimit checks F20 of the B2 review: a command id of the maximum length still derives
// message and item ids within workv1.MaxIDBytes, and the derivation is stable for one command id.
func TestDerivedIDsFitTheLimit(t *testing.T) {
	long := strings.Repeat("c", workv1.MaxIDBytes)
	msg, item := sendIDs(long, "", "")
	if len(msg) > workv1.MaxIDBytes || len(item) > workv1.MaxIDBytes {
		t.Fatalf("derived ids too long: %d and %d bytes", len(msg), len(item))
	}
	again, againItem := sendIDs(long, "", "")
	if again != msg || againItem != item || msg == item {
		t.Fatalf("derivation is not stable or not distinct: %q %q / %q %q", msg, item, again, againItem)
	}
	if short, _ := sendIDs("c1", "", ""); short != "msg-c-c1" {
		t.Fatalf("short command id derives %q, want msg-c-c1", short)
	}
	// A short command id equal to the hash of a long one, or to the hashed form itself, still derives
	// another id (Sol review B2 round 5).
	for _, other := range []string{strings.TrimPrefix(msg, "msg-h-"), strings.TrimPrefix(msg, "msg-")} {
		if o, _ := sendIDs(other, "", ""); o == msg {
			t.Fatalf("command id %q derives the id of the long command id: %q", other, o)
		}
	}
}
