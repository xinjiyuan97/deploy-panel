package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Conversation mirrors the shape @agent-chat/core's ConversationSidebar wants.
type Conversation struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	AgentID   string    `json:"agentId"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// StoredMessage carries parts as raw JSON so the panel never has to model the
// full MessagePart union server-side; it round-trips whatever the UI produced.
type StoredMessage struct {
	ID        int64           `json:"-"`
	Role      string          `json:"role"`
	Parts     json.RawMessage `json:"parts"`
	CreatedAt time.Time       `json:"createdAt"`
}

func (s *Store) CreateConversation(ctx context.Context, id, title, agentID string) (*Conversation, error) {
	ts := now()
	if agentID == "" {
		agentID = "ops"
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agent_conversations(id, title, agent_id, created_at, updated_at) VALUES(?,?,?,?,?)`,
		id, title, agentID, ts, ts)
	if err != nil {
		return nil, err
	}
	return &Conversation{ID: id, Title: title, AgentID: agentID, CreatedAt: parseTime(ts), UpdatedAt: parseTime(ts)}, nil
}

func (s *Store) TouchConversation(ctx context.Context, id, title string) error {
	if title != "" {
		_, err := s.db.ExecContext(ctx,
			`UPDATE agent_conversations SET updated_at = ?, title = CASE WHEN title = '' THEN ? ELSE title END WHERE id = ?`,
			now(), title, id)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE agent_conversations SET updated_at = ? WHERE id = ?`, now(), id)
	return err
}

func (s *Store) RenameConversation(ctx context.Context, id, title string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE agent_conversations SET title = ?, updated_at = ? WHERE id = ?`, title, now(), id)
	return err
}

func (s *Store) ListConversations(ctx context.Context, limit int) ([]Conversation, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, title, agent_id, created_at, updated_at FROM agent_conversations ORDER BY updated_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Conversation{}
	for rows.Next() {
		var c Conversation
		var created, updated string
		if err := rows.Scan(&c.ID, &c.Title, &c.AgentID, &created, &updated); err != nil {
			return nil, err
		}
		c.CreatedAt = parseTime(created)
		c.UpdatedAt = parseTime(updated)
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) ConversationByID(ctx context.Context, id string) (*Conversation, error) {
	var c Conversation
	var created, updated string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, title, agent_id, created_at, updated_at FROM agent_conversations WHERE id = ?`, id).
		Scan(&c.ID, &c.Title, &c.AgentID, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.CreatedAt = parseTime(created)
	c.UpdatedAt = parseTime(updated)
	return &c, nil
}

func (s *Store) DeleteConversation(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM agent_conversations WHERE id = ?`, id)
	return err
}

func (s *Store) AppendMessage(ctx context.Context, convID, role string, parts json.RawMessage) error {
	if len(parts) == 0 {
		parts = json.RawMessage(`[]`)
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO agent_messages(conversation_id, role, parts, created_at) VALUES(?,?,?,?)`,
		convID, role, string(parts), now())
	return err
}

func (s *Store) ListMessages(ctx context.Context, convID string) ([]StoredMessage, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, role, parts, created_at FROM agent_messages WHERE conversation_id = ? ORDER BY id`, convID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []StoredMessage{}
	for rows.Next() {
		var m StoredMessage
		var parts, created string
		if err := rows.Scan(&m.ID, &m.Role, &parts, &created); err != nil {
			return nil, err
		}
		m.Parts = json.RawMessage(parts)
		m.CreatedAt = parseTime(created)
		out = append(out, m)
	}
	return out, rows.Err()
}
