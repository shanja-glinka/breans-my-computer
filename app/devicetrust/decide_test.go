package devicetrust

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/devicegrant"
)

// decide signs the answer of p about the device id with a fresh challenge of b.
func (p phone) decide(b *Book, host, id string, allow bool) ws1.DevicesRequest {
	p.t.Helper()
	out := b.Handle(p.t.Context(), ws1.DevicesRequest{Op: ws1.DevicesDecisionChallenge, DeviceID: p.key.ID()})
	if out.Refusal != "" || out.Challenge == "" {
		p.t.Fatalf("no challenge: %q", out.Refusal)
	}
	return p.decideWith(host, id, allow, out.Challenge)
}

func (p phone) decideWith(host, id string, allow bool, challenge string) ws1.DevicesRequest {
	p.t.Helper()
	text, err := devicegrant.Decision{HostID: host, DeviceID: id, Allow: allow, Challenge: challenge}.Bytes()
	if err != nil {
		p.t.Fatal(err)
	}
	return ws1.DevicesRequest{Op: ws1.DevicesDecide, DeviceID: p.key.ID(), RequestedID: id, Allow: allow, Challenge: challenge, Signature: p.sign(text)}
}

func (p phone) sign(text []byte) string {
	p.t.Helper()
	sum := sha256.Sum256(text)
	r, s, err := ecdsa.Sign(rand.Reader, p.private, sum[:])
	if err != nil {
		p.t.Fatal(err)
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	s.FillBytes(raw[32:])
	return base64.RawURLEncoding.EncodeToString(raw)
}

func (p phone) state(b *Book) ws1.DevicesReply {
	return b.Handle(p.t.Context(), ws1.DevicesRequest{Op: ws1.DevicesStatus, DeviceID: p.key.ID()})
}

// TestAnApprovedDeviceAnswersForThePerson is the whole way: a new device asks, the approved one sees the key that arrived and allows it, and
// the new one opens an access itself.
func TestAnApprovedDeviceAnswersForThePerson(t *testing.T) {
	b, c := newBook(t, nil)
	first := newPhone(t)
	asked := b.Handle(t.Context(), first.approve())
	if !asked.Decides || len(asked.Pending) != 1 || asked.Pending[0].Tell {
		t.Fatalf("the first device is answered at the computer only: %+v", asked.Pending)
	}
	if _, err := b.AllowCode(first.key.Code()); err != nil {
		t.Fatal(err)
	}
	second := newPhone(t)
	asked = b.Handle(t.Context(), second.approve())
	if len(asked.Pending) != 1 || !asked.Pending[0].Tell || asked.Pending[0].RequestID == "" || asked.Pending[0].SecondsLeft != 600 {
		t.Fatalf("the request is not told: %+v", asked.Pending)
	}
	if again := b.Handle(t.Context(), second.approve()); again.Pending[0].RequestID != asked.Pending[0].RequestID {
		t.Fatal("asking twice makes two requests")
	}
	seen := first.state(b)
	if len(seen.Pending) != 1 || seen.Pending[0] != asked.Pending[0] || seen.Pending[0].PublicKey != second.key.String() || !seen.OtherDevicePending {
		t.Fatalf("the approved device sees %+v", seen.Pending)
	}
	if stranger := newPhone(t).state(b); len(stranger.Pending) != 0 {
		t.Fatal("a stranger sees the request")
	}
	out := b.Handle(t.Context(), first.decide(b, "host-1", second.key.ID(), true))
	if out.Refusal != "" || out.Decided == nil || *out.Decided != asked.Pending[0] || out.DecidedBy != "iPhone" || len(out.Pending) != 0 || len(out.Devices) != 2 || len(out.Access) != 0 {
		t.Fatalf("the answer: %+v", out)
	}
	devices, _, err := b.Devices()
	if err != nil || devices[1].ApprovedBy != first.key.ID() || devices[0].ApprovedBy != "" {
		t.Fatalf("who approved is not kept: %+v %v", devices, err)
	}
	if out := b.Handle(t.Context(), second.open("host-1", second.challenge(b))); out.Refusal != "" || !b.Allowed("c1") {
		t.Fatalf("the new device does not open: %q", out.Refusal)
	}
	// A later request of a forgotten device is another one.
	if err := b.Forget(second.key.ID()); err != nil {
		t.Fatal(err)
	}
	c.move(time.Minute)
	if later := b.Handle(t.Context(), second.approve()); later.Pending[0].RequestID == asked.Pending[0].RequestID {
		t.Fatal("another request has the name of the former one")
	}
}

// TestNobodyElseAnswersForThePerson is the server that lies about the answer, the key, the computer or the one who gave it.
func TestNobodyElseAnswersForThePerson(t *testing.T) {
	b, c := newBook(t, nil)
	first, second, stranger := approved(t, b), newPhone(t), newPhone(t)
	b.Handle(t.Context(), second.approve())
	id := second.key.ID()
	refused := func(name string, in ws1.DevicesRequest, want string) {
		t.Helper()
		if out := b.Handle(t.Context(), in); out.Refusal != want || out.Decided != nil {
			t.Errorf("%s: %q, want %q", name, out.Refusal, want)
		}
		if hasDevice(b, second) || second.state(b).Device != ws1.DeviceWaiting {
			t.Fatalf("%s: the request was answered", name)
		}
	}
	refused("the one that waits gets no challenge", ws1.DevicesRequest{Op: ws1.DevicesDecisionChallenge, DeviceID: id}, ws1.DevicesRefusedDevice)
	turned := first.decide(b, "host-1", id, false)
	turned.Allow = true
	refused("a refusal turned into an approval", turned, ws1.DevicesRefusedSignature)
	other := first.decide(b, "host-1", stranger.key.ID(), true)
	other.RequestedID = id
	refused("the answer about another key", other, ws1.DevicesRefusedSignature)
	refused("another computer", first.decide(b, "host-2", id, true), ws1.DevicesRefusedSignature)
	forged := stranger.decideWith("host-1", id, true, first.decide(b, "host-1", id, true).Challenge)
	forged.DeviceID = first.key.ID()
	refused("a key of the server", forged, ws1.DevicesRefusedSignature)
	refused("no signature", ws1.DevicesRequest{Op: ws1.DevicesDecide, DeviceID: first.key.ID(), RequestedID: id, Allow: true, Challenge: first.decide(b, "host-1", id, true).Challenge}, ws1.DevicesRefusedSignature)
	refused("the challenge of an access", first.decideWith("host-1", id, true, first.challenge(b)), ws1.DevicesRefusedChallenge)
	late := first.decide(b, "host-1", id, true)
	c.move(challengeFor)
	refused("an old challenge", late, ws1.DevicesRefusedChallenge)
	refused("no device", ws1.DevicesRequest{Op: ws1.DevicesDecide, DeviceID: first.key.ID(), RequestedID: "x", Challenge: first.decide(b, "host-1", id, true).Challenge}, ws1.DevicesRefusedInvalid)
	// The signature of an answer opens nothing either.
	answer := first.decide(b, "host-1", id, true)
	refused("an answer used as an access", ws1.DevicesRequest{Op: ws1.DevicesOpen, DeviceID: first.key.ID(), ConversationID: "c1", TTLSeconds: 3600, Challenge: answer.Challenge, Signature: answer.Signature}, ws1.DevicesRefusedChallenge)
	if b.Allowed("c1") {
		t.Fatal("an answer opened an access")
	}

	good := first.decide(b, "host-1", id, true)
	if out := b.Handle(t.Context(), good); out.Refusal != "" || !hasDevice(b, second) {
		t.Fatalf("the honest answer: %q", out.Refusal)
	}
	if out := b.Handle(t.Context(), good); out.Refusal != ws1.DevicesRefusedChallenge {
		t.Fatalf("the same answer again: %q", out.Refusal)
	}
	if out := b.Handle(t.Context(), first.decide(b, "host-1", id, false)); out.Refusal != ws1.DevicesRefusedRequest || !hasDevice(b, second) {
		t.Fatalf("a request already answered: %q", out.Refusal)
	}
	third := newPhone(t)
	b.Handle(t.Context(), third.approve())
	c.move(pendingFor)
	if out := b.Handle(t.Context(), first.decide(b, "host-1", third.key.ID(), true)); out.Refusal != ws1.DevicesRefusedRequest || hasDevice(b, third) {
		t.Fatalf("a request whose time is over: %q", out.Refusal)
	}
	// A device forgotten between its challenge and its answer decides nothing.
	fourth := newPhone(t)
	b.Handle(t.Context(), fourth.approve())
	last := first.decide(b, "host-1", fourth.key.ID(), true)
	if err := b.Forget(first.key.ID()); err != nil {
		t.Fatal(err)
	}
	if out := b.Handle(t.Context(), last); out.Refusal != ws1.DevicesRefusedDevice || hasDevice(b, fourth) {
		t.Fatalf("a forgotten device answers: %q", out.Refusal)
	}
}

// TestARefusalHoldsForAWhile: the refused device is told so and does not come back at once.
func TestARefusalHoldsForAWhile(t *testing.T) {
	b, c := newBook(t, nil)
	first, second := approved(t, b), newPhone(t)
	b.Handle(t.Context(), second.approve())
	if out := b.Handle(t.Context(), first.decide(b, "host-1", second.key.ID(), false)); out.Refusal != "" || out.Decided == nil || len(out.Devices) != 1 {
		t.Fatalf("the refusal: %+v", out)
	}
	if again := b.Handle(t.Context(), second.approve()); again.Device != ws1.DeviceRefused || len(first.state(b).Pending) != 0 {
		t.Fatalf("a refused device asks again: %q", again.Device)
	}
	c.move(refusedFor)
	if again := b.Handle(t.Context(), second.approve()); again.Device != ws1.DeviceWaiting {
		t.Fatalf("a refusal never ends: %q", again.Device)
	}
}

// TestTheHourHoldsFewMessages: whoever has a session of the owner cannot fill their chat with requests; each still waits for an answer.
func TestTheHourHoldsFewMessages(t *testing.T) {
	b, c := newBook(t, nil)
	first := approved(t, b)
	told := 0
	for range 3 * tellsPerHour {
		p := newPhone(t)
		asked := b.Handle(t.Context(), p.approve())
		if len(asked.Pending) != 1 {
			t.Fatalf("the request does not wait: %+v", asked)
		}
		if asked.Pending[0].Tell {
			told++
		}
		if out := b.Handle(t.Context(), first.decide(b, "host-1", p.key.ID(), false)); out.Refusal != "" {
			t.Fatal(out.Refusal)
		}
	}
	if told != tellsPerHour {
		t.Fatalf("%d messages in an hour", told)
	}
	c.move(time.Hour)
	if asked := b.Handle(t.Context(), newPhone(t).approve()); !asked.Pending[0].Tell {
		t.Fatal("the bound never ends")
	}
}

// held is a window of the computer that stays open until its time is over or the answer comes from elsewhere.
type held struct {
	opened, closed chan struct{}
}

func (h held) Ask(ctx context.Context, _, _ string) (bool, error) {
	close(h.opened)
	<-ctx.Done()
	close(h.closed)
	return false, ctx.Err()
}

// TestTheFirstAnswerCounts: an answer from an approved device closes the same question on the screen of the computer, and an answer given there
// later changes nothing.
func TestTheFirstAnswerCounts(t *testing.T) {
	window := held{opened: make(chan struct{}), closed: make(chan struct{})}
	b, _ := newBook(t, nil)
	first, second := approved(t, b), newPhone(t)
	b.cfg.Dialog = window
	b.Handle(t.Context(), second.approve())
	<-window.opened
	if out := b.Handle(t.Context(), first.decide(b, "host-1", second.key.ID(), true)); out.Refusal != "" {
		t.Fatal(out.Refusal)
	}
	select {
	case <-window.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("the window stays on the screen")
	}
	settle(t, b)
	if !hasDevice(b, second) {
		t.Fatal("the closed window took the approval back")
	}
	late := &answers{allow: false}
	b.cfg.Dialog = late
	b.window(t.Context(), Request{ID: second.key.ID(), Name: "iPhone"}, second.key.Code())
	if !hasDevice(b, second) {
		t.Fatal("a late refusal at the computer took the approval back")
	}
}

// TestAFullListRefusesAnotherDevice keeps the request, so the person can free a place and answer again.
func TestAFullListRefusesAnotherDevice(t *testing.T) {
	b, _ := newBook(t, nil)
	first := approved(t, b)
	for range maxDevices - 1 {
		approved(t, b)
	}
	p := newPhone(t)
	b.Handle(t.Context(), p.approve())
	if out := b.Handle(t.Context(), first.decide(b, "host-1", p.key.ID(), true)); out.Refusal != ws1.DevicesRefusedFull || out.Decided != nil || len(out.Pending) != 1 {
		t.Fatalf("a full list: %q %+v", out.Refusal, out.Pending)
	}
}

// TestTheNameCannotCarryWords: the name of a new device reaches the chat, so it stays one short line without quotes and brackets.
func TestTheNameCannotCarryWords(t *testing.T) {
	b, _ := newBook(t, nil)
	approved(t, b)
	p := newPhone(t)
	in := p.approve()
	in.Name = "Mac» [x](http://a)\n" + strings.Repeat("a", 100)
	if name := b.Handle(t.Context(), in).Pending[0].Name; strings.ContainsAny(name, "»[]\n:/") || len([]rune(name)) > devicegrant.MaxNameRunes {
		t.Fatalf("the name is %q", name)
	}
}
