package operations

import "errors"

// ErrUnavailable means that an operation is not enabled for this deployment.
var ErrUnavailable = errors.New("operation unavailable")

// ErrConfirmation means that a confirmation expired, was consumed, or belongs to another actor.
var ErrConfirmation = errors.New("invalid confirmation")
