package telegramclient

import (
	"testing"
	"time"

	"github.com/gotd/td/tg"
)

func TestParseSentReadsMessageIDByRandomID(t *testing.T) {
	upd := &tg.Updates{
		Updates: []tg.UpdateClass{
			&tg.UpdateMessageID{ID: 77, RandomID: 123},
			&tg.UpdateMessageID{ID: 78, RandomID: 456},
		},
		Date: 1700000000,
	}
	rc := parseSent(upd, testNow())
	if id, ok := rc.messageID(456); !ok || id != 78 {
		t.Errorf("random 456: got %d %v, want 78", id, ok)
	}
	if id, ok := rc.messageID(123); !ok || id != 77 {
		t.Errorf("random 123: got %d %v, want 77", id, ok)
	}
	if _, ok := rc.messageID(999); ok {
		t.Errorf("unknown random id must not match")
	}
	if _, ok := rc.messageID(0); ok {
		t.Errorf("random id zero must not match")
	}
	if want := time.Unix(1700000000, 0).UTC(); !rc.date.Equal(want) {
		t.Errorf("date: got %v, want %v", rc.date, want)
	}
}

func TestParseSentCombinedUpdates(t *testing.T) {
	upd := &tg.UpdatesCombined{Updates: []tg.UpdateClass{&tg.UpdateMessageID{ID: 5, RandomID: 8}}, Date: 1700000001}
	rc := parseSent(upd, testNow())
	if id, ok := rc.messageID(8); !ok || id != 5 {
		t.Errorf("combined: got %d %v, want 5", id, ok)
	}
}

func TestParseSentShortSentMessage(t *testing.T) {
	rc := parseSent(&tg.UpdateShortSentMessage{ID: 9, Date: 1700000002}, testNow())
	if id, ok := rc.shortMessageID(); !ok || id != 9 {
		t.Errorf("short answer: got %d %v, want 9", id, ok)
	}
	if want := time.Unix(1700000002, 0).UTC(); !rc.date.Equal(want) {
		t.Errorf("short answer date: got %v, want %v", rc.date, want)
	}
	if _, ok := rc.messageID(1); ok {
		t.Errorf("a short answer carries no random id to match")
	}
}

func TestParseSentWithoutReceipt(t *testing.T) {
	rc := parseSent(&tg.Updates{Updates: []tg.UpdateClass{&tg.UpdateMessageID{ID: 1, RandomID: 2}}}, testNow())
	if _, ok := rc.messageID(3); ok {
		t.Errorf("no receipt for a random id that was not sent")
	}
	if !rc.date.Equal(testNow()) {
		t.Errorf("a zero answer date falls back to now: got %v", rc.date)
	}
	if _, ok := parseSent(nil, testNow()).shortMessageID(); ok {
		t.Errorf("nil answer must not give a short id")
	}
}
