package telegramclient

import (
	"time"

	"github.com/gotd/td/tg"
)

// sentReceipt is what the answer of a send tells about the messages it created.
type sentReceipt struct {
	byRandom map[int64]int
	shortID  int
	date     time.Time
}

// parseSent reads the message ids of a send answer. Telegram names each sent message by its random id
// in an UpdateMessageID. An UpdateShortSentMessage answers a single send and carries no random id.
func parseSent(upd tg.UpdatesClass, now time.Time) sentReceipt {
	r := sentReceipt{byRandom: map[int64]int{}, date: now}
	var list []tg.UpdateClass
	switch u := upd.(type) {
	case *tg.Updates:
		list = u.Updates
		r.date = dateOr(u.Date, now)
	case *tg.UpdatesCombined:
		list = u.Updates
		r.date = dateOr(u.Date, now)
	case *tg.UpdateShortSentMessage:
		r.shortID = u.ID
		r.date = dateOr(u.Date, now)
	}
	for _, up := range list {
		if m, ok := up.(*tg.UpdateMessageID); ok {
			r.byRandom[m.RandomID] = m.ID
		}
	}
	return r
}

// dateOr converts a Unix time of an answer, or returns the fallback when the answer has none.
func dateOr(sec int, fallback time.Time) time.Time {
	if sec <= 0 {
		return fallback
	}
	return time.Unix(int64(sec), 0).UTC()
}

// messageID returns the id Telegram gave the message sent with this random id.
func (r sentReceipt) messageID(randomID int64) (int, bool) {
	if randomID == 0 {
		return 0, false
	}
	id, ok := r.byRandom[randomID]
	return id, ok && id > 0
}

// shortMessageID returns the id of the one message of a short answer; it is valid only for a single send.
func (r sentReceipt) shortMessageID() (int, bool) {
	return r.shortID, r.shortID > 0
}
