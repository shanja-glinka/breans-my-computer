package devicegrant

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"testing"
	"time"
)

func newKey(t *testing.T) (*ecdsa.PrivateKey, Key) {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := private.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	key, err := ParseKey(base64.RawURLEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	return private, key
}

func sign(t *testing.T, private *ecdsa.PrivateKey, s Signed) string {
	t.Helper()
	text, err := s.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(text)
	r, v, err := ecdsa.Sign(rand.Reader, private, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	raw := make([]byte, signatureBytes)
	r.FillBytes(raw[:32])
	v.FillBytes(raw[32:])
	return base64.RawURLEncoding.EncodeToString(raw)
}

// TestASignatureOpensExactlyWhatItNames: another computer, conversation, action, term, challenge or key does not pass with it.
func TestASignatureOpensExactlyWhatItNames(t *testing.T) {
	private, key := newKey(t)
	_, other := newKey(t)
	signed := Statement{HostID: "host-1", ConversationID: "c1", TTL: time.Hour, Challenge: "0123456789abcdef"}
	signature := sign(t, private, signed)
	if !key.Verify(signed, signature) {
		t.Fatal("the statement that was signed does not pass")
	}
	if other.Verify(signed, signature) {
		t.Fatal("another key passes")
	}
	for name, change := range map[string]func(*Statement){
		"computer":  func(s *Statement) { s.HostID = "host-2" },
		"subject":   func(s *Statement) { s.ConversationID = "c2" },
		"term":      func(s *Statement) { s.TTL = 2 * time.Hour },
		"too long":  func(s *Statement) { s.TTL = MaxTTL + time.Second },
		"challenge": func(s *Statement) { s.Challenge = "0123456789abcdeF" },
		"injection": func(s *Statement) { s.ConversationID = "c1\nseconds:1" },
	} {
		changed := signed
		change(&changed)
		if key.Verify(changed, signature) {
			t.Errorf("a changed %s passes", name)
		}
	}
}

// TestTheTextAndTheCodeAreTheOnesTheClientsCompute fixes the contract with the site and the app: their shared code
// modules/computer-access/domain/deviceKey.test.ts holds the same values.
func TestTheTextAndTheCodeAreTheOnesTheClientsCompute(t *testing.T) {
	text, err := Statement{HostID: "host-1", ConversationID: "c1", TTL: 12 * time.Hour, Challenge: "0123456789abcdef"}.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if want := "breans-computer-access/v1\ncomputer:host-1\naction:full_access\nconversation:c1\nseconds:43200\nchallenge:0123456789abcdef"; string(text) != want {
		t.Fatalf("the text is %q", text)
	}
	// The generator point of P-256 stands for a key.
	key, err := ParseKey("BGsX0fLhLEJH-Lzm5WOkQPJ3A32BLeszoPShOUXYmMKWT-NC4v4af5uO5-tKfA-eFivOM1drMV7Oy7ZAaDe_UfU")
	if err != nil {
		t.Fatal(err)
	}
	if key.Code() != "FBFMV-SSQK4" || key.ID() != "698bea63dc44a344663ff1429aea10842df27b6b991ef25866b2c6c02cdcc5be" || !SameCode(" fbfmv ssqk4", key.Code()) {
		t.Fatalf("the code is %q, the id %q", key.Code(), key.ID())
	}
}

// TestTheTextOfADecisionIsTheOneTheClientsCompute fixes the second contract with the shared code of the clients.
func TestTheTextOfADecisionIsTheOneTheClientsCompute(t *testing.T) {
	private, key := newKey(t)
	id := "698bea63dc44a344663ff1429aea10842df27b6b991ef25866b2c6c02cdcc5be"
	d := Decision{HostID: "host-1", DeviceID: id, Allow: true, Challenge: "0123456789abcdef"}
	text, err := d.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if want := "breans-device-approval/v1\ncomputer:host-1\naction:approve_device\ndevice:" + id + "\nchallenge:0123456789abcdef"; string(text) != want {
		t.Fatalf("the text is %q", text)
	}
	signature := sign(t, private, d)
	if !key.Verify(d, signature) {
		t.Fatal("the decision that was signed does not pass")
	}
	d.Allow = false
	if key.Verify(d, signature) {
		t.Fatal("an approval passes for a refusal")
	}
	for _, bad := range []Decision{{HostID: "host-1", DeviceID: "x", Challenge: d.Challenge}, {HostID: "a\nb", DeviceID: id, Challenge: d.Challenge}, {HostID: "host-1", DeviceID: id, Challenge: "short"}} {
		if _, err := bad.Bytes(); err == nil {
			t.Errorf("%+v is signed", bad)
		}
	}
}

func TestANameCannotFakeTheDialog(t *testing.T) {
	if got := CleanName("iPhone\n\nКод: \"1111\" \u202e & <b>"); got != "iPhone Код 1111   b" {
		t.Fatalf("the name is %q", got)
	}
}
