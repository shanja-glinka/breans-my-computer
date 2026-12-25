package orchestration

import "errors"

// ErrRefusedBeforeWork marks a failed turn whose whole stream its adapter read and found nothing but the provider's refusal: no tool call,
// no tool result, no change and no event the adapter does not know (D-192 item 13). Only an adapter that proves it joins it to the error; the
// host then may hand the same turn to the next provider login, since a second run cannot repeat anything the first one did.
var ErrRefusedBeforeWork = errors.New("the provider refused the turn before it did anything")
