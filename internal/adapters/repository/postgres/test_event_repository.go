package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Eventos de prueba ocultos (migración 00009): events.test_only y la tabla event_testers. Ver domain/test_event.go.
//
// Regla: toda consulta que liste eventos tiene que excluir los de prueba (eventNotTestSQL). Por id, solo los ven los
// testers (eventVisibleToSQL y EventVisibleTo).

// eventNotTestSQL excluye los eventos de prueba. Espera la fiesta con alias `e`.
const eventNotTestSQL = `NOT e.test_only`

// eventVisibleToSQL: el evento `e` no es de prueba o `viewer` (un placeholder uuid, puede ser NULL o el UUID dummy de
// los anónimos) es tester.
func eventVisibleToSQL(viewer string) string {
	return `(NOT e.test_only OR EXISTS (SELECT 1 FROM event_testers et WHERE et.user_id = ` + viewer + `))`
}

// testEventSelect trae un evento de prueba con el mismo JSON que el resto (scanEvents) más test_only, country y
// department. $1 = quien pide (para userRsvp). Termina en un WHERE al que se le anexan condiciones con AND.
const testEventSelect = `
	SELECT e.id, e.title, e.producer_id, e.date, e.end_date, e.location, e.latitude, e.longitude,
		COALESCE(e.cinematic_banner_url, ''), COALESCE(e.description, ''),
		COALESCE(e.lineup, '{}'), e.genre, e.price,
		COALESCE(e.is_featured, false), COALESCE(e.created_at, NOW()),
		COALESCE(counts.going_count, 0), COALESCE(counts.not_going_count, 0), ur.status,
		e.ticket_tiers, e.ticket_source, e.ticket_url, e.ticket_info_fetched_at,
		e.geofence_radius_meters, e.slug, e.test_only, e.country, e.department
	FROM events e
	LEFT JOIN LATERAL (
		SELECT COUNT(*) FILTER (WHERE status = 'going') AS going_count,
			COUNT(*) FILTER (WHERE status = 'not_going') AS not_going_count
		FROM event_rsvps WHERE event_id = e.id
	) counts ON TRUE
	LEFT JOIN event_rsvps ur ON ur.event_id = e.id AND ur.user_id = $1::uuid
	WHERE e.test_only`

// wallClockLayout escribe una hora "de pared" para compararla o guardarla en events.date (TIMESTAMP sin zona). Se
// manda como texto con ::timestamp: un time.Time viajaría como timestamptz y Postgres lo convertiría con la zona
// horaria de la sesión.
const wallClockLayout = "2006-01-02 15:04:05"

type TestEventRepository struct {
	db *sql.DB
}

func NewTestEventRepository(db *sql.DB) *TestEventRepository {
	return &TestEventRepository{db: db}
}

var _ ports.TestEventRepository = (*TestEventRepository)(nil)

func (r *TestEventRepository) IsEventTester(ctx context.Context, userID string) (bool, error) {
	user := uuidArg(userID)
	if user == nil {
		return false, nil
	}
	var ok bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM event_testers WHERE user_id = $1::uuid)`, user).Scan(&ok); err != nil {
		return false, fmt.Errorf("checking event tester: %w", err)
	}
	return ok, nil
}

// EventVisibleTo es una búsqueda por clave primaria. Un id que no es UUID o un evento que no existe cuentan como
// visibles: la ruta responde su propio error.
func (r *TestEventRepository) EventVisibleTo(ctx context.Context, eventID, userID string) (bool, error) {
	event := uuidArg(eventID)
	if event == nil {
		return true, nil
	}
	var visible bool
	err := r.db.QueryRowContext(ctx, `SELECT `+eventVisibleToSQL("$2::uuid")+` FROM events e WHERE e.id = $1::uuid`,
		event, uuidArg(userID)).Scan(&visible)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("checking event visibility: %w", err)
	}
	return visible, nil
}

func (r *TestEventRepository) ListTestEvents(ctx context.Context, userID string, endedAfter time.Time) ([]domain.Event, error) {
	rows, err := r.db.QueryContext(ctx, testEventSelect+`
		AND `+eventEndsLocal+` >= $2::timestamp
		ORDER BY e.date DESC, e.id DESC
		LIMIT $3`, uuidArg(userID), endedAfter.UTC().Format(wallClockLayout), domain.TestEventListLimit)
	if err != nil {
		return nil, fmt.Errorf("querying test events: %w", err)
	}
	defer rows.Close()
	return scanEvents(rows)
}

// CreateTestEvent guarda date y end_date con la misma convención que el importador (eventimport/store.go) y que leen
// live-status, el bootstrap, el sync y la puesta al día: date es la hora local de Montevideo sin zona y end_date esa
// misma hora etiquetada como UTC. Ej.: 21:00 de Montevideo → date '2026-12-14 21:00:00', end_date de las 02:00 →
// '2026-12-15 02:00:00+00'. El slug lo pone el trigger events_set_slug.
func (r *TestEventRepository) CreateTestEvent(ctx context.Context, creatorID string, event domain.NewTestEvent) (*domain.Event, error) {
	creator := uuidArg(creatorID)
	if creator == nil {
		return nil, domain.ErrInvalidID
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("beginning test event creation: %w", err)
	}
	defer tx.Rollback()

	var id string
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO events (title, date, end_date, location, country, latitude, longitude, geofence_radius_meters,
			description, lineup, is_featured, test_only, created_at)
		VALUES ($1, $2::timestamp, ($3::timestamp AT TIME ZONE 'UTC'), $4, $5, $6, $7, $8, $9, '{}', false, true, NOW())
		RETURNING id::text`,
		event.Title, event.StartsAt.UTC().Format(wallClockLayout), event.EndsAt.UTC().Format(wallClockLayout),
		event.Location, domain.CountryUruguay, event.Latitude, event.Longitude, event.GeofenceRadiusMeters,
		domain.TestEventDescription,
	).Scan(&id); err != nil {
		return nil, fmt.Errorf("inserting test event: %w", err)
	}
	// "Voy" de quien lo crea: live-status, el bootstrap y el sync solo miran fiestas con "voy".
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO event_rsvps (user_id, event_id, status, created_at) VALUES ($1::uuid, $2::uuid, 'going', NOW())
		ON CONFLICT (user_id, event_id) DO UPDATE SET status = 'going', created_at = NOW()`, creator, id); err != nil {
		return nil, fmt.Errorf("marking test event rsvp: %w", err)
	}
	rows, err := tx.QueryContext(ctx, testEventSelect+` AND e.id = $2::uuid`, creator, id)
	if err != nil {
		return nil, fmt.Errorf("reading created test event: %w", err)
	}
	events, err := scanEvents(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, fmt.Errorf("reading created test event: %w", sql.ErrNoRows)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing test event: %w", err)
	}
	return &events[0], nil
}

// testEventCleanup borra lo que cuelga de un evento de prueba antes de borrarlo. event_attendance tiene FK RESTRICT y
// event_surveys apunta a event_attendance; el resto se borra explícito porque las FKs de las tablas base (creadas a
// mano) no están en el código. Las crews temporales y de match del evento se van con sus miembros y solicitudes.
var testEventCleanup = []string{
	`DELETE FROM event_surveys WHERE event_id = $1::uuid`,
	`DELETE FROM event_attendance WHERE event_id = $1::uuid`,
	`DELETE FROM dance_sessions WHERE event_id = $1::uuid`,
	`DELETE FROM event_swipes WHERE event_id = $1::uuid`,
	`DELETE FROM event_rsvps WHERE event_id = $1::uuid`,
	`DELETE FROM comments WHERE target_type = 'event' AND target_id = $1::uuid`,
	`DELETE FROM squads WHERE event_id = $1::uuid AND type IN ('temporary', 'event_match')`,
}

func (r *TestEventRepository) DeleteTestEvent(ctx context.Context, eventID string) error {
	event := uuidArg(eventID)
	if event == nil {
		return domain.ErrEventNotFound
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning test event deletion: %w", err)
	}
	defer tx.Rollback()

	var testOnly bool
	err = tx.QueryRowContext(ctx, `SELECT test_only FROM events WHERE id = $1::uuid FOR UPDATE`, event).Scan(&testOnly)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !testOnly) {
		return domain.ErrEventNotFound
	}
	if err != nil {
		return fmt.Errorf("locking test event: %w", err)
	}
	for _, statement := range testEventCleanup {
		if _, err := tx.ExecContext(ctx, statement, event); err != nil {
			return fmt.Errorf("deleting test event data (%s): %w", statement, err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM events WHERE id = $1::uuid AND test_only`, event); err != nil {
		return fmt.Errorf("deleting test event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing test event deletion: %w", err)
	}
	return nil
}
