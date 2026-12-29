package devicetrust

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	ws1 "github.com/shanja-glinka/agent-threads/services/main/internal/wire/worksessionv1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/domain/devicegrant"
)

type phone struct {
	t       *testing.T
	private *ecdsa.PrivateKey
	key     devicegrant.Key
}

func newPhone(t *testing.T) phone {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := private.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	key, err := devicegrant.ParseKey(base64.RawURLEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	return phone{t: t, private: private, key: key}
}

func (p phone) approve() ws1.DevicesRequest {
	return ws1.DevicesRequest{Op: ws1.DevicesApprove, PublicKey: p.key.String(), Name: "iPhone"}
}

// open signs an access to the conversation c1 of host for an hour.
func (p phone) open(host, challenge string) ws1.DevicesRequest {
	return p.openFor(host, challenge, time.Hour)
}

func (p phone) openFor(host, challenge string, ttl time.Duration) ws1.DevicesRequest {
	p.t.Helper()
	text, err := devicegrant.Statement{HostID: host, ConversationID: "c1", TTL: ttl, Challenge: challenge}.Bytes()
	if err != nil {
		p.t.Fatal(err)
	}
	sum := sha256.Sum256(text)
	r, s, err := ecdsa.Sign(rand.Reader, p.private, sum[:])
	if err != nil {
		p.t.Fatal(err)
	}
	raw := make([]byte, 64)
	r.FillBytes(raw[:32])
	s.FillBytes(raw[32:])
	return ws1.DevicesRequest{
		Op: ws1.DevicesOpen, DeviceID: p.key.ID(), ConversationID: "c1", TTLSeconds: int64(ttl / time.Second), Challenge: challenge,
		Signature: base64.RawURLEncoding.EncodeToString(raw),
	}
}

type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) move(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

func newBook(t *testing.T, dialog Dialog) (*Book, *clock) {
	t.Helper()
	c := &clock{at: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)}
	return New(Config{Dir: t.TempDir(), HostID: "host-1", Dialog: dialog, Now: c.now}), c
}

// approved returns a phone the person approved by its code at the computer.
func approved(t *testing.T, b *Book) phone {
	t.Helper()
	p := newPhone(t)
	if out := b.Handle(t.Context(), p.approve()); out.Device != ws1.DeviceWaiting {
		t.Fatalf("the device is %q %q", out.Device, out.Refusal)
	}
	if _, err := b.AllowCode(p.key.Code()); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p phone) challenge(b *Book) string {
	p.t.Helper()
	out := b.Handle(p.t.Context(), ws1.DevicesRequest{Op: ws1.DevicesChallenge, DeviceID: p.key.ID()})
	if out.Refusal != "" || out.Challenge == "" {
		p.t.Fatalf("no challenge: %q", out.Refusal)
	}
	return out.Challenge
}

// TestPendingNoticeFollowsTheLocalDecision checks the hint without sharing the request or changing an access.
func TestPendingNoticeFollowsTheLocalDecision(t *testing.T) {
	b, c := newBook(t, nil)
	first := approved(t, b)
	status := func(id string, want bool) {
		t.Helper()
		out := b.Handle(t.Context(), ws1.DevicesRequest{Op: ws1.DevicesStatus, DeviceID: id})
		if out.OtherDevicePending != want || len(out.Access) != 0 || out.Challenge != "" || out.Refusal != "" {
			t.Fatalf("unexpected notice %t for state %s, expected %t", out.OtherDevicePending, out.Device, want)
		}
	}
	status(first.key.ID(), false)
	second := newPhone(t)
	if out := b.Handle(t.Context(), second.approve()); out.Device != ws1.DeviceWaiting || out.OtherDevicePending || len(out.Devices) != 1 {
		t.Fatal("the requester should only see its own waiting state and the list of approved devices")
	}
	status("", false)
	status(newPhone(t).key.ID(), false)
	status(first.key.ID(), true)
	if _, err := b.AllowCode(second.key.Code()); err != nil {
		t.Fatal(err)
	}
	status(first.key.ID(), false)
	third := newPhone(t)
	b.Handle(t.Context(), third.approve())
	status(first.key.ID(), true)
	status(second.key.ID(), true)
	status(third.key.ID(), false)
	c.move(pendingFor)
	status(second.key.ID(), false)
}

// TestOnlyTheSignatureOfAnApprovedDeviceOpens is the server that lies: it repeats, moves and forges what a device signed.
func TestOnlyTheSignatureOfAnApprovedDeviceOpens(t *testing.T) {
	b, c := newBook(t, nil)
	p := approved(t, b)
	stranger := newPhone(t)
	refused := func(name string, in ws1.DevicesRequest, want string) {
		t.Helper()
		if out := b.Handle(t.Context(), in); out.Refusal != want {
			t.Errorf("%s: %q, want %q", name, out.Refusal, want)
		}
		if b.Allowed("c1") {
			t.Fatalf("%s: it opened", name)
		}
	}
	refused("a device nobody approved gets no challenge", ws1.DevicesRequest{Op: ws1.DevicesChallenge, DeviceID: stranger.key.ID()}, ws1.DevicesRefusedDevice)
	refused("a challenge the computer did not give", p.open("host-1", "0123456789abcdef"), ws1.DevicesRefusedChallenge)
	refused("another computer", p.open("host-2", p.challenge(b)), ws1.DevicesRefusedSignature)
	forged := stranger.open("host-1", p.challenge(b))
	forged.DeviceID = p.key.ID()
	refused("a key of the server", forged, ws1.DevicesRefusedSignature)
	longer := p.open("host-1", p.challenge(b))
	longer.TTLSeconds = 43200
	refused("a longer term", longer, ws1.DevicesRefusedSignature)
	longer.TTLSeconds = 1 << 40
	longer.Challenge = p.challenge(b)
	refused("no end", longer, ws1.DevicesRefusedInvalid)
	late := p.open("host-1", p.challenge(b))
	c.move(challengeFor)
	refused("an old challenge", late, ws1.DevicesRefusedChallenge)

	good := p.open("host-1", p.challenge(b))
	if out := b.Handle(t.Context(), good); out.Refusal != "" || len(out.Access) != 1 || out.Access[0].SecondsLeft != 3600 {
		t.Fatalf("the signature does not open: %+v", out)
	}
	if !b.Allowed("c1") || b.Allowed("c2") || b.Allowed("") {
		t.Fatal("it opened something else")
	}
	if !b.AccessUntil("c1").Equal(c.now().Add(time.Hour)) || !b.AccessUntil("c2").IsZero() {
		t.Fatal("wrong signed access deadline")
	}
	// The term is counted by the clock of the computer, and a clock set back does not make it longer.
	c.move(-time.Hour)
	if b.Allowed("c1") {
		t.Fatal("a clock set back keeps the access")
	}
	c.move(2 * time.Hour)
	if !b.AccessUntil("c1").IsZero() {
		t.Fatal("the deadline itself must deny access")
	}
	refused("the same signature again", good, ws1.DevicesRefusedChallenge)
}

// TestWhatThePersonTakesAwayIsGoneAtOnce: closing, and forgetting by the command in the terminal, which is another process with the same file.
func TestWhatThePersonTakesAwayIsGoneAtOnce(t *testing.T) {
	b, _ := newBook(t, nil)
	p := approved(t, b)
	for name, take := range map[string]func(){
		"close": func() {
			b.Handle(t.Context(), ws1.DevicesRequest{Op: ws1.DevicesClose, ConversationID: "c1"})
		},
		"forget": func() {
			if err := New(b.cfg).Forget(p.key.ID()); err != nil {
				t.Fatal(err)
			}
		},
	} {
		if name == "forget" && !hasDevice(b, p) {
			p = approved(t, b)
		}
		if out := b.Handle(t.Context(), p.open("host-1", p.challenge(b))); out.Refusal != "" {
			t.Fatal(out.Refusal)
		}
		take()
		if b.Allowed("c1") {
			t.Fatalf("%s: the access holds", name)
		}
		// The computer is asked to end it until it says that it did, also after a restart.
		if got := New(b.cfg).Closed(); !slices.Equal(got, []string{"c1"}) || !slices.Equal(b.Closed(), got) {
			t.Fatalf("%s: the computer does not learn what to end: %v", name, got)
		}
		if name == "forget" {
			p = approved(t, b)
		}
		// Another access neither takes over what still runs nor hides it from the computer.
		if out := b.Handle(t.Context(), p.open("host-1", p.challenge(b))); out.Refusal != ws1.DevicesRefusedStopping || len(out.Access) != 0 || b.Allowed("c1") || !slices.Equal(b.Closed(), []string{"c1"}) {
			t.Fatalf("%s: a new access took over the old session: %+v %v", name, out, b.Closed())
		}
		b.Ended("c1")
		if out := b.Handle(t.Context(), p.open("host-1", p.challenge(b))); out.Refusal != "" || len(b.Closed()) != 0 || !b.Allowed("c1") {
			t.Fatalf("%s: nothing opens after the old session ended: %q %v", name, out.Refusal, b.Closed())
		}
	}
	if info, err := os.Stat(filepath.Join(b.cfg.Dir, fileName)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the list is readable by others: %v %v", info, err)
	}
	// A computer connected again is another computer: nothing approved for the old registration opens it.
	cfg := b.cfg
	cfg.HostID = "host-2"
	if devices, _, err := New(cfg).Devices(); err != nil || len(devices) != 0 {
		t.Fatalf("the devices of another registration: %v %v", devices, err)
	}
}

// TestAForgottenDeviceTakesTheWorkOfAnAccessThatRanOut: the agent works on after the twelve hours, and the person who lost the phone ends that
// work too. What ran out never opens again, whatever the clock of the computer shows.
func TestAForgottenDeviceTakesTheWorkOfAnAccessThatRanOut(t *testing.T) {
	b, c := newBook(t, nil)
	p := approved(t, b)
	if out := b.Handle(t.Context(), p.open("host-1", p.challenge(b))); out.Refusal != "" {
		t.Fatal(out.Refusal)
	}
	c.move(24 * time.Hour)
	other := approved(t, b) // any change of the list
	c.move(-24 * time.Hour)
	if b.Allowed("c1") {
		t.Fatal("a clock set back opened an access that ran out")
	}
	c.move(90 * 24 * time.Hour)
	if err := b.Forget(other.key.ID()); err != nil || len(b.Closed()) != 0 {
		t.Fatalf("another device took the access with it: %v %v", err, b.Closed())
	}
	if err := b.Forget(p.key.ID()); err != nil || !slices.Equal(b.Closed(), []string{"c1"}) {
		t.Fatalf("the work of the forgotten device goes on: %v %v", err, b.Closed())
	}
}

func hasDevice(b *Book, p phone) bool {
	return b.Handle(context.Background(), ws1.DevicesRequest{Op: ws1.DevicesStatus, DeviceID: p.key.ID()}).Device == ws1.DeviceApproved
}

type answers struct {
	mu    sync.Mutex
	shown []string
	allow bool
	err   error
}

func (a *answers) Ask(_ context.Context, _, code string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.shown = append(a.shown, code)
	return a.allow, a.err
}

// settle waits until no window is open.
func settle(t *testing.T, b *Book) {
	t.Helper()
	for range 200 {
		b.mu.Lock()
		asking := b.asking
		b.mu.Unlock()
		if asking == "" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the window does not end")
}

// TestTheWindowShowsTheCodeOfTheKeyThatArrived: a key the server put in between has another code, and only the shown key is approved.
func TestTheWindowShowsTheCodeOfTheKeyThatArrived(t *testing.T) {
	window := &answers{allow: true}
	b, _ := newBook(t, window)
	p, server := newPhone(t), newPhone(t)
	b.Handle(t.Context(), server.approve())
	settle(t, b)
	if window.shown[0] != server.key.Code() || window.shown[0] == p.key.Code() {
		t.Fatalf("the window shows %v", window.shown)
	}
	if hasDevice(b, p) || !hasDevice(b, server) {
		t.Fatal("another key was approved")
	}
}

// TestTheServerCannotFloodThePersonWithWindows: a refused device is not asked about again, and a few unanswered windows are the last ones
// of the hour; the command at the computer still works.
func TestTheServerCannotFloodThePersonWithWindows(t *testing.T) {
	window := &answers{}
	b, c := newBook(t, window)
	p := newPhone(t)
	for range 3 {
		b.Handle(t.Context(), p.approve())
		settle(t, b)
	}
	if len(window.shown) != 1 || b.Handle(t.Context(), ws1.DevicesRequest{Op: ws1.DevicesStatus, DeviceID: p.key.ID()}).Device != ws1.DeviceRefused {
		t.Fatalf("a refused device opened %d windows", len(window.shown))
	}
	window.err = errors.New("nobody answered")
	last := p
	for range maxPending {
		last = newPhone(t)
		b.Handle(t.Context(), last.approve())
		settle(t, b)
	}
	if len(window.shown) != dialogsPerHour {
		t.Fatalf("%d windows in an hour", len(window.shown))
	}
	if out := b.Handle(t.Context(), newPhone(t).approve()); out.Refusal != ws1.DevicesRefusedLimit {
		t.Fatalf("one request too many: %q", out.Refusal)
	}
	if _, err := b.AllowCode(last.key.Code()); err != nil || !hasDevice(b, last) {
		t.Fatal("the command at the computer does not approve")
	}
	c.move(pendingFor)
	if _, err := b.AllowCode(p.key.Code()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a request that ended is approved: %v", err)
	}
}
