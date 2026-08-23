package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type NginxBackup struct {
	ID        int64     `json:"id"`
	Path      string    `json:"path"`
	Content   string    `json:"content,omitempty"`
	Actor     string    `json:"actor"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"created_at"`
	Size      int       `json:"size"`
}

// SaveNginxBackup snapshots a config file before it is overwritten. Content is
// kept in the database rather than as sibling .bak files: those get picked up by
// `include conf.d/*` globs and silently double every server block.
func (s *Store) SaveNginxBackup(ctx context.Context, path, content, actor, note string) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO nginx_backups(path, content, actor, note, created_at) VALUES(?,?,?,?,?)`,
		path, content, actor, note, now())
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	// Bound the history per file.
	_, _ = s.db.ExecContext(ctx,
		`DELETE FROM nginx_backups WHERE path = ? AND id NOT IN (
			SELECT id FROM nginx_backups WHERE path = ? ORDER BY id DESC LIMIT 50)`, path, path)
	return id, nil
}

func (s *Store) ListNginxBackups(ctx context.Context, path string, limit int) ([]NginxBackup, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	var (
		rows *sql.Rows
		err  error
	)
	if path == "" {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, path, actor, note, created_at, LENGTH(content) FROM nginx_backups ORDER BY id DESC LIMIT ?`, limit)
	} else {
		rows, err = s.db.QueryContext(ctx,
			`SELECT id, path, actor, note, created_at, LENGTH(content) FROM nginx_backups WHERE path = ? ORDER BY id DESC LIMIT ?`, path, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []NginxBackup{}
	for rows.Next() {
		var b NginxBackup
		var created string
		if err := rows.Scan(&b.ID, &b.Path, &b.Actor, &b.Note, &created, &b.Size); err != nil {
			return nil, err
		}
		b.CreatedAt = parseTime(created)
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) NginxBackupByID(ctx context.Context, id int64) (*NginxBackup, error) {
	var b NginxBackup
	var created string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, path, content, actor, note, created_at FROM nginx_backups WHERE id = ?`, id).
		Scan(&b.ID, &b.Path, &b.Content, &b.Actor, &b.Note, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	b.CreatedAt = parseTime(created)
	b.Size = len(b.Content)
	return &b, nil
}
