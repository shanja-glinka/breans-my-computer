package telegramclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/shanja-glinka/agent-threads/services/main/internal/ports/orchestration"
)

// newConfiguredClient builds a configured client over a temp state directory; it makes no connection.
func newConfiguredClient(t *testing.T) (c *Client, dir string) {
	t.Helper()
	dir = t.TempDir()
	c, err := New(Options{APIID: 12345, APIHash: "hash", StateDir: dir, Sealer: fakeSealer{}, Now: testNow})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, dir
}

func TestUnconfiguredClientReturnsNotConfigured(t *testing.T) {
	c, err := New(Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("New without keys must succeed: %v", err)
	}
	ctx := context.Background()
	calls := map[string]func() error{
		"Status":         func() error { _, err := c.Status(ctx); return err },
		"StartQRLogin":   func() error { _, err := c.StartQRLogin(ctx); return err },
		"LoginState":     func() error { _, err := c.LoginState("x"); return err },
		"SubmitPassword": func() error { return c.SubmitPassword(ctx, "x", "p") },
		"Logout":         func() error { return c.Logout(ctx) },
		"Dialogs":        func() error { _, err := c.Dialogs(ctx, orchestration.TelegramDialogQuery{}); return err },
		"Resolve":        func() error { _, err := c.Resolve(ctx, "me"); return err },
		"History":        func() error { _, err := c.History(ctx, "me", orchestration.TelegramHistoryQuery{}); return err },
		"Search":         func() error { _, err := c.Search(ctx, "", "q", 5); return err },
		"Send": func() error {
			_, err := c.Send(ctx, orchestration.TelegramSend{Peer: "me", Text: "t", RandomID: 1})
			return err
		},
		"SendMedia":     func() error { _, err := c.SendMedia(ctx, orchestration.TelegramSendMedia{}); return err },
		"Forward":       func() error { _, err := c.Forward(ctx, orchestration.TelegramForward{}); return err },
		"React":         func() error { return c.React(ctx, "me", 1, "x") },
		"MarkRead":      func() error { return c.MarkRead(ctx, "me", 1) },
		"Edit":          func() error { return c.Edit(ctx, "me", 1, "t") },
		"Delete":        func() error { return c.Delete(ctx, "me", []int{1}, false) },
		"DownloadMedia": func() error { _, err := c.DownloadMedia(ctx, "me", 1); return err },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, orchestration.ErrTelegramNotConfigured) {
			t.Errorf("%s: want ErrTelegramNotConfigured, got %v", name, err)
		}
	}
	if st, err := c.Status(ctx); st.Configured || !errors.Is(err, orchestration.ErrTelegramNotConfigured) {
		t.Errorf("Status must report Configured=false: %+v %v", st, err)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close of an unconfigured client: %v", err)
	}
}

func TestNewConfiguredNeedsStateDirAndSealer(t *testing.T) {
	if _, err := New(Options{APIID: 1, APIHash: "h", Sealer: fakeSealer{}}); err == nil {
		t.Errorf("configured client without StateDir must fail")
	}
	if _, err := New(Options{APIID: 1, APIHash: "h", StateDir: t.TempDir()}); err == nil {
		t.Errorf("configured client without Sealer must fail")
	}
}

func TestLoginStateExposesTokenOnlyWhileWaiting(t *testing.T) {
	c, _ := newConfiguredClient(t)
	c.logins["w"] = &login{
		phase: orchestration.TelegramLoginWaitingScan, tokenURL: "tg://login?token=abc",
		expires: testNow().Add(time.Minute), password: make(chan string, 1), cancel: func() {},
	}
	st, err := c.LoginState("w")
	if err != nil || st.State != orchestration.TelegramLoginWaitingScan || st.TokenURL == "" {
		t.Fatalf("waiting login: %+v %v", st, err)
	}
	c.logins["p"] = &login{
		phase: orchestration.TelegramLoginPasswordNeeded, tokenURL: "tg://login?token=leftover", hint: "pet",
		password: make(chan string, 1), cancel: func() {},
	}
	st, err = c.LoginState("p")
	if err != nil || st.TokenURL != "" || st.PasswordHint != "pet" {
		t.Errorf("password login must not carry a token: %+v %v", st, err)
	}
	if _, err := c.LoginState("missing"); !errors.Is(err, orchestration.ErrTelegramLoginUnknown) {
		t.Errorf("unknown login: %v", err)
	}
}

func TestSubmitPasswordOnlyWhileWaiting(t *testing.T) {
	c, _ := newConfiguredClient(t)
	ctx := context.Background()
	lg := &login{phase: orchestration.TelegramLoginPasswordNeeded, password: make(chan string, 1), cancel: func() {}}
	c.logins["p"] = lg
	if err := c.SubmitPassword(ctx, "p", "secret"); err != nil {
		t.Fatalf("submit while waiting: %v", err)
	}
	if got := <-lg.password; got != "secret" {
		t.Errorf("password not delivered")
	}
	c.logins["w"] = &login{phase: orchestration.TelegramLoginWaitingScan, password: make(chan string, 1), cancel: func() {}}
	if err := c.SubmitPassword(ctx, "w", "secret"); !errors.Is(err, orchestration.ErrTelegramLoginNotWaiting) {
		t.Errorf("submit to a scanning login: %v", err)
	}
	if err := c.SubmitPassword(ctx, "none", "secret"); !errors.Is(err, orchestration.ErrTelegramLoginUnknown) {
		t.Errorf("submit to an unknown login: %v", err)
	}
	if err := c.SubmitPassword(ctx, "p", ""); !errors.Is(err, orchestration.ErrTelegramInvalidInput) {
		t.Errorf("empty password: %v", err)
	}
}

func TestCancelLoginEndsRunningLoginOnly(t *testing.T) {
	c, _ := newConfiguredClient(t)
	canceled := false
	c.logins["r"] = &login{phase: orchestration.TelegramLoginWaitingScan, password: make(chan string, 1), cancel: func() { canceled = true }}
	c.CancelLogin("r")
	st, _ := c.LoginState("r")
	if st.State != orchestration.TelegramLoginFailed || st.Error != "canceled" || !canceled {
		t.Errorf("cancel: state %+v canceled=%v", st, canceled)
	}
	done := false
	c.logins["d"] = &login{phase: orchestration.TelegramLoginDone, password: make(chan string, 1), cancel: func() { done = true }}
	c.CancelLogin("d")
	if st, _ := c.LoginState("d"); st.State != orchestration.TelegramLoginDone || done {
		t.Errorf("a finished login must stay as it is: %+v", st)
	}
}

func TestSupersedeEndsEarlierWaitingLogin(t *testing.T) {
	c, _ := newConfiguredClient(t)
	ended := false
	c.logins["old"] = &login{phase: orchestration.TelegramLoginWaitingScan, password: make(chan string, 1), cancel: func() { ended = true }}
	c.mu.Lock()
	c.supersedeLocked()
	c.mu.Unlock()
	st, _ := c.LoginState("old")
	if st.State != orchestration.TelegramLoginFailed || st.Error != "superseded" || !ended {
		t.Errorf("superseded login: %+v ended=%v", st, ended)
	}
}

func TestPruneRemovesOnlyOldMediaFiles(t *testing.T) {
	c, dir := newConfiguredClient(t)
	media := mediaDirOf(dir)
	sub := filepath.Join(media, "user-1")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(sub, "10.jpg")
	fresh := filepath.Join(sub, "11.jpg")
	for _, p := range []string{old, fresh} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(old, testNow().Add(-20*24*time.Hour), testNow().Add(-20*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(fresh, testNow().Add(-24*time.Hour), testNow().Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	removed, err := c.Prune(14 * 24 * time.Hour)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	if removed != 1 {
		t.Errorf("removed %d files, want 1", removed)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old media must be gone: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh media must stay: %v", err)
	}
}

func TestPruneWithoutMediaFolderIsNoop(t *testing.T) {
	c, err := New(Options{Now: testNow})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := c.Prune(time.Hour); n != 0 || err != nil {
		t.Errorf("no media folder: %d %v", n, err)
	}
}

func TestSendReturnsIDOfItsRandomID(t *testing.T) {
	var sent int64
	cn := newTestConn(func(input bin.Encoder, output bin.Decoder) error {
		req, ok := input.(*tg.MessagesSendMessageRequest)
		if !ok {
			t.Fatalf("unexpected request %T", input)
		}
		sent = req.RandomID
		box, ok := output.(*tg.UpdatesBox)
		if !ok {
			t.Fatalf("unexpected output %T", output)
		}
		box.Updates = &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateMessageID{ID: 77, RandomID: req.RandomID}}, Date: 1700000000}
		return nil
	})
	cn.peers.absorb([]tg.UserClass{&tg.User{ID: 5, AccessHash: 9}}, nil)
	got, err := cn.send(context.Background(), orchestration.TelegramSend{Peer: "user:5", Text: "hi", RandomID: 424242})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if sent != 424242 {
		t.Errorf("the caller's random id must reach Telegram, got %d", sent)
	}
	if got.MessageID != 77 || got.PeerRef != "user:5" || got.Date.Unix() != 1700000000 {
		t.Errorf("receipt: %+v", got)
	}
}

func TestSendShortAnswerAndMissingReceipt(t *testing.T) {
	ctx := context.Background()
	short := newTestConn(func(_ bin.Encoder, output bin.Decoder) error {
		output.(*tg.UpdatesBox).Updates = &tg.UpdateShortSentMessage{ID: 9, Date: 1700000002}
		return nil
	})
	short.peers.absorb([]tg.UserClass{&tg.User{ID: 5, AccessHash: 9}}, nil)
	got, err := short.send(ctx, orchestration.TelegramSend{Peer: "user:5", Text: "hi", RandomID: 1})
	if err != nil || got.MessageID != 9 {
		t.Errorf("short answer: %+v %v", got, err)
	}
	none := newTestConn(func(_ bin.Encoder, output bin.Decoder) error {
		output.(*tg.UpdatesBox).Updates = &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateMessageID{ID: 1, RandomID: 2}}}
		return nil
	})
	none.peers.absorb([]tg.UserClass{&tg.User{ID: 5, AccessHash: 9}}, nil)
	if _, err := none.send(ctx, orchestration.TelegramSend{Peer: "user:5", Text: "hi", RandomID: 3}); !errors.Is(err, orchestration.ErrTelegramNoReceipt) {
		t.Errorf("missing receipt: %v", err)
	}
}

func TestSendDuplicateAndFloodWaitAreMapped(t *testing.T) {
	ctx := context.Background()
	dup := newTestConn(func(bin.Encoder, bin.Decoder) error { return tgerr.New(400, "RANDOM_ID_DUPLICATE") })
	dup.peers.absorb([]tg.UserClass{&tg.User{ID: 5, AccessHash: 9}}, nil)
	if _, err := dup.send(ctx, orchestration.TelegramSend{Peer: "user:5", Text: "hi", RandomID: 1}); !errors.Is(err, orchestration.ErrTelegramDuplicate) {
		t.Errorf("duplicate: %v", err)
	}
	flood := newTestConn(func(bin.Encoder, bin.Decoder) error { return tgerr.New(420, "FLOOD_WAIT_9") })
	flood.peers.absorb([]tg.UserClass{&tg.User{ID: 5, AccessHash: 9}}, nil)
	_, err := flood.send(ctx, orchestration.TelegramSend{Peer: "user:5", Text: "hi", RandomID: 1})
	var fw *orchestration.TelegramFloodWaitError
	if !errors.As(err, &fw) || fw.Seconds != 9 {
		t.Errorf("flood wait: %v", err)
	}
}

func TestSendValidatesBeforeCalling(t *testing.T) {
	calls := 0
	cn := newTestConn(func(bin.Encoder, bin.Decoder) error { calls++; return nil })
	ctx := context.Background()
	if _, err := cn.send(ctx, orchestration.TelegramSend{Peer: "user:5", Text: "hi"}); !errors.Is(err, orchestration.ErrTelegramInvalidInput) {
		t.Errorf("zero random id must be refused: %v", err)
	}
	if _, err := cn.send(ctx, orchestration.TelegramSend{Peer: "user:5", Text: "  ", RandomID: 1}); !errors.Is(err, orchestration.ErrTelegramInvalidInput) {
		t.Errorf("empty text must be refused: %v", err)
	}
	if calls != 0 {
		t.Errorf("validation must come before any call, got %d", calls)
	}
}

func TestForwardReportsMissingReceipt(t *testing.T) {
	cn := newTestConn(func(_ bin.Encoder, output bin.Decoder) error {
		output.(*tg.UpdatesBox).Updates = &tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateMessageID{ID: 31, RandomID: 100}}}
		return nil
	})
	cn.peers.absorb([]tg.UserClass{&tg.User{ID: 5, AccessHash: 9}, &tg.User{ID: 6, AccessHash: 8}}, nil)
	out, err := cn.forward(context.Background(), orchestration.TelegramForward{
		FromPeer: "user:5", MessageIDs: []int{1, 2}, ToPeer: "user:6", RandomIDs: []int64{100, 101},
	})
	if !errors.Is(err, orchestration.ErrTelegramNoReceipt) {
		t.Errorf("partial forward: want ErrTelegramNoReceipt, got %v", err)
	}
	if len(out) != 2 || out[0].MessageID != 31 || out[1].MessageID != 0 {
		t.Errorf("partial forward receipts: %+v", out)
	}
}

func TestResolveUnknownUsernameIsNotFound(t *testing.T) {
	cn := newTestConn(func(bin.Encoder, bin.Decoder) error { return tgerr.New(400, "USERNAME_NOT_OCCUPIED") })
	if _, _, err := cn.resolve(context.Background(), "@nobody_here"); !errors.Is(err, orchestration.ErrTelegramPeerNotFound) {
		t.Errorf("unknown username: %v", err)
	}
}

func TestMediaHelpers(t *testing.T) {
	if got := safeSegment("user:12"); got != "user_12" {
		t.Errorf("safeSegment: %q", got)
	}
	if got := cleanExt(".JPG"); got != ".jpg" {
		t.Errorf("cleanExt upper: %q", got)
	}
	if got := cleanExt("../x"); got != "" {
		t.Errorf("cleanExt must refuse a path: %q", got)
	}
	doc := &tg.Document{MimeType: "application/pdf", Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeFilename{FileName: "report.PDF"}}}
	if got := documentExt(doc); got != ".pdf" {
		t.Errorf("documentExt by file name: %q", got)
	}
	if got := documentExt(&tg.Document{}); got != ".bin" {
		t.Errorf("documentExt fallback: %q", got)
	}
	typ, size := largestPhoto([]tg.PhotoSizeClass{
		&tg.PhotoSize{Type: "m", Size: 10}, &tg.PhotoSize{Type: "y", Size: 300}, &tg.PhotoSize{Type: "s", Size: 20},
	})
	if typ != "y" || size != 300 {
		t.Errorf("largest photo: %q %d", typ, size)
	}
	if _, _, _, err := mediaOf(&tg.MessageMediaPhoto{}); !errors.Is(err, orchestration.ErrTelegramNoMedia) {
		t.Errorf("photo without a photo: %v", err)
	}
	if _, _, _, err := mediaOf(nil); !errors.Is(err, orchestration.ErrTelegramNoMedia) {
		t.Errorf("no media: %v", err)
	}
}
