package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Clics al link de entradas. Ver domain/ticket_click.go y la migración 00023.
type ticketClickRepository struct{ db *sql.DB }

func NewTicketClickRepository(db *sql.DB) ports.TicketClickRepository {
	return &ticketClickRepository{db: db}
}

func (r *ticketClickRepository) FindRRPP(ctx context.Context, aliasOrID string) (string, error) {
	var id string
	// Primero por id: un alias con forma de UUID de otra cuenta no se queda con sus clics.
	err := r.db.QueryRowContext(ctx, `
		SELECT id::text FROM users
		WHERE (id = $2::uuid OR LOWER(username) = LOWER($1)) AND deleted_at IS NULL AND suspended_at IS NULL
		  AND UPPER(TRIM(role)) IN ('RRPP', 'ADMIN')
		ORDER BY (id = $2::uuid) DESC NULLS LAST
		LIMIT 1`, aliasOrID, uuidArg(aliasOrID)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("finding ticket click rrpp: %w", err)
	}
	return id, nil
}

func (r *ticketClickRepository) TicketURLs(ctx context.Context, eventIdentifier, rrppID string) (string, string, string, error) {
	clause, eventArg := eventLookupClause("e", "$1", eventIdentifier)
	var eventID, eventURL, rrppURL string
	// El link propio vale solo con el rol RRPP, igual que en el detalle del evento (event_rrpp_repository.go).
	err := r.db.QueryRowContext(ctx, `
		SELECT e.id::text, COALESCE(e.ticket_url, ''), COALESCE((
			SELECT er.ticket_url FROM event_rrpps er
			JOIN users u ON u.id = er.user_id AND UPPER(TRIM(u.role)) = 'RRPP'
			WHERE er.event_id = e.id AND er.user_id = $2::uuid), '')
		FROM events e WHERE `+clause+` AND NOT COALESCE(e.test_only, false)`, eventArg, uuidArg(rrppID)).Scan(&eventID, &eventURL, &rrppURL)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", domain.ErrEventNotFound
	}
	if err != nil {
		return "", "", "", fmt.Errorf("loading ticket urls: %w", err)
	}
	return eventID, eventURL, rrppURL, nil
}

func (r *ticketClickRepository) Record(ctx context.Context, eventID, rrppID string) error {
	if _, err := r.db.ExecContext(ctx, `INSERT INTO event_ticket_clicks (event_id, rrpp_id) VALUES ($1::uuid, $2::uuid)`,
		uuidArg(eventID), uuidArg(rrppID)); err != nil {
		return fmt.Errorf("recording ticket click: %w", err)
	}
	return nil
}
