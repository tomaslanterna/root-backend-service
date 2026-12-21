package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/lib/pq"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// EventRRPPRepository guarda los RRPPs oficiales de cada evento en la tabla de relación event_rrpps.
type EventRRPPRepository struct {
	db *sql.DB
}

func NewEventRRPPRepository(db *sql.DB) *EventRRPPRepository {
	return &EventRRPPRepository{db: db}
}

var _ ports.EventRRPPRepository = (*EventRRPPRepository)(nil)

// eventRRPPSchema solo crea objetos nuevos (IF NOT EXISTS): no altera events ni users.
var eventRRPPSchema = []string{
	`CREATE TABLE IF NOT EXISTS event_rrpps (
		event_id   UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
		user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
		position   SMALLINT NOT NULL DEFAULT 0 CHECK (position >= 0),
		created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
		ticket_url TEXT CONSTRAINT event_rrpps_ticket_url_check
			CHECK (ticket_url IS NULL OR (ticket_url LIKE 'https://%' AND char_length(ticket_url) <= 2048)),
		PRIMARY KEY (event_id, user_id)
	)`,
	// La PK cubre las búsquedas por evento; este índice cubre el FK a users (borrado en cascada).
	`CREATE INDEX IF NOT EXISTS event_rrpps_user_idx ON event_rrpps (user_id)`,
}

// InitSchema lo usan los tests de integración; en el arranque la tabla la crean
// migrations/sql/00002_event_rrpps.sql y 00019_link_de_entradas_por_rrpp.sql (ticket_url). Si cambia una, cambiar la otra.
func (r *EventRRPPRepository) InitSchema(ctx context.Context) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning event rrpps schema migration: %w", err)
	}
	defer tx.Rollback()
	for _, stmt := range eventRRPPSchema {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("executing event rrpps statement %q: %w", strings.Join(strings.Fields(stmt), " "), err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing event rrpps schema migration: %w", err)
	}
	return nil
}

// ListForEvent trae solo datos públicos del perfil. Si a alguien le quitan el rol RRPP deja de aparecer
// aunque la fila siga en event_rrpps.
func (r *EventRRPPRepository) ListForEvent(ctx context.Context, eventID string) ([]domain.EventRRPP, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT u.id::text, COALESCE(u.name, ''), COALESCE(u.username, ''), NULLIF(u.avatar_url, ''), er.position,
		       NULLIF(er.ticket_url, '')
		FROM event_rrpps er
		JOIN users u ON u.id = er.user_id
		WHERE er.event_id = $1 AND UPPER(COALESCE(u.role, '')) = 'RRPP'
		ORDER BY er.position ASC, LOWER(COALESCE(u.name, '')) ASC, u.id ASC`, eventID)
	if err != nil {
		return nil, fmt.Errorf("querying event rrpps: %w", err)
	}
	defer rows.Close()

	rrpps := make([]domain.EventRRPP, 0)
	for rows.Next() {
		var item domain.EventRRPP
		var avatar, ticketURL sql.NullString
		if err := rows.Scan(&item.UserID, &item.Name, &item.Username, &avatar, &item.Position, &ticketURL); err != nil {
			return nil, fmt.Errorf("scanning event rrpp: %w", err)
		}
		if avatar.Valid {
			item.AvatarURL = &avatar.String
		}
		if ticketURL.Valid {
			item.TicketURL = &ticketURL.String
		}
		rrpps = append(rrpps, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading event rrpps: %w", err)
	}
	return rrpps, nil
}

// Assign valida evento y rol dentro de la misma transacción (FOR KEY SHARE evita que se borren mientras tanto)
// y hace upsert de la posición.
func (r *EventRRPPRepository) Assign(ctx context.Context, eventID, userID string, position int) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning rrpp assignment: %w", err)
	}
	defer tx.Rollback()

	var found string
	if err := tx.QueryRowContext(ctx, `SELECT id::text FROM events WHERE id = $1 FOR KEY SHARE`, eventID).Scan(&found); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrEventNotFound
		}
		return fmt.Errorf("checking rrpp event: %w", err)
	}
	var role sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT role FROM users WHERE id = $1 FOR KEY SHARE`, userID).Scan(&role); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrUserNotFound
		}
		return fmt.Errorf("checking rrpp user: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(role.String), domain.RoleRRPP) {
		return domain.ErrNotRRPP
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO event_rrpps (event_id, user_id, position) VALUES ($1, $2, $3)
		ON CONFLICT (event_id, user_id) DO UPDATE SET position = EXCLUDED.position`, eventID, userID, position); err != nil {
		return fmt.Errorf("assigning event rrpp: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing rrpp assignment: %w", err)
	}
	return nil
}

func (r *EventRRPPRepository) Remove(ctx context.Context, eventID, userID string) (bool, error) {
	result, err := r.db.ExecContext(ctx, `DELETE FROM event_rrpps WHERE event_id = $1 AND user_id = $2`, eventID, userID)
	if err != nil {
		return false, fmt.Errorf("removing event rrpp: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("counting removed event rrpps: %w", err)
	}
	return affected > 0, nil
}

func (r *EventRRPPRepository) ViewerRole(ctx context.Context, userID string) (string, error) {
	var role sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT role FROM users WHERE id = $1 AND deleted_at IS NULL`, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("loading viewer role: %w", err)
	}
	return role.String, nil
}

// ListAssignedEvents usa el mismo fin de la fiesta que live-status (danceEventEndSQL: end_date o inicio + 7 h).
// Usa el índice event_rrpps_user_idx.
func (r *EventRRPPRepository) ListAssignedEvents(ctx context.Context, userID string, limit int) ([]domain.RRPPAssignedEvent, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT e.id::text, COALESCE(e.title, ''), COALESCE(e.slug, ''), e.date, e.end_date, COALESCE(e.location, ''),
		       COALESCE(e.cinematic_banner_url, ''), NULLIF(e.ticket_url, ''), NULLIF(er.ticket_url, '')
		FROM event_rrpps er
		JOIN events e ON e.id = er.event_id
		WHERE er.user_id = $1 AND NOT COALESCE(e.test_only, false) AND `+danceEventEndSQL+` > NOW()
		ORDER BY e.date ASC, e.id
		LIMIT $2`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("listing rrpp assigned events: %w", err)
	}
	defer rows.Close()
	events := make([]domain.RRPPAssignedEvent, 0)
	for rows.Next() {
		var (
			ev                    domain.RRPPAssignedEvent
			end                   sql.NullTime
			eventTicket, rrppLink sql.NullString
		)
		if err := rows.Scan(&ev.EventID, &ev.Title, &ev.Slug, &ev.Date, &end, &ev.Location, &ev.FlyerURL,
			&eventTicket, &rrppLink); err != nil {
			return nil, fmt.Errorf("scanning rrpp assigned event: %w", err)
		}
		if end.Valid {
			ev.EndDate = &end.Time
		}
		if eventTicket.Valid {
			ev.EventTicketURL = &eventTicket.String
		}
		if rrppLink.Valid {
			ev.TicketURL = &rrppLink.String
		}
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading rrpp assigned events: %w", err)
	}
	return events, nil
}

// ListAllTicketLinks trae primero los eventos (con al menos un RRPP oficial vigente) y después sus RRPP en una sola
// consulta, sin una por evento.
func (r *EventRRPPRepository) ListAllTicketLinks(ctx context.Context, limit int) ([]domain.RRPPEventTicketLinks, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT e.id::text, COALESCE(e.title, ''), COALESCE(e.slug, ''), e.date, e.end_date, COALESCE(e.location, ''),
		       COALESCE(e.cinematic_banner_url, ''), NULLIF(e.ticket_url, '')
		FROM events e
		WHERE EXISTS (
			SELECT 1 FROM event_rrpps er JOIN users u ON u.id = er.user_id
			WHERE er.event_id = e.id AND UPPER(COALESCE(u.role, '')) = 'RRPP'
		) AND NOT COALESCE(e.test_only, false) AND `+danceEventEndSQL+` > NOW()
		ORDER BY e.date ASC, e.id
		LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("listing rrpp ticket link events: %w", err)
	}
	events := make([]domain.RRPPEventTicketLinks, 0)
	index := map[string]int{}
	ids := make([]string, 0)
	for rows.Next() {
		var (
			ev          domain.RRPPEventTicketLinks
			end         sql.NullTime
			eventTicket sql.NullString
		)
		if err := rows.Scan(&ev.EventID, &ev.Title, &ev.Slug, &ev.Date, &end, &ev.Location, &ev.FlyerURL, &eventTicket); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scanning rrpp ticket link event: %w", err)
		}
		if end.Valid {
			ev.EndDate = &end.Time
		}
		if eventTicket.Valid {
			ev.EventTicketURL = &eventTicket.String
		}
		ev.RRPPs = []domain.RRPPTicketLinkRRPP{}
		index[ev.EventID] = len(events)
		ids = append(ids, ev.EventID)
		events = append(events, ev)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("reading rrpp ticket link events: %w", err)
	}
	rows.Close()
	if len(ids) == 0 {
		return events, nil
	}
	rrppRows, err := r.db.QueryContext(ctx, `
		SELECT er.event_id::text, u.id::text, COALESCE(u.name, ''), COALESCE(u.username, ''), NULLIF(u.avatar_url, ''),
		       NULLIF(er.ticket_url, '')
		FROM event_rrpps er
		JOIN users u ON u.id = er.user_id
		WHERE er.event_id = ANY($1::uuid[]) AND UPPER(COALESCE(u.role, '')) = 'RRPP'
		ORDER BY er.event_id, er.position ASC, LOWER(COALESCE(u.name, '')) ASC, u.id ASC`, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("listing rrpp ticket links: %w", err)
	}
	defer rrppRows.Close()
	for rrppRows.Next() {
		var (
			eventID           string
			item              domain.RRPPTicketLinkRRPP
			avatar, ticketURL sql.NullString
		)
		if err := rrppRows.Scan(&eventID, &item.UserID, &item.Name, &item.Username, &avatar, &ticketURL); err != nil {
			return nil, fmt.Errorf("scanning rrpp ticket link: %w", err)
		}
		if avatar.Valid {
			item.AvatarURL = &avatar.String
		}
		if ticketURL.Valid {
			item.TicketURL = &ticketURL.String
		}
		if i, ok := index[eventID]; ok {
			events[i].RRPPs = append(events[i].RRPPs, item)
		}
	}
	if err := rrppRows.Err(); err != nil {
		return nil, fmt.Errorf("reading rrpp ticket links: %w", err)
	}
	return events, nil
}

func (r *EventRRPPRepository) SetTicketURL(ctx context.Context, eventID, userID string, ticketURL *string) error {
	var value sql.NullString
	if ticketURL != nil {
		value = sql.NullString{String: *ticketURL, Valid: true}
	}
	result, err := r.db.ExecContext(ctx, `UPDATE event_rrpps SET ticket_url = $3 WHERE event_id = $1 AND user_id = $2`,
		eventID, userID, value)
	if err != nil {
		return fmt.Errorf("saving rrpp ticket url: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("counting rrpp ticket url updates: %w", err)
	}
	if affected == 0 {
		return domain.ErrRRPPNotAssigned
	}
	return nil
}
