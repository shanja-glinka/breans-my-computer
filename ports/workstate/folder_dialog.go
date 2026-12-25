package workstate

import (
	"context"
	"errors"
)

// Errors of the system folder dialog (IMPL-070, D-127).
var (
	// ErrDialogCancelled reports that the person closed the dialog without choosing a folder.
	ErrDialogCancelled = errors.New("folder dialog cancelled")
	// ErrDialogUnavailable reports that the computer cannot show the dialog: no desktop session, a system without one, or
	// no program to open it.
	ErrDialogUnavailable = errors.New("folder dialog unavailable")
)

// FolderDialog opens the folder dialog of the desktop of this computer and returns the folder the person picked.
type FolderDialog interface {
	// Pick shows the dialog and waits for the choice. It returns ErrDialogCancelled when the person closes it and
	// ErrDialogUnavailable when it cannot be shown; the path it returns is the person's own and is checked like a typed one.
	Pick(ctx context.Context) (string, error)
}
