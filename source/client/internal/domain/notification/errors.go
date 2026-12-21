package notification

import "errors"

// ErrNotFound reports that a notice, or the keyset position naming one, does
// not exist. Adapters translate a missing row and an identifier that is not
// one into it at their boundary, so a list never answers with a failure for
// something the caller simply invented.
var ErrNotFound = errors.New("notification not found")

// ErrStaleWatermark means the token belongs to another database epoch or names
// a prefix beyond the stored group. The client must fetch a fresh watermark.
var ErrStaleWatermark = errors.New("stale notification watermark")

// ErrStaleCursor requires a fresh list reconciliation before continuing. The
// caller must replace its loaded pages, avoiding missing or duplicate cards.
var ErrStaleCursor = errors.New("stale notification cursor")
