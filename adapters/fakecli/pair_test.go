package fakecli

import (
	"encoding/json"
	"testing"
)

func TestFakeReplyKeepsExplicitNullOffer(t *testing.T) {
	reply := buildPair("fake", Markers{}, promptContext{}, ReplyNever, "")
	raw, err := json.Marshal(reply)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["offer"]) != "null" {
		t.Fatalf("ordinary replies must explicitly decline an offer, got %s", raw)
	}
}
