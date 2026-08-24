package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

type UserTOTP struct {
	UserID      int64      `json:"user_id"`
	Secret      string     `json:"-"`
	Enabled     bool       `json:"enabled"`
	ConfirmedAt *time.Time `json:"confirmed_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

func (s *Store) UserTOTP(ctx context.Context, userID int64) (*UserTOTP, error) {
	var row UserTOTP
	var enabled int
	var confirmed sql.NullString
	var updated string
	err := s.db.QueryRowContext(ctx,
		`SELECT user_id, secret, enabled, confirmed_at, updated_at FROM user_totp WHERE user_id = ?`,
		userID).Scan(&row.UserID, &row.Secret, &enabled, &confirmed, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	row.Enabled = enabled == 1
	row.ConfirmedAt = nullTime(confirmed)
	row.UpdatedAt = parseTime(updated)
	return &row, nil
}

func (s *Store) SavePendingTOTP(ctx context.Context, userID int64, secret string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO user_totp(user_id, secret, enabled, confirmed_at, updated_at)
		 VALUES(?, ?, 0, NULL, ?)
		 ON CONFLICT(user_id) DO UPDATE SET
		   secret = excluded.secret, enabled = 0, confirmed_at = NULL, updated_at = excluded.updated_at`,
		userID, secret, now())
	return err
}

func (s *Store) EnableTOTP(ctx context.Context, userID int64) error {
	stamp := now()
	res, err := s.db.ExecContext(ctx,
		`UPDATE user_totp SET enabled = 1, confirmed_at = ?, updated_at = ? WHERE user_id = ?`,
		stamp, stamp, userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) DeleteTOTP(ctx context.Context, userID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM user_totp WHERE user_id = ?`, userID)
	return err
}
