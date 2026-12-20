package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// "No me interesa" (migración 00018, tabla event_dismissals). Ver domain/event_dismissal.go.
type eventDismissalRepository struct {
	db *sql.DB
}

func NewEventDismissalRepository(db *sql.DB) ports.EventDismissalRepository {
	return &eventDismissalRepository{db: db}
}

func (r *eventDismissalRepository) Dismiss(ctx context.Context, userID, eventID, source string) error {
	// Solo eventos que existen y no son de prueba (los de prueba no salen en la home).
	result, err := r.db.ExecContext(ctx, `
		INSERT INTO event_dismissals (user_id, event_id, source)
		SELECT $1, e.id, $3 FROM events e WHERE e.id = $2 AND `+eventNotTestSQL+`
		ON CONFLICT (user_id, event_id) DO UPDATE SET source = EXCLUDED.source, created_at = NOW()`,
		userID, eventID, source)
	if err != nil {
		return fmt.Errorf("saving event dismissal: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("saving event dismissal: %w", err)
	}
	if affected == 0 {
		return domain.ErrDismissEventNotFound
	}
	return nil
}

func (r *eventDismissalRepository) Undo(ctx context.Context, userID, eventID string) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM event_dismissals WHERE user_id = $1 AND event_id = $2`, userID, eventID); err != nil {
		return fmt.Errorf("deleting event dismissal: %w", err)
	}
	return nil
}

func (r *eventDismissalRepository) ListUpcoming(ctx context.Context, userID string, limit int) ([]string, error) {
	// Misma regla de "todavía no terminó" que el listado (buildEventWhere).
	rows, err := r.db.QueryContext(ctx, `
		SELECT e.id
		FROM event_dismissals d
		JOIN events e ON e.id = d.event_id
		WHERE d.user_id = $1
		  AND COALESCE(e.end_date AT TIME ZONE 'UTC', e.date + `+eventDefaultEndSQL+`) >= (NOW() AT TIME ZONE 'America/Montevideo')
		ORDER BY d.created_at DESC
		LIMIT $2`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("listing event dismissals: %w", err)
	}
	defer rows.Close()
	ids := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scanning event dismissal: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing event dismissals: %w", err)
	}
	return ids, nil
}

func (r *eventDismissalRepository) Signals(ctx context.Context, userID string) (domain.DismissalSignals, error) {
	since := time.Now().Add(-domain.EventDismissalSignalWindow)
	rows, err := r.db.QueryContext(ctx, `
		SELECT d.event_id, COALESCE(e.genre, '')
		FROM event_dismissals d
		JOIN events e ON e.id = d.event_id
		WHERE d.user_id = $1 AND d.created_at >= $2
		ORDER BY d.created_at DESC
		LIMIT $3`, userID, since, domain.MaxDismissalSignals)
	if err != nil {
		return domain.DismissalSignals{}, fmt.Errorf("reading dismissal signals: %w", err)
	}
	defer rows.Close()
	var ids, genres []string
	for rows.Next() {
		var id, genre string
		if err := rows.Scan(&id, &genre); err != nil {
			return domain.DismissalSignals{}, fmt.Errorf("scanning dismissal signal: %w", err)
		}
		ids = append(ids, id)
		genres = append(genres, genre)
	}
	if err := rows.Err(); err != nil {
		return domain.DismissalSignals{}, fmt.Errorf("reading dismissal signals: %w", err)
	}
	return domain.NewDismissalSignals(ids, genres), nil
}
