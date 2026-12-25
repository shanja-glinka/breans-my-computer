package worksqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	"github.com/shanja-glinka/agent-threads/services/main/pkg/threadcore/work"
)

const (
	readProjectSQL = `SELECT ledger FROM work_projects WHERE work_id = ?`
	saveProjectSQL = `INSERT INTO work_projects(work_id,ledger) VALUES (?,?) ON CONFLICT(work_id) DO UPDATE SET ledger=excluded.ledger`
)

func readProject(ctx context.Context, q querier, id string) (*work.Project, error) {
	var body string
	err := q.QueryRowContext(ctx, readProjectSQL, id).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read project: %w", err)
	}
	var p work.Project
	if err = json.Unmarshal([]byte(body), &p); err != nil {
		return nil, fmt.Errorf("decode project: %w", err)
	}
	if err = p.Validate(); err != nil {
		return nil, fmt.Errorf("invalid project: %w", err)
	}
	return &p, nil
}

func syncProject(ctx context.Context, tx *sql.Tx, id string, prev, next *work.Project) error {
	if prev == next || reflect.DeepEqual(prev, next) {
		return nil
	}
	if next == nil {
		return errors.New("a project ledger cannot be removed by a transition")
	}
	if err := next.Validate(); err != nil {
		return fmt.Errorf("save project: %w", err)
	}
	data, err := json.Marshal(next)
	if err != nil {
		return fmt.Errorf("encode project: %w", err)
	}
	if _, err = tx.ExecContext(ctx, saveProjectSQL, id, string(data)); err != nil {
		return fmt.Errorf("save project: %w", err)
	}
	return nil
}
