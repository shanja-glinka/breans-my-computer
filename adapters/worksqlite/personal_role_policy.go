package worksqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/shanja-glinka/agent-threads/services/main/mycomputer/ports/workstate"
)

// PersonalRolePolicy reads the owner's existing D-137 decision from work.db without opening the
// Work runtime, taking its lock, or applying migrations. A missing database or decision retains
// D-137's default-allowed behavior; every read or schema error is returned so the caller can fail closed.
type PersonalRolePolicy struct {
	workDir string
}

// NewPersonalRolePolicy returns a read-only adapter for the Work database in workDir.
func NewPersonalRolePolicy(workDir string) *PersonalRolePolicy {
	return &PersonalRolePolicy{workDir: workDir}
}

// ToolDecision returns the current decision for exactly ownerID and fingerprint.
func (p *PersonalRolePolicy) ToolDecision(ctx context.Context, ownerID, fingerprint string) (decision string, err error) {
	if p == nil || p.workDir == "" || ownerID == "" || fingerprint == "" {
		return "", errors.New("worksqlite: personal role decision identity is incomplete")
	}
	root, err := filepath.Abs(p.workDir)
	if err != nil {
		return "", fmt.Errorf("resolve work data directory: %w", err)
	}
	dirInfo, err := os.Lstat(root)
	if errors.Is(err, os.ErrNotExist) {
		return workstate.ToolAllowed, nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect work data directory: %w", err)
	}
	if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || dirInfo.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("worksqlite: personal role policy directory is not private")
	}

	dbPath := filepath.Join(root, dbFileName)
	info, err := os.Lstat(dbPath)
	if errors.Is(err, os.ErrNotExist) {
		return workstate.ToolAllowed, nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect work database file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("worksqlite: personal role policy database is not a private regular file")
	}

	query := url.Values{}
	query.Set("mode", "ro")
	query.Add("_pragma", "busy_timeout(5000)")
	db, err := sql.Open(driverName, (&url.URL{Scheme: "file", Path: dbPath, RawQuery: query.Encode()}).String())
	if err != nil {
		return "", fmt.Errorf("open work database read-only: %w", err)
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		return "", fmt.Errorf("read work database: %w", err)
	}

	var stored string
	err = db.QueryRowContext(ctx, `SELECT decision FROM role_tool_allowances WHERE owner_id = ? AND tool_digest = ?`, ownerID, fingerprint).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return workstate.ToolAllowed, nil
	}
	if err != nil {
		return "", fmt.Errorf("read personal role tool decision: %w", err)
	}
	if stored == workstate.ToolAllowed {
		return workstate.ToolAllowed, nil
	}
	return workstate.ToolRefused, nil
}

// PersonalRoleToolAllowed adapts the D-137 decision to the hostworker policy port.
func (p *PersonalRolePolicy) PersonalRoleToolAllowed(ctx context.Context, ownerID, fingerprint string) (bool, error) {
	decision, err := p.ToolDecision(ctx, ownerID, fingerprint)
	if err != nil {
		return false, err
	}
	return decision == workstate.ToolAllowed, nil
}
