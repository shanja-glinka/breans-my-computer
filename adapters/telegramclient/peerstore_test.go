package telegramclient

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/tg"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// reopen starts a new client on the same state folder, as after a restart.
func reopen(t *testing.T, dir string) *Client {
	t.Helper()
	c, err := New(Options{APIID: 12345, APIHash: "hash", StateDir: dir, Sealer: fakeSealer{}, Now: testNow})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// seedPeers records one user, one chat and one channel, and saves them.
func seedPeers(t *testing.T, c *Client) {
	t.Helper()
	c.peers.absorb(
		[]tg.UserClass{&tg.User{ID: 42, AccessHash: 777, FirstName: "Ann", Username: "ann_k"}},
		[]tg.ChatClass{&tg.Chat{ID: 3, Title: "Family"}, &tg.Channel{ID: 9, AccessHash: 555, Title: "News", Broadcast: true, Username: "news_d"}},
	)
	if err := c.peerStore.flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
}

func TestPeerCacheRoundTripSurvivesRestart(t *testing.T) {
	c, dir := newConfiguredClient(t)
	seedPeers(t, c)
	info, err := os.Stat(filepath.Join(dir, "telegram", peersFile))
	if err != nil {
		t.Fatalf("peer cache file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}

	again := reopen(t, dir)
	in, peer, ok := again.peers.lookup("user:42")
	if !ok {
		t.Fatal("user:42 is unknown after restart")
	}
	if u, isUser := in.(*tg.InputPeerUser); !isUser || u.AccessHash != 777 {
		t.Fatalf("input of user:42 = %#v", in)
	}
	if peer.Title != "Ann" || peer.Kind != orchestration.TelegramPeerUser {
		t.Fatalf("peer of user:42 = %+v", peer)
	}
	if ref, ok := again.peers.refByUsername("ANN_K"); !ok || ref != "user:42" {
		t.Fatalf("username lookup = %q, %v", ref, ok)
	}
	in, _, ok = again.peers.lookup("channel:9")
	if !ok {
		t.Fatal("channel:9 is unknown after restart")
	}
	if ch, isChannel := in.(*tg.InputPeerChannel); !isChannel || ch.AccessHash != 555 {
		t.Fatalf("input of channel:9 = %#v", in)
	}
	if p, ok := again.peers.peer("channel:9"); !ok || p.Kind != orchestration.TelegramPeerChannel {
		t.Fatalf("peer of channel:9 = %+v", p)
	}
	if _, _, ok := again.peers.lookup("chat:3"); !ok {
		t.Fatal("chat:3 is unknown after restart")
	}
}

func TestPeerCacheTamperIsIgnored(t *testing.T) {
	c, dir := newConfiguredClient(t)
	seedPeers(t, c)
	path := filepath.Join(dir, "telegram", peersFile)
	sealed, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	sealed[0] ^= 0xff
	if err := os.WriteFile(path, sealed, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, _, ok := reopen(t, dir).peers.lookup("user:42"); ok {
		t.Fatal("a tampered peer cache must not be trusted")
	}
}

func TestPeerCacheOtherPurposeIsIgnored(t *testing.T) {
	c, dir := newConfiguredClient(t)
	seedPeers(t, c)
	path := filepath.Join(dir, "telegram", peersFile)
	sealed, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	plain, err := fakeSealer{}.Open(sealed, []byte(peersAAD))
	if err != nil {
		t.Fatalf("open own file: %v", err)
	}
	wrong, err := fakeSealer{}.Seal(plain, []byte(sessionAAD))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if err := os.WriteFile(path, wrong, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, _, ok := reopen(t, dir).peers.lookup("user:42"); ok {
		t.Fatal("a peer cache sealed for another purpose must not be trusted")
	}
}

func TestPeerCacheSaveIsDebounced(t *testing.T) {
	c, dir := newConfiguredClient(t)
	c.peerStore.delay = 10 * time.Millisecond
	c.peers.absorb([]tg.UserClass{&tg.User{ID: 1, AccessHash: 2}}, nil)
	c.peers.absorb([]tg.UserClass{&tg.User{ID: 3, AccessHash: 4}}, nil)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, _, ok := reopen(t, dir).peers.lookup("user:3"); ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the changes were not saved after the delay")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, _, ok := reopen(t, dir).peers.lookup("user:1"); !ok {
		t.Fatal("the first change must be saved too")
	}
}

func TestPeerCacheClearRemovesTheFile(t *testing.T) {
	c, dir := newConfiguredClient(t)
	seedPeers(t, c)
	if err := c.peerStore.clear(); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "telegram", peersFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("peer cache file after clear: %v", err)
	}
	if _, _, ok := c.peers.lookup("user:42"); ok {
		t.Fatal("the cache must be empty after clear")
	}
}
