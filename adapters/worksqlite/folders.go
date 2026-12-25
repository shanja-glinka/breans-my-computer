package worksqlite

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/shanja-glinka/agent-threads/services/main/internal/wire/workbridgev1"
	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

// SetFolder stores the work folder of a work. The work need not be registered yet, so a registration can store its
// folder first; the folder of a work that never registers is not listed by [Store.OtherFolders]. Mode none stores
// no path. Any other mode needs a path, and an unknown mode is an error. The container id already stored is kept.
func (s *Store) SetFolder(ctx context.Context, workID, path, mode string) error {
	if workID == "" {
		return errors.New("worksqlite: work id is required")
	}
	switch mode {
	case workbridgev1.WorkspaceNone:
		path = ""
	case workbridgev1.WorkspaceRead, workbridgev1.WorkspaceWrite:
		if path == "" {
			return fmt.Errorf("worksqlite: folder mode %q needs a path", mode)
		}
	default:
		return fmt.Errorf("worksqlite: folder mode %q is unknown", mode)
	}
	if _, err := s.db.ExecContext(ctx, upsertFolderSQL, workID, path, mode); err != nil {
		return fmt.Errorf("store folder of work %q: %w", workID, err)
	}
	return nil
}

// ChooseFolder stores the folder the owner chose for a work id that is not registered, and reports whether it did. It
// is one statement: a work that is registered, or that registers while the statement waits for the writer lock, keeps
// the folder of its registration, and the call answers false. The mode is read or write and the path is not empty.
func (s *Store) ChooseFolder(ctx context.Context, workID, path, mode string) (bool, error) {
	if workID == "" || path == "" || (mode != workbridgev1.WorkspaceRead && mode != workbridgev1.WorkspaceWrite) {
		return false, errors.New("worksqlite: a chosen folder needs a work id, a path and the mode read or write")
	}
	res, err := s.db.ExecContext(ctx, chooseFolderSQL, workID, path, mode, workID)
	if err != nil {
		return false, fmt.Errorf("choose folder of work %q: %w", workID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("choose folder of work %q: %w", workID, err)
	}
	return n == 1, nil
}

// Folder returns the stored folder path and mode of the work and whether a row exists. The path is empty exactly when
// the mode is none (D-113). The path is read only by the local core and never leaves this computer.
func (s *Store) Folder(ctx context.Context, workID string) (path, mode string, found bool, err error) {
	var container string
	err = s.db.QueryRowContext(ctx, selectFolderSQL, workID).Scan(&path, &mode, &container)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("read folder of work %q: %w", workID, err)
	}
	return path, mode, true, nil
}

// FolderGeneration returns the generation of the folder binding of the work: it grows with every write of the folder. A work without a row has generation 0.
func (s *Store) FolderGeneration(ctx context.Context, workID string) (int64, error) {
	var generation int64
	err := s.db.QueryRowContext(ctx, selectFolderGenerationSQL, workID).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read folder generation of work %q: %w", workID, err)
	}
	return generation, nil
}

// WorkspaceMode returns the folder mode the work registers with: the stored mode, or none when the work has no
// folder row.
func (s *Store) WorkspaceMode(ctx context.Context, workID string) (string, error) {
	_, mode, ok, err := s.Folder(ctx, workID)
	if err != nil {
		return "", err
	}
	if !ok {
		return workbridgev1.WorkspaceNone, nil
	}
	return mode, nil
}

// SetContainerID stores the id Core gave the work, so the host worker can ask for the folder by it.
func (s *Store) SetContainerID(ctx context.Context, workID, containerID string) error {
	if workID == "" || containerID == "" {
		return errors.New("worksqlite: work and container ids are required")
	}
	if _, err := s.db.ExecContext(ctx, setContainerSQL, workID, containerID); err != nil {
		return fmt.Errorf("store container of work %q: %w", workID, err)
	}
	return nil
}

// WorkByContainer returns the id of the work that Core gave the container id, and whether one is known.
func (s *Store) WorkByContainer(ctx context.Context, containerID string) (workID string, found bool, err error) {
	if containerID == "" {
		return "", false, nil
	}
	var id, path, mode string
	err = s.db.QueryRowContext(ctx, selectFolderByIDSQL, containerID).Scan(&id, &path, &mode)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read work of container: %w", err)
	}
	return id, true, nil
}

// OtherFolders returns the folder paths of the registered works other than workID, in the order of their ids.
func (s *Store) OtherFolders(ctx context.Context, workID string) ([]string, error) {
	return queryAll(ctx, s.db, selectOtherFoldersSQL, func(rows *sql.Rows) (string, error) {
		var p string
		err := rows.Scan(&p)
		return p, err
	}, workID)
}

// folderSaltName names the salt of the folder tokens in the local secret table.
const folderSaltName = "folder_token_salt"

// folderSaltBytes is the length of the salt of the folder tokens.
const folderSaltBytes = 32

// FolderToken returns the keyed hash (HMAC-SHA256, hex) of a resolved folder path under the salt of this store. It
// names the folder inside the fingerprint of a registration without writing the path there: two registrations of one
// command id are the same only when they name the same folder, and the path is not recoverable from the token. The
// salt is created on the first call and stays the same for the life of the data directory.
func (s *Store) FolderToken(ctx context.Context, realPath string) (string, error) {
	if realPath == "" {
		return "", errors.New("worksqlite: a folder token needs a path")
	}
	salt, err := s.folderSalt(ctx)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte(realPath))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// folderSalt reads the salt, creating it when the store has none. Two creations race only inside one process, and the
// insert keeps the first row, so every caller reads the same salt back.
func (s *Store) folderSalt(ctx context.Context) ([]byte, error) {
	read := func() ([]byte, error) {
		var salt []byte
		err := s.db.QueryRowContext(ctx, selectSecretSQL, folderSaltName).Scan(&salt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read folder token salt: %w", err)
		}
		return salt, nil
	}
	salt, err := read()
	if err != nil || len(salt) == folderSaltBytes {
		return salt, err
	}
	fresh := make([]byte, folderSaltBytes)
	if _, err := rand.Read(fresh); err != nil {
		return nil, fmt.Errorf("create folder token salt: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, insertSecretSQL, folderSaltName, fresh); err != nil {
		return nil, fmt.Errorf("store folder token salt: %w", err)
	}
	if salt, err = read(); err != nil {
		return nil, err
	}
	if len(salt) != folderSaltBytes {
		return nil, errors.New("worksqlite: the folder token salt is malformed")
	}
	return salt, nil
}

// folderHook is the folder step of a command that registers a work: it runs in the transaction of the command, after
// the transition succeeded and before anything is written, so the folder, the state, the journal and the receipt of the
// command are committed together or not at all. A replay of the command finds its receipt first and runs no step.
type folderHook struct {
	mode              string
	check             func(others []string) (string, error)
	validateSelection func(path, mode string, found bool) error
	guard             workstate.WorkRegistrationGuard
}

// ApplyWithFolder is [Store.Apply] with a folder step in the same transaction. When the transition succeeds:
//
//   - guard, when it is not nil, is called with whether a register request of the work is still undelivered in the
//     outbox, and a non-nil answer aborts the command before anything is written;
//   - validateSelection, when present, checks the path and mode the owner selected before creation, read in this
//     transaction, and may refuse the command;
//   - mode read or write stores the folder: check receives the folder paths of the registered works other than workID,
//     read in this transaction, and returns the resolved path to store, or a refusal that aborts the command;
//   - mode none stores no path; the empty mode leaves the folder of the work alone.
//
// A stored receipt with the same fingerprint is returned as it is and no step runs, so a replay never moves a folder.
// A domain refusal of the transition is stored as a refusal receipt and the folder is not touched.
func (s *Store) ApplyWithFolder(
	ctx context.Context, workID, commandID, fingerprint string, fn workstate.Transition,
	mode string, check func(others []string) (string, error), validateSelection func(path, mode string, found bool) error, guard workstate.WorkRegistrationGuard,
) (workstate.Receipt, work.State, error) {
	switch mode {
	case "", workbridgev1.WorkspaceNone:
		if validateSelection != nil {
			return workstate.Receipt{}, work.State{}, errors.New("worksqlite: a stored folder selection needs read or write mode")
		}
	case workbridgev1.WorkspaceRead, workbridgev1.WorkspaceWrite:
		if check == nil {
			return workstate.Receipt{}, work.State{}, errors.New("worksqlite: the folder check is nil")
		}
	default:
		return workstate.Receipt{}, work.State{}, fmt.Errorf("worksqlite: folder mode %q is unknown", mode)
	}
	return s.apply(ctx, workID, commandID, fingerprint, fn, &folderHook{mode: mode, check: check, validateSelection: validateSelection, guard: guard})
}

// run executes the folder step in tx.
func (h *folderHook) run(ctx context.Context, tx *sql.Tx, workID string) error {
	if h.guard != nil {
		var queued int
		if err := tx.QueryRowContext(ctx, queuedRegisterSQL, workID, registerRequestKind).Scan(&queued); err != nil {
			return fmt.Errorf("read queued registrations of work %q: %w", workID, err)
		}
		if err := h.guard(ctx, policyHistoryTxReader{q: tx}, queued > 0); err != nil {
			return err
		}
	}
	switch h.mode {
	case "":
		return nil
	case workbridgev1.WorkspaceNone:
		if _, err := tx.ExecContext(ctx, upsertFolderSQL, workID, "", workbridgev1.WorkspaceNone); err != nil {
			return fmt.Errorf("store folder of work %q: %w", workID, err)
		}
		return nil
	}
	if h.validateSelection != nil {
		var chosenPath, chosenMode, container string
		err := tx.QueryRowContext(ctx, selectFolderSQL, workID).Scan(&chosenPath, &chosenMode, &container)
		found := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read selected folder of work %q: %w", workID, err)
		}
		if err := h.validateSelection(chosenPath, chosenMode, found); err != nil {
			return err
		}
	}
	others, err := queryAll(ctx, tx, selectOtherFoldersSQL, func(rows *sql.Rows) (string, error) {
		var p string
		err := rows.Scan(&p)
		return p, err
	}, workID)
	if err != nil {
		return err
	}
	path, err := h.check(others)
	if err != nil {
		return err
	}
	if path == "" {
		return fmt.Errorf("worksqlite: folder mode %q needs a path", h.mode)
	}
	if _, err := tx.ExecContext(ctx, upsertFolderSQL, workID, path, h.mode); err != nil {
		return fmt.Errorf("store folder of work %q: %w", workID, err)
	}
	return nil
}

// registerRequestKind is the outbox kind of the request that registers a work with the executor; it is the kind
// package workruntime writes beside the domain kinds.
const registerRequestKind = "register"
