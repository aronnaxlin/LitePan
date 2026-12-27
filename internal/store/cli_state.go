package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// CLIJournal records an executed CLI plan and its apply report for audit and undo.
type CLIJournal struct {
	ID         string `json:"id"`
	AccountID  int64  `json:"account_id"`
	Title      string `json:"title,omitempty"`
	PlanJSON   string `json:"plan_json"`
	ReportJSON string `json:"report_json"`
	CreatedAt  string `json:"created_at"`
}

// CLIPublishJob tracks a foreground or detached publish/pipeline job.
type CLIPublishJob struct {
	ID         string `json:"id"`
	AccountID  int64  `json:"account_id"`
	Mode       string `json:"mode"`
	Status     string `json:"status"` // running | done | failed
	ResultJSON string `json:"result_json"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

// CLIKVEntry stores CLI-owned settings (library bindings, source configs, subscriptions)
// isolated in cli_* tables without modifying upstream LitePan tables.
type CLIKVEntry struct {
	Key       string `json:"key"`
	Value     string `json:"value"`
	UpdatedAt string `json:"updated_at"`
}

type CLIState struct {
	db *DB
}

func NewCLIState(db *DB) *CLIState {
	if db == nil {
		return nil
	}
	return &CLIState{db: db}
}

func (s *CLIState) SaveJournal(ctx context.Context, j CLIJournal) error {
	if s == nil || s.db == nil {
		return nil
	}
	if strings.TrimSpace(j.CreatedAt) == "" {
		j.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.write.ExecContext(ctx,
		`INSERT INTO cli_journals(id, account_id, title, plan_json, report_json, created_at)
		 VALUES(?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET title=excluded.title, plan_json=excluded.plan_json, report_json=excluded.report_json`,
		j.ID, j.AccountID, j.Title, j.PlanJSON, j.ReportJSON, j.CreatedAt)
	return err
}

func (s *CLIState) GetJournal(ctx context.Context, id string) (*CLIJournal, error) {
	if s == nil || s.db == nil {
		return nil, sql.ErrNoRows
	}
	var j CLIJournal
	err := s.db.read.QueryRowContext(ctx,
		`SELECT id, account_id, title, plan_json, report_json, created_at FROM cli_journals WHERE id=?`, id).
		Scan(&j.ID, &j.AccountID, &j.Title, &j.PlanJSON, &j.ReportJSON, &j.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func (s *CLIState) ListJournals(ctx context.Context, accountID int64, limit int) ([]CLIJournal, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	var (
		rows *sql.Rows
		err  error
	)
	if accountID > 0 {
		rows, err = s.db.read.QueryContext(ctx,
			`SELECT id, account_id, title, plan_json, report_json, created_at
			 FROM cli_journals WHERE account_id=? ORDER BY created_at DESC, id DESC LIMIT ?`, accountID, limit)
	} else {
		rows, err = s.db.read.QueryContext(ctx,
			`SELECT id, account_id, title, plan_json, report_json, created_at
			 FROM cli_journals ORDER BY created_at DESC, id DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CLIJournal, 0)
	for rows.Next() {
		var j CLIJournal
		if err := rows.Scan(&j.ID, &j.AccountID, &j.Title, &j.PlanJSON, &j.ReportJSON, &j.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *CLIState) UpsertPublishJob(ctx context.Context, job CLIPublishJob) error {
	if s == nil || s.db == nil {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if strings.TrimSpace(job.CreatedAt) == "" {
		job.CreatedAt = now
	}
	if strings.TrimSpace(job.UpdatedAt) == "" {
		job.UpdatedAt = now
	}
	_, err := s.db.write.ExecContext(ctx,
		`INSERT INTO cli_publish_jobs(id, account_id, mode, status, result_json, created_at, updated_at)
		 VALUES(?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET status=excluded.status, result_json=excluded.result_json, updated_at=excluded.updated_at`,
		job.ID, job.AccountID, job.Mode, job.Status, job.ResultJSON, job.CreatedAt, job.UpdatedAt)
	return err
}

func (s *CLIState) GetPublishJob(ctx context.Context, id string) (*CLIPublishJob, error) {
	if s == nil || s.db == nil {
		return nil, sql.ErrNoRows
	}
	var j CLIPublishJob
	err := s.db.read.QueryRowContext(ctx,
		`SELECT id, account_id, mode, status, result_json, created_at, updated_at FROM cli_publish_jobs WHERE id=?`, id).
		Scan(&j.ID, &j.AccountID, &j.Mode, &j.Status, &j.ResultJSON, &j.CreatedAt, &j.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &j, nil
}

func (s *CLIState) ListPublishJobs(ctx context.Context, limit int) ([]CLIPublishJob, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.read.QueryContext(ctx,
		`SELECT id, account_id, mode, status, result_json, created_at, updated_at
		 FROM cli_publish_jobs ORDER BY updated_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CLIPublishJob, 0)
	for rows.Next() {
		var j CLIPublishJob
		if err := rows.Scan(&j.ID, &j.AccountID, &j.Mode, &j.Status, &j.ResultJSON, &j.CreatedAt, &j.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (s *CLIState) GetKV(ctx context.Context, key string) (string, bool, error) {
	if s == nil || s.db == nil {
		return "", false, nil
	}
	var val string
	err := s.db.read.QueryRowContext(ctx, `SELECT value FROM cli_kv WHERE key=?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, true, nil
}

func (s *CLIState) SetKV(ctx context.Context, key, value string) error {
	if s == nil || s.db == nil {
		return nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.write.ExecContext(ctx,
		`INSERT INTO cli_kv(key, value, updated_at) VALUES(?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
		key, value, now)
	return err
}

func (s *CLIState) DeleteKV(ctx context.Context, key string) error {
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.db.write.ExecContext(ctx, `DELETE FROM cli_kv WHERE key=?`, key)
	return err
}

func (s *CLIState) ListKVPrefix(ctx context.Context, prefix string) ([]CLIKVEntry, error) {
	if s == nil || s.db == nil {
		return nil, nil
	}
	rows, err := s.db.read.QueryContext(ctx,
		`SELECT key, value, updated_at FROM cli_kv WHERE key LIKE ? ORDER BY key ASC`, prefix+"%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]CLIKVEntry, 0)
	for rows.Next() {
		var e CLIKVEntry
		if err := rows.Scan(&e.Key, &e.Value, &e.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
