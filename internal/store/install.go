package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type InstallJob struct {
	ID          int64      `json:"id"`
	PackageID   string     `json:"package_id"`
	PackageName string     `json:"package_name"`
	Command     string     `json:"command"`
	Status      string     `json:"status"`
	Output      string     `json:"output"`
	ExitCode    *int       `json:"exit_code"`
	Actor       string     `json:"actor"`
	StartedAt   *time.Time `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

func (s *Store) CreateInstallJob(ctx context.Context, packageID, packageName, command, actor string) (*InstallJob, error) {
	created := now()
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO install_jobs(package_id, package_name, command, status, actor, created_at)
		 VALUES(?, ?, ?, 'pending', ?, ?)`, packageID, packageName, command, actor, created)
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	return s.InstallJobByID(ctx, id)
}

func scanInstallJob(row interface{ Scan(...any) error }) (*InstallJob, error) {
	var job InstallJob
	var exitCode sql.NullInt64
	var started, finished sql.NullString
	var created string
	if err := row.Scan(&job.ID, &job.PackageID, &job.PackageName, &job.Command,
		&job.Status, &job.Output, &exitCode, &job.Actor, &started, &finished, &created); err != nil {
		return nil, err
	}
	if exitCode.Valid {
		v := int(exitCode.Int64)
		job.ExitCode = &v
	}
	job.StartedAt = nullTime(started)
	job.FinishedAt = nullTime(finished)
	job.CreatedAt = parseTime(created)
	return &job, nil
}

const installJobColumns = `id, package_id, package_name, command, status, output, exit_code,
 actor, started_at, finished_at, created_at`

func (s *Store) InstallJobByID(ctx context.Context, id int64) (*InstallJob, error) {
	job, err := scanInstallJob(s.db.QueryRowContext(ctx,
		`SELECT `+installJobColumns+` FROM install_jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return job, err
}

func (s *Store) ListInstallJobs(ctx context.Context, limit int) ([]InstallJob, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+installJobColumns+` FROM install_jobs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []InstallJob{}
	for rows.Next() {
		job, err := scanInstallJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *job)
	}
	return out, rows.Err()
}

func (s *Store) StartInstallJob(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE install_jobs SET status = 'running', started_at = ? WHERE id = ?`, now(), id)
	return err
}

func (s *Store) FinishInstallJob(ctx context.Context, id int64, status, output string, exitCode int) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE install_jobs SET status = ?, output = ?, exit_code = ?, finished_at = ? WHERE id = ?`,
		status, truncate(output, 256<<10), exitCode, now(), id)
	return err
}

func (s *Store) RecoverInstallJobs(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE install_jobs SET status = 'failed', output = CASE
		   WHEN output = '' THEN 'Panel 在安装任务完成前重启，任务状态已恢复为失败。'
		   ELSE output || char(10) || 'Panel 在安装任务完成前重启，任务状态已恢复为失败。' END,
		 exit_code = -1, finished_at = ? WHERE status IN ('pending', 'running')`, now())
	return err
}
