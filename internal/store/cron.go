package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type CronJob struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Schedule   string    `json:"schedule"`
	Command    string    `json:"command"`
	Workdir    string    `json:"workdir"`
	Env        string    `json:"env"`
	TimeoutSec int       `json:"timeout_sec"`
	Enabled    bool      `json:"enabled"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`

	// Derived, not stored.
	NextRun *time.Time `json:"next_run,omitempty"`
	LastRun *CronRun   `json:"last_run,omitempty"`
}

type CronRun struct {
	ID         int64      `json:"id"`
	JobID      int64      `json:"job_id"`
	Status     string     `json:"status"`
	ExitCode   int        `json:"exit_code"`
	Output     string     `json:"output"`
	Trigger    string     `json:"trigger"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

const cronColumns = `id, name, schedule, command, workdir, env, timeout_sec, enabled, created_at, updated_at`

func scanCronJob(row interface{ Scan(...any) error }) (*CronJob, error) {
	var j CronJob
	var enabled int
	var created, updated string
	if err := row.Scan(&j.ID, &j.Name, &j.Schedule, &j.Command, &j.Workdir, &j.Env,
		&j.TimeoutSec, &enabled, &created, &updated); err != nil {
		return nil, err
	}
	j.Enabled = enabled == 1
	j.CreatedAt = parseTime(created)
	j.UpdatedAt = parseTime(updated)
	return &j, nil
}

func (s *Store) CreateCronJob(ctx context.Context, j *CronJob) (*CronJob, error) {
	ts := now()
	enabled := 0
	if j.Enabled {
		enabled = 1
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO cron_jobs(name, schedule, command, workdir, env, timeout_sec, enabled, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?)`,
		j.Name, j.Schedule, j.Command, j.Workdir, j.Env, j.TimeoutSec, enabled, ts, ts)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.CronJobByID(ctx, id)
}

func (s *Store) UpdateCronJob(ctx context.Context, j *CronJob) error {
	enabled := 0
	if j.Enabled {
		enabled = 1
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE cron_jobs SET name=?, schedule=?, command=?, workdir=?, env=?, timeout_sec=?, enabled=?, updated_at=?
		 WHERE id=?`,
		j.Name, j.Schedule, j.Command, j.Workdir, j.Env, j.TimeoutSec, enabled, now(), j.ID)
	return err
}

func (s *Store) CronJobByID(ctx context.Context, id int64) (*CronJob, error) {
	j, err := scanCronJob(s.db.QueryRowContext(ctx, `SELECT `+cronColumns+` FROM cron_jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return j, err
}

func (s *Store) ListCronJobs(ctx context.Context) ([]CronJob, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+cronColumns+` FROM cron_jobs ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []CronJob{}
	for rows.Next() {
		j, err := scanCronJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range out {
		last, err := s.LastCronRun(ctx, out[i].ID)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		out[i].LastRun = last
	}
	return out, nil
}

func (s *Store) DeleteCronJob(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM cron_jobs WHERE id = ?`, id)
	return err
}

// ---------------------------------------------------------------- runs

func (s *Store) StartCronRun(ctx context.Context, jobID int64, trigger string) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO cron_runs(job_id, status, trigger, started_at) VALUES(?, 'running', ?, ?)`,
		jobID, trigger, now())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) FinishCronRun(ctx context.Context, runID int64, status string, exitCode int, output string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE cron_runs SET status=?, exit_code=?, output=?, finished_at=? WHERE id=?`,
		status, exitCode, truncate(output, 64000), now(), runID)
	return err
}

const cronRunColumns = `id, job_id, status, exit_code, output, trigger, started_at, finished_at`

func scanCronRun(row interface{ Scan(...any) error }) (*CronRun, error) {
	var r CronRun
	var started string
	var finished sql.NullString
	if err := row.Scan(&r.ID, &r.JobID, &r.Status, &r.ExitCode, &r.Output, &r.Trigger, &started, &finished); err != nil {
		return nil, err
	}
	r.StartedAt = parseTime(started)
	r.FinishedAt = nullTime(finished)
	return &r, nil
}

func (s *Store) LastCronRun(ctx context.Context, jobID int64) (*CronRun, error) {
	r, err := scanCronRun(s.db.QueryRowContext(ctx,
		`SELECT `+cronRunColumns+` FROM cron_runs WHERE job_id = ? ORDER BY id DESC LIMIT 1`, jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return r, err
}

func (s *Store) ListCronRuns(ctx context.Context, jobID int64, limit int) ([]CronRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+cronRunColumns+` FROM cron_runs WHERE job_id = ? ORDER BY id DESC LIMIT ?`, jobID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []CronRun{}
	for rows.Next() {
		r, err := scanCronRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// TrimCronRuns keeps the newest `keep` runs per job. Called after each run so
// the output column cannot grow without bound.
func (s *Store) TrimCronRuns(ctx context.Context, jobID int64, keep int) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM cron_runs WHERE job_id = ? AND id NOT IN (
			SELECT id FROM cron_runs WHERE job_id = ? ORDER BY id DESC LIMIT ?
		 )`, jobID, jobID, keep)
	return err
}

// MarkStaleRunsFailed flips any run still marked "running" at startup — the
// process that owned it is gone, so it will never finish.
func (s *Store) MarkStaleRunsFailed(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE cron_runs SET status='failed', output = output || char(10) || '[panel restarted; run result unknown]',
		 finished_at = ? WHERE status = 'running'`, now())
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`UPDATE deployments SET status='failed', log = log || char(10) || '[panel restarted; deployment result unknown]',
		 finished_at = ? WHERE status = 'running'`, now())
	return err
}
