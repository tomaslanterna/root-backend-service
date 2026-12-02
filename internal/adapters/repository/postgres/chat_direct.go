package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"root-backend-service/internal/core/domain"
)

// CreateDirectChat crea el chat DIRECT entre dos personas con sus dos participantes, en una sola transacción, o
// devuelve el id del que ya existe. Un advisory lock por par serializa los pedidos simultáneos (doble tap en
// "Enviar mensaje"), que antes creaban dos chats; y si falla un insert no queda un chat con un solo participante.
func (r *chatRepository) CreateDirectChat(ctx context.Context, chat *domain.Chat, userA, userB string) (string, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin direct chat: %w", err)
	}
	defer tx.Rollback()

	low, high := userA, userB
	if high < low {
		low, high = high, low
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('direct_chat:' || $1 || ':' || $2))`, low, high); err != nil {
		return "", fmt.Errorf("locking direct chat: %w", err)
	}

	var existing string
	err = tx.QueryRowContext(ctx, `
		SELECT c.id FROM chats c
		JOIN chat_participants cp1 ON c.id = cp1.chat_id
		JOIN chat_participants cp2 ON c.id = cp2.chat_id
		WHERE c.type = 'DIRECT' AND cp1.user_id = $1 AND cp2.user_id = $2
		LIMIT 1`, userA, userB).Scan(&existing)
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("finding direct chat: %w", err)
	}

	var targetExists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM users WHERE id = $1 AND deleted_at IS NULL)`, userB).Scan(&targetExists); err != nil {
		return "", fmt.Errorf("checking direct chat target: %w", err)
	}
	if !targetExists {
		return "", domain.ErrUserNotFound
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO chats (id, type, last_message, created_at, updated_at) VALUES ($1, $2, $3, $4, $5)`,
		chat.ID, chat.Type, chat.LastMessage, chat.CreatedAt, chat.UpdatedAt); err != nil {
		return "", fmt.Errorf("creating direct chat: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO chat_participants (chat_id, user_id, joined_at) VALUES ($1, $2, $4), ($1, $3, $4) ON CONFLICT DO NOTHING`,
		chat.ID, userA, userB, chat.CreatedAt); err != nil {
		return "", fmt.Errorf("adding direct chat participants: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("committing direct chat: %w", err)
	}
	return chat.ID, nil
}
