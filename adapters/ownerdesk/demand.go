package ownerdesk

import (
	"context"
	"errors"
	"slices"
	"time"
)

// ErrDemandHistory means the local request budget could not be verified.
var ErrDemandHistory = errors.New("the local Wordstat request history is unavailable")

// ErrPrivateRead means the request may already have seen private text.
var ErrPrivateRead = errors.New("private files or notes may have been read. Ask the owner for a separate Wordstat request")

// TakeDemand reserves one paid request against both rolling windows on
// this computer. The lock also orders this check with private read marks.
// A delayed caller cannot discard a newer caller's reservation.
func (d Desk) TakeDemand(ctx context.Context, request string) error {
	return d.takeDemand(ctx, request, time.Now)
}

func (d Desk) takeDemand(ctx context.Context, request string, clock func() time.Time) error {
	unlock, err := d.lock(ctx)
	if err != nil {
		return ErrDemandHistory
	}
	defer unlock()
	if request == "" {
		return ErrDemandHistory
	}
	read, err := d.HasRead(request)
	if err != nil {
		return ErrDemandHistory
	}
	if read {
		return ErrPrivateRead
	}
	now := clock()
	const file = "wordstat.json"
	var calls []time.Time
	if err := d.read(file, &calls); err != nil {
		return ErrDemandHistory
	}
	calls = slices.DeleteFunc(calls, func(t time.Time) bool { return now.Sub(t) >= time.Hour })
	recent := 0
	for _, t := range calls {
		if now.Sub(t) < time.Second {
			recent++
		}
	}
	if recent >= 10 || len(calls) >= 100 {
		return ErrLimit
	}
	if d.write(file, append(calls, now.UTC())) != nil {
		return ErrDemandHistory
	}
	return nil
}
