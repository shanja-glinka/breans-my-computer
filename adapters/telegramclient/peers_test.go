package telegramclient

import (
	"errors"
	"testing"

	"github.com/gotd/td/tg"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

func TestParsePeerRef(t *testing.T) {
	cases := []struct {
		in        string
		wantKind  refKind
		wantCanon string
		wantErr   bool
	}{
		{in: "me", wantKind: refMe},
		{in: "@Some_User", wantKind: refUsername},
		{in: "user:42", wantKind: refUser, wantCanon: "user:42"},
		{in: " chat:7 ", wantKind: refChat, wantCanon: "chat:7"},
		{in: "channel:1000", wantKind: refChannel, wantCanon: "channel:1000"},
		{in: "@ab", wantErr: true},
		{in: "@1starts_with_digit", wantErr: true},
		{in: "@bad-dash_name", wantErr: true},
		{in: "user:0", wantErr: true},
		{in: "user:-5", wantErr: true},
		{in: "user:007", wantErr: true},
		{in: "user:abc", wantErr: true},
		{in: "group:3", wantErr: true},
		{in: "", wantErr: true},
		{in: "42", wantErr: true},
	}
	for _, tc := range cases {
		p, err := parsePeerRef(tc.in)
		if tc.wantErr {
			if !errors.Is(err, orchestration.ErrTelegramInvalidInput) {
				t.Errorf("parsePeerRef(%q): want ErrTelegramInvalidInput, got %v", tc.in, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("parsePeerRef(%q): %v", tc.in, err)
		}
		if p.kind != tc.wantKind {
			t.Errorf("parsePeerRef(%q): kind %d, want %d", tc.in, p.kind, tc.wantKind)
		}
		if p.canonical() != tc.wantCanon {
			t.Errorf("parsePeerRef(%q): canonical %q, want %q", tc.in, p.canonical(), tc.wantCanon)
		}
	}
	p, _ := parsePeerRef("@Some_User")
	if p.username != "some_user" {
		t.Errorf("username not lower-cased: %q", p.username)
	}
}

func TestPeerRefOfTelegramPeers(t *testing.T) {
	if ref, ok := peerRefOf(&tg.PeerChannel{ChannelID: 9}); !ok || ref != "channel:9" {
		t.Errorf("channel peer: %q %v", ref, ok)
	}
	if ref, ok := peerRefOf(&tg.PeerUser{UserID: 3}); !ok || ref != "user:3" {
		t.Errorf("user peer: %q %v", ref, ok)
	}
	if _, ok := peerRefOf(nil); ok {
		t.Errorf("nil peer must not have a reference")
	}
}

func TestDialogOffsetRoundTrip(t *testing.T) {
	tok := encodeOffset(1700000000, 55, "channel:9")
	off, err := decodeOffset(tok)
	if err != nil {
		t.Fatalf("decodeOffset: %v", err)
	}
	if off.date != 1700000000 || off.msgID != 55 || off.ref != "channel:9" {
		t.Errorf("round trip changed the offset: %+v", off)
	}
	for _, bad := range []string{"", "1|2", "x|2|user:1", "1|2|@name", "1|2|me"} {
		if _, err := decodeOffset(bad); !errors.Is(err, orchestration.ErrTelegramInvalidInput) {
			t.Errorf("decodeOffset(%q): want invalid input, got %v", bad, err)
		}
	}
}

func TestPeerCacheNeedsAccessHashForInput(t *testing.T) {
	pc := newPeerCache()
	pc.absorb([]tg.UserClass{
		&tg.User{ID: 1, AccessHash: 11, FirstName: "Ann", LastName: "Lee", Username: "Ann_Lee"},
		&tg.User{ID: 2, AccessHash: 22, Min: true},
	}, []tg.ChatClass{
		&tg.Channel{ID: 3, AccessHash: 33, Title: "News", Broadcast: true, Username: "news_chan"},
		&tg.Chat{ID: 4, Title: "Friends"},
	})
	in, peer, ok := pc.lookup("user:1")
	if !ok || in == nil || peer.Title != "Ann Lee" {
		t.Fatalf("user:1 lookup: ok=%v peer=%+v", ok, peer)
	}
	if _, _, ok := pc.lookup("user:2"); ok {
		t.Errorf("a minimal user must not give an input peer")
	}
	if ref, ok := pc.refByUsername("ANN_lee"); !ok || ref != "user:1" {
		t.Errorf("username lookup: %q %v", ref, ok)
	}
	if ref, ok := pc.refByUsername("news_chan"); !ok || ref != "channel:3" {
		t.Errorf("channel username lookup: %q %v", ref, ok)
	}
	if peer, ok := pc.peer("channel:3"); !ok || peer.Kind != orchestration.TelegramPeerChannel {
		t.Errorf("broadcast channel kind: %+v", peer)
	}
	if _, chat, ok := pc.lookup("chat:4"); !ok || chat.Title != "Friends" {
		t.Errorf("a basic chat needs no access hash: ok=%v chat=%+v", ok, chat)
	}
}
