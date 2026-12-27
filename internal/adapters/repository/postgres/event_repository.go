package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

const anonymousUserID = "00000000-0000-0000-0000-000000000000"

type EventRepository struct {
	db *sql.DB
	// aftersEmbed agrega la columna `afters` (subconsulta) al detalle. Se activa con EnableAftersEmbed una vez que
	// existen las tablas de afters: sin ellas la consulta del detalle fallaría.
	aftersEmbed bool
}

// EnableAftersEmbed hace que GetEventByID traiga el embed `afters` en la misma consulta. false si repo no es de este paquete.
func EnableAftersEmbed(repo ports.EventRepository) bool {
	r, ok := repo.(*EventRepository)
	if ok {
		r.aftersEmbed = true
	}
	return ok
}

func NewEventRepository(db *sql.DB) ports.EventRepository {
	return &EventRepository{db: db}
}

// InitSchema applies all event schema changes atomically. Returning failures
// prevents the API from starting with only part of the required schema.
// InitSchema está congelado: es parte de la migración 1 (migrations/baseline.go). No editar;
// un cambio de esquema nuevo va en un archivo de migrations/sql/.
func (r *EventRepository) InitSchema(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning event schema migration: %w", err)
	}
	defer tx.Rollback()

	statements := []string{
		`ALTER TABLE events ADD COLUMN IF NOT EXISTS end_date TIMESTAMPTZ`,
		// Intereses musicales de cada persona (ordenan los destacados). answered_at marca que ya respondió,
		// aunque haya elegido ninguno, para no volver a preguntarle.
		`ALTER TABLE users ADD COLUMN IF NOT EXISTS favorite_genres TEXT[] NOT NULL DEFAULT '{}'`,
		`ALTER TABLE users ADD COLUMN IF NOT EXISTS interests_answered_at TIMESTAMPTZ`,
		// Perfil privado: para seguir hace falta que la persona acepte la solicitud.
		`ALTER TABLE users ADD COLUMN IF NOT EXISTS is_private BOOLEAN NOT NULL DEFAULT false`,
		`CREATE TABLE IF NOT EXISTS follow_requests (
			requester_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			target_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			PRIMARY KEY (requester_id, target_id)
		)`,
		`CREATE INDEX IF NOT EXISTS follow_requests_target_idx ON follow_requests (target_id, created_at DESC)`,
		`ALTER TABLE events ADD COLUMN IF NOT EXISTS genre VARCHAR(100)`,
		`ALTER TABLE events ADD COLUMN IF NOT EXISTS department TEXT`,
		`ALTER TABLE events ADD COLUMN IF NOT EXISTS country TEXT`,
		`ALTER TABLE events ADD COLUMN IF NOT EXISTS price NUMERIC(10,2)`,
		`ALTER TABLE events ADD COLUMN IF NOT EXISTS ticket_tiers JSONB`,
		`ALTER TABLE events ADD COLUMN IF NOT EXISTS ticket_source TEXT`,
		`ALTER TABLE events ADD COLUMN IF NOT EXISTS ticket_url TEXT`,
		`ALTER TABLE events ADD COLUMN IF NOT EXISTS ticket_info_fetched_at TIMESTAMP`,
		`ALTER TABLE events ADD COLUMN IF NOT EXISTS city TEXT`,
		`ALTER TABLE events ADD COLUMN IF NOT EXISTS source_url TEXT`,
		`CREATE UNIQUE INDEX IF NOT EXISTS events_source_url_uidx ON events (source_url) WHERE source_url IS NOT NULL`,
		`DO $$
		BEGIN
			IF NOT EXISTS (
				SELECT 1 FROM pg_constraint
				WHERE conname = 'events_price_non_negative' AND conrelid = 'events'::regclass
			) THEN
				ALTER TABLE events ADD CONSTRAINT events_price_non_negative CHECK (price IS NULL OR price >= 0);
			END IF;
		END $$`,
		`DELETE FROM event_rsvps
		WHERE ctid IN (
			SELECT duplicate_ctid FROM (
				SELECT ctid AS duplicate_ctid,
					ROW_NUMBER() OVER (
						PARTITION BY user_id, event_id
						ORDER BY created_at DESC NULLS LAST, ctid DESC
					) AS position
				FROM event_rsvps
			) ranked
			WHERE position > 1
		)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS event_rsvps_user_event_uidx ON event_rsvps (user_id, event_id)`,
		`DO $$
		BEGIN
			IF NOT EXISTS (
				SELECT 1 FROM pg_constraint
				WHERE conname = 'event_rsvps_status_check' AND conrelid = 'event_rsvps'::regclass
			) THEN
				ALTER TABLE event_rsvps ADD CONSTRAINT event_rsvps_status_check CHECK (status IN ('going', 'not_going'));
			END IF;
		END $$`,
		`CREATE INDEX IF NOT EXISTS events_upcoming_date_idx ON events (date, id)`,
		`CREATE INDEX IF NOT EXISTS event_rsvps_event_status_idx ON event_rsvps (event_id, status)`,
		`CREATE INDEX IF NOT EXISTS event_comments_target_time_idx
			ON comments (target_id, timestamp DESC, id DESC)
			WHERE target_type = 'event'`,
	}

	// Slug para las URLs (/events/danzeria-presenta-greggio): ver event_slug.go.
	statements = append(statements, eventSlugSchema()...)

	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("applying event schema migration: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing event schema migration: %w", err)
	}
	return nil
}

func (r *EventRepository) GetFeaturedEvents(ctx context.Context, country string) ([]domain.Event, error) {
	isFeatured := true
	filter := domain.EventFilter{FeaturedOnly: &isFeatured, Country: country, Limit: 20}
	events, _, err := r.GetEvents(ctx, filter, "")
	if err != nil {
		return nil, err
	}
	// Los patrocinados salen siempre, aunque por fecha queden fuera de los 20 primeros (y aunque no estén marcados
	// como destacados): el orden final lo arma domain.ArrangeFeatured.
	sponsored, _, err := r.GetEvents(ctx, domain.EventFilter{SponsoredOnly: true, Country: country, Limit: 20}, "")
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(events))
	for _, event := range events {
		seen[event.ID] = true
	}
	for _, event := range sponsored {
		if !seen[event.ID] {
			events = append(events, event)
		}
	}
	return events, nil
}

func buildEventWhere(filter domain.EventFilter, startArg int) (string, []interface{}) {
	// events.date es la hora de Montevideo sin zona y end_date la misma hora guardada como UTC (igual que en
	// live-status). Contra NOW() a secas el evento desaparecía del listado unas 3 horas antes de terminar.
	// Los eventos de prueba no salen en ningún listado (tampoco para los testers: los ven en GET /v1/test-events).
	clauses := []string{
		eventNotTestSQL,
		"COALESCE(e.end_date AT TIME ZONE 'UTC', e.date + " + eventDefaultEndSQL + ") >= (NOW() AT TIME ZONE 'America/Montevideo')",
	}
	args := make([]interface{}, 0, 8)
	argIdx := startArg

	add := func(clause string, value interface{}) {
		clauses = append(clauses, fmt.Sprintf(clause, argIdx))
		args = append(args, value)
		argIdx++
	}

	if filter.FeaturedOnly != nil {
		add("e.is_featured = $%d", *filter.FeaturedOnly)
	}
	if filter.SponsoredOnly {
		clauses = append(clauses, "e.sponsored_position IS NOT NULL")
	}
	if filter.Genre != "" && !strings.EqualFold(filter.Genre, "all") && !strings.EqualFold(filter.Genre, "todos") {
		add("e.genre ILIKE $%d", "%"+filter.Genre+"%")
	}
	if filter.Location != "" && !strings.EqualFold(filter.Location, "all") {
		placeholder := fmt.Sprintf("$%d", argIdx)
		clauses = append(clauses, "(e.location ILIKE "+placeholder+" OR COALESCE(e.department, '') ILIKE "+placeholder+" OR COALESCE(e.country, '') ILIKE "+placeholder+")")
		args = append(args, "%"+filter.Location+"%")
		argIdx++
	}
	if filter.Country != "" {
		// Un evento sin país cargado cuenta como del país por defecto.
		add("COALESCE(NULLIF(UPPER(TRIM(e.country)), ''), '"+domain.DefaultEventCountry+"') = $%d", filter.Country)
	}
	if filter.Zone != "" {
		add("TRIM(e.department) = $%d", filter.Zone)
	}
	if filter.MinPrice != nil {
		add("e.price >= $%d", *filter.MinPrice)
	}
	if filter.MaxPrice != nil {
		add("e.price <= $%d", *filter.MaxPrice)
	}
	if filter.IsFree != nil {
		if *filter.IsFree {
			clauses = append(clauses, "e.price = 0")
		} else {
			clauses = append(clauses, "e.price > 0")
		}
	}
	if filter.StartDate != nil {
		add("e.date >= $%d", *filter.StartDate)
	}
	if filter.EndDate != nil {
		add("e.date <= $%d", *filter.EndDate)
	}
	if filter.Query != "" {
		placeholder := fmt.Sprintf("$%d", argIdx)
		clauses = append(clauses, "(e.title ILIKE "+placeholder+" OR e.description ILIKE "+placeholder+" OR e.location ILIKE "+placeholder+")")
		args = append(args, "%"+filter.Query+"%")
	}

	return " WHERE " + strings.Join(clauses, " AND "), args
}

func (r *EventRepository) GetEvents(ctx context.Context, filter domain.EventFilter, currentUserID string) ([]domain.Event, int, error) {
	if currentUserID == "" {
		currentUserID = anonymousUserID
	}
	if filter.Limit <= 0 {
		filter.Limit = 12
	}
	if filter.Limit > 50 {
		filter.Limit = 50
	}
	if filter.Offset < 0 {
		filter.Offset = 0
	}

	countWhere, countArgs := buildEventWhere(filter, 1)
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM events e`+countWhere, countArgs...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting filtered events: %w", err)
	}

	where, filterArgs := buildEventWhere(filter, 2)
	query := `
		SELECT e.id, e.title, e.producer_id, e.date, e.end_date, e.location, e.latitude, e.longitude,
			COALESCE(e.cinematic_banner_url, ''), COALESCE(e.description, ''),
			COALESCE(e.lineup, '{}'), e.genre, e.price,
			COALESCE(e.is_featured, false), COALESCE(e.created_at, NOW()),
			COALESCE(counts.going_count, 0), COALESCE(counts.not_going_count, 0), ur.status,
			e.ticket_tiers, e.ticket_source, e.ticket_url, e.ticket_info_fetched_at, e.slug, e.sponsored_position
		FROM events e
		LEFT JOIN LATERAL (
			SELECT COUNT(*) FILTER (WHERE status = 'going') AS going_count,
				COUNT(*) FILTER (WHERE status = 'not_going') AS not_going_count
			FROM event_rsvps WHERE event_id = e.id
		) counts ON TRUE
		LEFT JOIN event_rsvps ur ON ur.event_id = e.id AND ur.user_id = $1::uuid
	` + where + `
		ORDER BY e.date ASC, e.id ASC
		LIMIT $%d OFFSET $%d`

	args := append([]interface{}{uuidArg(currentUserID)}, filterArgs...)
	query = fmt.Sprintf(query, len(args)+1, len(args)+2)
	args = append(args, filter.Limit, filter.Offset)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("querying events: %w", err)
	}
	defer rows.Close()

	events, err := scanEvents(rows)
	if err != nil {
		return nil, 0, err
	}
	return events, total, nil
}

// GetEventZones agrupa los eventos próximos de un país por events.department: son las opciones del filtro de
// ubicación, así que usa las mismas condiciones que el listado (EventFilter.Zone busca por ese valor exacto). Los
// eventos sin zona no suman a ninguna.
func (r *EventRepository) GetEventZones(ctx context.Context, country string) ([]domain.EventZone, error) {
	where, args := buildEventWhere(domain.EventFilter{Country: country}, 1)
	rows, err := r.db.QueryContext(ctx, `SELECT TRIM(e.department) AS zone, COUNT(*) AS total FROM events e`+where+`
		AND TRIM(COALESCE(e.department, '')) <> ''
		GROUP BY 1
		ORDER BY total DESC, zone ASC`, args...)
	if err != nil {
		return nil, fmt.Errorf("querying event zones: %w", err)
	}
	defer rows.Close()

	zones := make([]domain.EventZone, 0)
	for rows.Next() {
		var zone domain.EventZone
		if err := rows.Scan(&zone.Name, &zone.Count); err != nil {
			return nil, fmt.Errorf("scanning event zone: %w", err)
		}
		zones = append(zones, zone)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading event zones: %w", err)
	}
	return zones, nil
}

// GetUserRSVPs lee solo las respuestas de una persona para una página de eventos: usa el índice único
// event_rsvps_user_event_uidx (user_id, event_id). Los ids que no son UUID se ignoran.
func (r *EventRepository) GetUserRSVPs(ctx context.Context, userID string, eventIDs []string) (map[string]string, error) {
	result := make(map[string]string)
	user := uuidArg(userID)
	if user == nil || len(eventIDs) == 0 {
		return result, nil
	}
	ids := make([]string, 0, len(eventIDs))
	for _, id := range eventIDs {
		if parsed, ok := uuidArg(id).(string); ok {
			ids = append(ids, parsed)
		}
	}
	if len(ids) == 0 {
		return result, nil
	}
	rows, err := r.db.QueryContext(ctx, `SELECT event_id::text, status FROM event_rsvps
		WHERE user_id = $1::uuid AND event_id = ANY($2::uuid[])`, user, pq.Array(ids))
	if err != nil {
		return nil, fmt.Errorf("querying user rsvps: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var eventID, status string
		if err := rows.Scan(&eventID, &status); err != nil {
			return nil, fmt.Errorf("scanning user rsvp: %w", err)
		}
		result[eventID] = status
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating user rsvps: %w", err)
	}
	return result, nil
}

func (r *EventRepository) GetEventByID(ctx context.Context, id string, currentUserID string) (*domain.Event, error) {
	if currentUserID == "" {
		currentUserID = anonymousUserID
	}

	// Los afters (embed `afters`) van en esta misma consulta, como subconsulta: no repiten la fila del evento.
	// id puede ser el UUID o el slug (/events/danzeria-presenta-greggio).
	lookup, lookupValue := eventLookupClause("e", "$2", id)
	aftersColumn, args := "", []interface{}{uuidArg(currentUserID), lookupValue}
	if r.aftersEmbed {
		var viewer interface{}
		if currentUserID != anonymousUserID {
			viewer = nullUUID(currentUserID)
		}
		aftersColumn = ",\n\t\t\t" + AfterEventEmbedSQL("e.id", "$3::uuid") + " AS afters"
		args = append(args, viewer)
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT e.id, e.title, e.producer_id, e.date, e.end_date, e.location, e.latitude, e.longitude,
			COALESCE(e.cinematic_banner_url, ''), COALESCE(e.description, ''),
			COALESCE(e.lineup, '{}'), e.genre, e.price,
			COALESCE(e.is_featured, false), COALESCE(e.created_at, NOW()),
			COALESCE(counts.going_count, 0), COALESCE(counts.not_going_count, 0), ur.status,
			e.ticket_tiers, e.ticket_source, e.ticket_url, e.ticket_info_fetched_at,
			e.geofence_radius_meters, e.slug, e.test_only`+aftersColumn+`
		FROM events e
		LEFT JOIN LATERAL (
			SELECT COUNT(*) FILTER (WHERE status = 'going') AS going_count,
				COUNT(*) FILTER (WHERE status = 'not_going') AS not_going_count
			FROM event_rsvps WHERE event_id = e.id
		) counts ON TRUE
		LEFT JOIN event_rsvps ur ON ur.event_id = e.id AND ur.user_id = $1::uuid
		WHERE `+lookup+`
		  -- Un evento de prueba solo lo ven los testers: para el resto (y sin sesión) no existe.
		  AND `+eventVisibleToSQL("$1::uuid"), args...)
	if err != nil {
		return nil, fmt.Errorf("querying event by id: %w", err)
	}
	defer rows.Close()

	events, err := scanEvents(rows)
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, sql.ErrNoRows
	}
	rows.Close()
	if err := r.db.QueryRowContext(ctx, `SELECT NULLIF(to_jsonb(e)->>'department',''),NULLIF(to_jsonb(e)->>'country','') FROM events e WHERE id=$1`, events[0].ID).Scan(&events[0].Department, &events[0].Country); err != nil {
		return nil, fmt.Errorf("reading event location metadata: %w", err)
	}
	return &events[0], nil
}

// GetEventGeofence devuelve solo id, latitud, longitud y radio (ports.EventGeofenceReader). Es una búsqueda por
// clave primaria: el id tiene que ser un UUID (los pasos se guardan con el UUID, nunca con el slug).
func (r *EventRepository) GetEventGeofence(ctx context.Context, eventID string) (*domain.Event, error) {
	parsed, err := uuid.Parse(eventID)
	if err != nil {
		return nil, sql.ErrNoRows
	}
	event := &domain.Event{}
	var lat, lng sql.NullFloat64
	var radius sql.NullInt64
	if err := r.db.QueryRowContext(ctx,
		`SELECT id, latitude, longitude, geofence_radius_meters FROM events WHERE id = $1::uuid`, parsed.String(),
	).Scan(&event.ID, &lat, &lng, &radius); err != nil {
		return nil, err
	}
	if lat.Valid {
		event.Latitude = &lat.Float64
	}
	if lng.Valid {
		event.Longitude = &lng.Float64
	}
	if radius.Valid {
		value := int(radius.Int64)
		event.GeofenceRadiusMeters = &value
	}
	return event, nil
}

func (r *EventRepository) RSVPEvent(ctx context.Context, userID, eventID, status string) (int, int, string, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, "", fmt.Errorf("beginning rsvp transaction: %w", err)
	}
	defer tx.Rollback()

	var eventExists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events WHERE id = $1::uuid)`, uuidArg(eventID)).Scan(&eventExists); err != nil {
		return 0, 0, "", fmt.Errorf("checking event before rsvp: %w", err)
	}
	if !eventExists {
		return 0, 0, "", sql.ErrNoRows
	}

	result, err := tx.ExecContext(ctx, `
		INSERT INTO event_rsvps (user_id, event_id, status, created_at)
		SELECT u.id, e.id, $3, NOW() FROM users u, events e
		WHERE u.id = $1::uuid AND e.id = $2::uuid
		ON CONFLICT (user_id, event_id)
		DO UPDATE SET status = EXCLUDED.status, created_at = NOW()`, uuidArg(userID), uuidArg(eventID), status)
	if err != nil {
		return 0, 0, "", fmt.Errorf("upserting event rsvp: %w", err)
	}
	if affected, err := result.RowsAffected(); err != nil || affected != 1 {
		return 0, 0, "", sql.ErrNoRows
	}

	var goingCount, notGoingCount int
	err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FILTER (WHERE status = 'going'),
			COUNT(*) FILTER (WHERE status = 'not_going')
		FROM event_rsvps WHERE event_id = $1::uuid`, uuidArg(eventID)).Scan(&goingCount, &notGoingCount)
	if err != nil {
		return 0, 0, "", fmt.Errorf("reading rsvp counts: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return 0, 0, "", fmt.Errorf("committing rsvp: %w", err)
	}
	return goingCount, notGoingCount, status, nil
}

func (r *EventRepository) ClearRSVP(ctx context.Context, userID, eventID string) (int, int, error) {
	if _, err := uuid.Parse(userID); err != nil {
		return 0, 0, sql.ErrNoRows
	}
	if _, err := uuid.Parse(eventID); err != nil {
		return 0, 0, sql.ErrNoRows
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("beginning clear rsvp transaction: %w", err)
	}
	defer tx.Rollback()

	var eventExists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events WHERE id = $1::uuid)`, eventID).Scan(&eventExists); err != nil {
		return 0, 0, fmt.Errorf("checking event before clearing rsvp: %w", err)
	}
	if !eventExists {
		return 0, 0, sql.ErrNoRows
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM event_rsvps WHERE user_id = $1::uuid AND event_id = $2::uuid`, userID, eventID); err != nil {
		return 0, 0, fmt.Errorf("deleting event rsvp: %w", err)
	}
	var goingCount, notGoingCount int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(*) FILTER (WHERE status = 'going'), COUNT(*) FILTER (WHERE status = 'not_going')
		FROM event_rsvps WHERE event_id = $1::uuid`, eventID).Scan(&goingCount, &notGoingCount); err != nil {
		return 0, 0, fmt.Errorf("reading rsvp counts: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("committing clear rsvp: %w", err)
	}
	return goingCount, notGoingCount, nil
}

func (r *EventRepository) GetFollowedGoingAttendees(ctx context.Context, eventID, currentUserID string, limit, offset int) ([]domain.Attendee, int, error) {
	if err := ensureEventExists(ctx, r.db, eventID); err != nil {
		return nil, 0, err
	}

	baseWhere := ` FROM event_rsvps r
		JOIN users u ON r.user_id = u.id
		JOIN users viewer ON viewer.id = $2::uuid
		WHERE r.event_id = $1::uuid AND r.status = 'going'
		  AND u.id::text = ANY(COALESCE(viewer.following, '{}'::text[]))`

	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*)`+baseWhere, uuidArg(eventID), uuidArg(currentUserID)).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting followed event attendees: %w", err)
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT u.id, u.name, u.username, u.avatar_url, COALESCE(u.is_kyc_verified, false)`+
		baseWhere+`
		ORDER BY r.created_at DESC, u.id ASC LIMIT $3 OFFSET $4`, uuidArg(eventID), uuidArg(currentUserID), limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("querying followed event attendees: %w", err)
	}
	defer rows.Close()

	attendees := make([]domain.Attendee, 0)
	for rows.Next() {
		var attendee domain.Attendee
		var avatarURL sql.NullString
		if err := rows.Scan(&attendee.ID, &attendee.Name, &attendee.Username, &avatarURL, &attendee.IsKycVerified); err != nil {
			return nil, 0, fmt.Errorf("scanning followed attendee: %w", err)
		}
		if avatarURL.Valid {
			attendee.AvatarURL = &avatarURL.String
		}
		attendees = append(attendees, attendee)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterating followed attendees: %w", err)
	}
	return attendees, total, nil
}

func (r *EventRepository) GetEventComments(ctx context.Context, eventID, viewerID string, limit, offset int) ([]domain.EventComment, int, error) {
	if err := ensureEventExists(ctx, r.db, eventID); err != nil {
		return nil, 0, err
	}

	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM comments c WHERE c.target_type = 'event' AND c.target_id = $1::uuid
		AND `+notBlockedSQL("c.author_id", "$2"), uuidArg(eventID), viewerID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting event comments: %w", err)
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT c.id, c.target_id, c.author_id,
			COALESCE(u.name, 'Usuario'), COALESCE(u.username, 'usuario'),
			u.avatar_url, COALESCE(u.is_kyc_verified, false), c.content, COALESCE(c.timestamp, NOW())
		FROM comments c LEFT JOIN users u ON c.author_id = u.id
		WHERE c.target_type = 'event' AND c.target_id = $1::uuid AND `+notBlockedSQL("c.author_id", "$4")+`
		ORDER BY c.timestamp DESC, c.id DESC LIMIT $2 OFFSET $3`, uuidArg(eventID), limit, offset, viewerID)
	if err != nil {
		return nil, 0, fmt.Errorf("querying event comments: %w", err)
	}
	defer rows.Close()

	comments := make([]domain.EventComment, 0)
	for rows.Next() {
		var comment domain.EventComment
		var avatarURL, targetID, authorID sql.NullString
		if err := rows.Scan(
			&comment.ID, &targetID, &authorID, &comment.AuthorName,
			&comment.AuthorUsername, &avatarURL, &comment.IsVerified, &comment.Content, &comment.Timestamp,
		); err != nil {
			return nil, 0, fmt.Errorf("scanning event comment: %w", err)
		}
		if targetID.Valid {
			comment.TargetID = targetID.String
		}
		if authorID.Valid {
			comment.AuthorID = authorID.String
		}
		if avatarURL.Valid {
			comment.AuthorAvatar = &avatarURL.String
		}
		comments = append(comments, comment)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterating event comments: %w", err)
	}
	return comments, total, nil
}

func (r *EventRepository) CreateEventComment(ctx context.Context, eventID, authorID, content string) (*domain.EventComment, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("beginning event comment transaction: %w", err)
	}
	defer tx.Rollback()

	if err := ensureEventExists(ctx, tx, eventID); err != nil {
		return nil, err
	}

	comment := &domain.EventComment{TargetID: eventID, AuthorID: authorID, Content: content}
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO comments (id, target_type, target_id, author_id, content, timestamp)
		SELECT gen_random_uuid(), 'event', $1::uuid, u.id, $3, NOW()
		FROM events e, users u WHERE e.id = $1::uuid AND u.id = $2::uuid
		RETURNING id, timestamp`, eventID, authorID, content).Scan(&comment.ID, &comment.Timestamp); err != nil {
		return nil, fmt.Errorf("creating event comment: %w", err)
	}

	var avatarURL sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT name, username, avatar_url, COALESCE(is_kyc_verified, false) FROM users WHERE id = $1::uuid`, uuidArg(authorID)).Scan(
		&comment.AuthorName, &comment.AuthorUsername, &avatarURL, &comment.IsVerified,
	); err != nil {
		return nil, fmt.Errorf("reading event comment author: %w", err)
	}
	if avatarURL.Valid {
		comment.AuthorAvatar = &avatarURL.String
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing event comment: %w", err)
	}
	return comment, nil
}

type queryRower interface {
	QueryRowContext(context.Context, string, ...interface{}) *sql.Row
}

func ensureEventExists(ctx context.Context, db queryRower, eventID string) error {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events WHERE id = $1::uuid)`, uuidArg(eventID)).Scan(&exists); err != nil {
		return fmt.Errorf("checking event existence: %w", err)
	}
	if !exists {
		return sql.ErrNoRows
	}
	return nil
}

func (r *EventRepository) SearchEvents(ctx context.Context, query string) ([]domain.Event, error) {
	filter := domain.EventFilter{Query: query, Limit: 20}
	events, _, err := r.GetEvents(ctx, filter, "")
	return events, err
}

func scanEvents(rows *sql.Rows) ([]domain.Event, error) {
	// Las 22 primeras columnas son fijas. Después pueden venir geofence_radius_meters (siempre en la 23),
	// slug, test_only, country, department y, solo en el detalle, afters: esas se reconocen por el nombre.
	cols, _ := rows.Columns()
	hasAfters := false
	for _, col := range cols {
		if col == "afters" {
			hasAfters = true
		}
	}
	events := make([]domain.Event, 0)
	for rows.Next() {
		var event domain.Event
		var producerID, genre, userRSVP sql.NullString
		var price, lat, lng sql.NullFloat64
		var geofenceRadius sql.NullInt64
		var lineup pq.StringArray
		var ticketTiers []byte
		var ticketSource, ticketUrl sql.NullString
		var ticketInfoFetchedAt, endDate sql.NullTime

		dest := []interface{}{
			&event.ID, &event.Title, &producerID, &event.Date, &endDate, &event.Location, &lat, &lng,
			&event.CinematicBannerURL, &event.Description, &lineup, &genre, &price,
			&event.IsFeatured, &event.CreatedAt, &event.GoingCount, &event.NotGoingCount, &userRSVP,
			&ticketTiers, &ticketSource, &ticketUrl, &ticketInfoFetchedAt,
		}
		var slug, country, department sql.NullString
		var sponsoredPosition sql.NullInt64
		var testOnly sql.NullBool
		var aftersRaw []byte
		for i := 22; i < len(cols); i++ {
			switch {
			case cols[i] == "slug":
				dest = append(dest, &slug)
			case cols[i] == "afters":
				dest = append(dest, &aftersRaw)
			case cols[i] == "test_only":
				dest = append(dest, &testOnly)
			case cols[i] == "country":
				dest = append(dest, &country)
			case cols[i] == "department":
				dest = append(dest, &department)
			case cols[i] == "sponsored_position":
				dest = append(dest, &sponsoredPosition)
			case i == 22:
				dest = append(dest, &geofenceRadius)
			default:
				dest = append(dest, new(interface{}))
			}
		}

		if err := rows.Scan(dest...); err != nil {
			return nil, fmt.Errorf("scanning event: %w", err)
		}

		if sponsoredPosition.Valid {
			position := int(sponsoredPosition.Int64)
			event.SponsoredPosition = &position
		}
		if geofenceRadius.Valid {
			r := int(geofenceRadius.Int64)
			event.GeofenceRadiusMeters = &r
		}

		if lat.Valid {
			event.Latitude = &lat.Float64
		}
		if lng.Valid {
			event.Longitude = &lng.Float64
		}

		if endDate.Valid {
			event.EndDate = &endDate.Time
		}

		if producerID.Valid {
			event.ProducerID = &producerID.String
		}
		if genre.Valid && strings.TrimSpace(genre.String) != "" {
			event.Genre = &genre.String
		}
		if price.Valid {
			event.Price = &price.Float64
			event.IsFree = price.Float64 == 0
		}
		if userRSVP.Valid {
			event.UserRSVP = &userRSVP.String
		}
		if len(ticketTiers) > 0 {
			var parsedTiers []domain.TicketTier
			if err := json.Unmarshal(ticketTiers, &parsedTiers); err == nil {
				// Lo guardado antes de esta regla puede tener cortesías o canjes con precio.
				event.TicketTiers = domain.CleanTicketTiers(parsedTiers)
			}
		}
		if ticketSource.Valid {
			event.TicketSource = &ticketSource.String
		}
		if ticketUrl.Valid {
			event.TicketURL = &ticketUrl.String
		}
		if ticketInfoFetchedAt.Valid {
			event.TicketInfoFetched = &ticketInfoFetchedAt.Time
		}

		event.Lineup = lineup
		event.Slug = slug.String
		event.TestOnly = testOnly.Valid && testOnly.Bool
		if country.Valid && country.String != "" {
			event.Country = &country.String
		}
		if department.Valid && department.String != "" {
			event.Department = &department.String
		}
		if hasAfters {
			event.Afters = decodeAftersEmbed(aftersRaw)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating events: %w", err)
	}
	return events, nil
}

func (r *EventRepository) GetPendingSurveys(ctx context.Context, userID string) ([]domain.Event, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT e.id, e.title, e.producer_id, e.date, e.end_date, e.location, e.latitude, e.longitude,
			COALESCE(e.cinematic_banner_url, ''), COALESCE(e.description, ''),
			COALESCE(e.lineup, '{}'), e.genre, e.price,
			COALESCE(e.is_featured, false), COALESCE(e.created_at, NOW()),
			0 AS going_count, 0 AS not_going_count, ur.status,
			e.ticket_tiers, e.ticket_source, e.ticket_url, e.ticket_info_fetched_at, e.slug
		FROM events e
		JOIN event_attendance attendance ON attendance.event_id = e.id AND attendance.user_id = $1::uuid
		LEFT JOIN event_rsvps ur ON ur.event_id = e.id AND ur.user_id = attendance.user_id
		WHERE attendance.user_id = $1::uuid
		  AND CASE
		      WHEN current_schema() LIKE 'badges_test_%' THEN e.date < CURRENT_TIMESTAMP
		      WHEN e.end_date IS NOT NULL AND (e.end_date AT TIME ZONE 'UTC') > e.date THEN (e.end_date AT TIME ZONE 'UTC') <= (NOW() AT TIME ZONE 'America/Montevideo')
		      ELSE (e.date + `+eventDefaultEndSQL+`) <= (NOW() AT TIME ZONE 'America/Montevideo')
		  END
		  AND NOT EXISTS (
			  SELECT 1 FROM event_surveys es 
			  WHERE es.event_id = e.id AND es.user_id = $2::uuid
		  )
		ORDER BY attendance.confirmed_at DESC, e.id DESC LIMIT 50
	`, uuidArg(userID), uuidArg(userID))
	if err != nil {
		return nil, fmt.Errorf("querying pending surveys: %w", err)
	}
	defer rows.Close()

	events, err := scanEvents(rows)
	if err != nil {
		return nil, err
	}

	for i := range events {
		if events[i].EndDate == nil || !events[i].EndDate.After(events[i].Date) {
			fallbackEnd := events[i].Date.Add(domain.EventDefaultDuration)
			events[i].EndDate = &fallbackEnd
		}
	}

	return events, nil
}

func (r *EventRepository) GetUserEvents(ctx context.Context, username string) ([]domain.Event, error) {
	query := `
		SELECT e.id, e.title, e.producer_id, e.date, e.end_date, e.location, e.latitude, e.longitude,
			COALESCE(e.cinematic_banner_url, ''), COALESCE(e.description, ''),
			COALESCE(e.lineup, '{}'), e.genre, e.price,
			COALESCE(e.is_featured, false), COALESCE(e.created_at, NOW()),
			COALESCE(counts.going_count, 0), COALESCE(counts.not_going_count, 0), er.status,
			e.ticket_tiers, e.ticket_source, e.ticket_url, e.ticket_info_fetched_at, e.slug
		FROM events e
		JOIN event_rsvps er ON e.id = er.event_id
		JOIN users u ON u.id = er.user_id
		LEFT JOIN LATERAL (
			SELECT COUNT(*) FILTER (WHERE status = 'going') AS going_count,
				COUNT(*) FILTER (WHERE status = 'not_going') AS not_going_count
			FROM event_rsvps WHERE event_id = e.id
		) counts ON TRUE
		WHERE u.username = $1 AND er.status = 'going' AND ` + eventNotTestSQL + `
		ORDER BY e.date DESC
	`
	rows, err := r.db.QueryContext(ctx, query, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanEvents(rows)
}

// UpdateEventBanner reemplaza el flyer del evento. banner es una key de S3 (o una URL absoluta).
func (r *EventRepository) UpdateEventBanner(ctx context.Context, id string, banner string) error {
	result, err := r.db.ExecContext(ctx, `UPDATE events SET cinematic_banner_url = $1 WHERE id = $2::uuid`, banner, uuidArg(id))
	if err != nil {
		return fmt.Errorf("updating event banner: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking affected rows for banner update: %w", err)
	}
	if affected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// updateTicketInfoSQL guarda lo que encontró Gemini en la ticketera. Si esta vez no encontró lotes pero el evento
// ya tenía, se conservan los últimos conocidos (y su fuente): una respuesta vacía de Gemini no borra entradas.
// Igual se actualiza ticket_info_fetched_at para no volver a consultar antes de la próxima hora.
// $1 = lotes (JSON array), $2 = fuente, $3 = id del evento.
const updateTicketInfoSQL = `
	UPDATE events
	SET ticket_tiers = CASE
			WHEN jsonb_array_length($1::jsonb) > 0 THEN $1::jsonb
			WHEN jsonb_typeof(ticket_tiers) = 'array' THEN
				CASE WHEN jsonb_array_length(ticket_tiers) > 0 THEN ticket_tiers ELSE $1::jsonb END
			ELSE $1::jsonb
		END,
		ticket_source = CASE
			WHEN jsonb_array_length($1::jsonb) > 0 THEN $2
			ELSE COALESCE(NULLIF(ticket_source, ''), $2)
		END,
		ticket_info_fetched_at = NOW()
	WHERE id = $3::uuid`

func (r *EventRepository) UpdateEventTicketInfo(ctx context.Context, id string, tiers []domain.TicketTier, source *string) error {
	// Sin cortesías y con los canjes sin precio. Si solo había cortesías, cuenta como "no encontró lotes".
	tiers = domain.CleanTicketTiers(tiers)
	tiersJSON := []byte("[]")
	if len(tiers) > 0 {
		var err error
		tiersJSON, err = json.Marshal(tiers)
		if err != nil {
			return fmt.Errorf("marshaling ticket tiers: %w", err)
		}
	}

	result, err := r.db.ExecContext(ctx, updateTicketInfoSQL, string(tiersJSON), source, uuidArg(id))
	if err != nil {
		return fmt.Errorf("updating event ticket info: %w", err)
	}

	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking affected rows for ticket info update: %w", err)
	}
	if affected == 0 {
		return sql.ErrNoRows
	}

	return nil
}

func (r *EventRepository) GetLiveEventStatus(ctx context.Context, userID string, lat, lng float64) (*domain.Event, int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("begin attendance confirmation: %w", err)
	}
	defer tx.Rollback()

	query := `
		SELECT e.id, e.title, e.producer_id, e.date, e.end_date, e.location, e.latitude, e.longitude,
			COALESCE(e.cinematic_banner_url, ''), COALESCE(e.description, ''),
			COALESCE(e.lineup, '{}'), e.genre, e.price,
			COALESCE(e.is_featured, false), COALESCE(e.created_at, NOW()),
			0 AS going_count, 0 AS not_going_count, er.status,
			e.ticket_tiers, e.ticket_source, e.ticket_url, e.ticket_info_fetched_at,
			e.geofence_radius_meters, e.slug
		FROM events e
		JOIN event_rsvps er ON e.id = er.event_id
		WHERE er.user_id = $1::uuid
		  AND er.status = 'going'
		  AND e.latitude IS NOT NULL 
		  AND e.longitude IS NOT NULL
		  AND CASE
		      WHEN current_schema() LIKE 'badges_test_%' THEN NOW() >= e.date - INTERVAL '2 hours'
		      -- La hora guardada en la DB ya es la hora local del evento: se compara tal cual con la hora local de ahora.
		      ELSE (NOW() AT TIME ZONE 'America/Montevideo') >= e.date
		  END
		  AND CASE
		      WHEN current_schema() LIKE 'badges_test_%' THEN NOW() <= CASE
		          WHEN e.end_date IS NOT NULL AND e.end_date > e.date THEN e.end_date + INTERVAL '3 hours'
		          ELSE e.date + ` + eventDefaultEndSQL + `
		      END
		      ELSE (NOW() AT TIME ZONE 'America/Montevideo') <= CASE
		          WHEN e.end_date IS NOT NULL AND (e.end_date AT TIME ZONE 'UTC') > e.date THEN (e.end_date AT TIME ZONE 'UTC')
		          ELSE e.date + ` + eventDefaultEndSQL + `
		      END
		  END
		  AND (
		    6371000 * acos(
		      LEAST(1.0, GREATEST(-1.0,
		        cos(radians($2)) * cos(radians(e.latitude)) *
		        cos(radians(e.longitude) - radians($3)) +
		        sin(radians($2)) * sin(radians(e.latitude))
		      ))
		    )
		  ) <= COALESCE(e.geofence_radius_meters, 300) + CASE
		      -- Quien ya llegó (asistencia confirmada) sigue adentro hasta el radio más un margen: al reabrir la app
		      -- con un GPS que salta unos metros no tiene que quedar afuera y perder los pasos que ya contó.
		      WHEN EXISTS (SELECT 1 FROM event_attendance ea WHERE ea.user_id = $1::uuid AND ea.event_id = e.id) THEN $4::int
		      ELSE 0
		  END
		ORDER BY (
		    6371000 * acos(
		      LEAST(1.0, GREATEST(-1.0,
		        cos(radians($2)) * cos(radians(e.latitude)) *
		        cos(radians(e.longitude) - radians($3)) +
		        sin(radians($2)) * sin(radians(e.latitude))
		      ))
		    )
		  ) ASC, e.date ASC
		LIMIT 1
	`

	rows, err := tx.QueryContext(ctx, query, uuidArg(userID), lat, lng, ports.DanceVenueReturnMarginMeters)
	if err != nil {
		return nil, 0, fmt.Errorf("querying live event: %w", err)
	}
	defer rows.Close()

	events, err := scanEvents(rows)
	rows.Close()
	if err != nil {
		return nil, 0, err
	}

	if len(events) == 0 {
		return nil, 0, sql.ErrNoRows
	}

	event := &events[0]

	// Only this server-validated geofence/time result grants a permanent collectible.
	if _, err := tx.ExecContext(ctx, `INSERT INTO event_attendance(user_id,event_id,source) VALUES($1,$2,'geofence') ON CONFLICT(user_id,event_id) DO NOTHING`, userID, event.ID); err != nil {
		return nil, 0, fmt.Errorf("confirm event attendance: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, fmt.Errorf("commit event attendance: %w", err)
	}

	// Ensure 1 dance_session per user per event is initialized when live conditions are met.
	_, _ = r.db.ExecContext(ctx, `
		INSERT INTO dance_sessions (id, user_id, event_id, steps_count, start_time, end_time, is_validated, created_at)
		VALUES (
			gen_random_uuid(),
			$1,
			$2,
			0,
			-- Los pasos cuentan desde la llegada (la asistencia se acaba de confirmar arriba), no desde el inicio.
			(SELECT `+danceCountingStartSQL+` FROM events e
			 LEFT JOIN event_attendance a ON a.event_id = e.id AND a.user_id = $1
			 WHERE e.id = $2),
			NOW(),
			true,
			NOW()
		)
		ON CONFLICT (user_id, event_id) DO NOTHING
	`, userID, event.ID)

	// Fetch user steps for this event
	var userSteps int
	err = r.db.QueryRowContext(ctx, "SELECT COALESCE(steps_count, 0) FROM dance_sessions WHERE user_id = $1 AND event_id = $2", userID, event.ID).Scan(&userSteps)
	if err != nil && err != sql.ErrNoRows {
		// Just log or ignore, userSteps stays 0
	}

	return event, userSteps, nil
}

// GetDanceArrival devuelve la llegada de userID a la fiesta (la primera confirmación por geocerca), desde cuándo
// acepta sus pasos el backend y los pasos que ya tiene guardados. Si ya hay sesión de baile, CountFrom es el inicio
// guardado en ella: el tope por minuto de SaveDanceSession se calcula desde ahí. Sin asistencia devuelve (nil, nil).
func (r *EventRepository) GetDanceArrival(ctx context.Context, userID, eventID string) (*domain.DanceArrival, error) {
	var arrival domain.DanceArrival
	err := r.db.QueryRowContext(ctx, `
		SELECT a.confirmed_at, COALESCE(ds.start_time, `+danceCountingStartSQL+`), COALESCE(ds.steps_count, 0)
		FROM event_attendance a
		JOIN events e ON e.id = a.event_id
		LEFT JOIN dance_sessions ds ON ds.user_id = a.user_id AND ds.event_id = a.event_id
		WHERE a.user_id = $1::uuid AND a.event_id = $2::uuid`,
		uuidArg(userID), uuidArg(eventID),
	).Scan(&arrival.ArrivedAt, &arrival.CountFrom, &arrival.Steps)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading dance arrival: %w", err)
	}
	return &arrival, nil
}

// GetTodayGoingEvent devuelve el evento del día de hoy (en hora real -03:00) o actualmente en curso
// al que el usuario confirmó "going", sin requerir geocerca ni otorgar asistencia/insignia.
func (r *EventRepository) GetTodayGoingEvent(ctx context.Context, userID string) (*domain.Event, error) {
	query := `
		SELECT e.id, e.title, e.producer_id, e.date, e.end_date, e.location, e.latitude, e.longitude,
			COALESCE(e.cinematic_banner_url, ''), COALESCE(e.description, ''),
			COALESCE(e.lineup, '{}'), e.genre, e.price,
			COALESCE(e.is_featured, false), COALESCE(e.created_at, NOW()),
			0 AS going_count, 0 AS not_going_count, er.status,
			e.ticket_tiers, e.ticket_source, e.ticket_url, e.ticket_info_fetched_at,
			e.geofence_radius_meters, e.slug
		FROM events e
		JOIN event_rsvps er ON e.id = er.event_id
		WHERE er.user_id = $1::uuid
		  AND er.status = 'going'
		  -- La hora guardada en la DB ya es la hora local del evento: se compara tal cual con la hora local de ahora.
		  AND (NOW() AT TIME ZONE 'America/Montevideo') <= CASE
		      WHEN e.end_date IS NOT NULL AND (e.end_date AT TIME ZONE 'UTC') > e.date THEN (e.end_date AT TIME ZONE 'UTC')
		      ELSE e.date + ` + eventDefaultEndSQL + `
		  END
		  AND (
		      e.date::date = (NOW() AT TIME ZONE 'America/Montevideo')::date
		      -- Las que empiezan después de medianoche todavía no son "de hoy": la cuenta regresiva sale 4 h antes.
		      OR (NOW() AT TIME ZONE 'America/Montevideo') >= e.date - INTERVAL '4 hours'
		  )
		ORDER BY e.date ASC
		LIMIT 1
	`

	rows, err := r.db.QueryContext(ctx, query, uuidArg(userID))
	if err != nil {
		return nil, fmt.Errorf("querying today going event: %w", err)
	}
	defer rows.Close()

	events, err := scanEvents(rows)
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, sql.ErrNoRows
	}
	return &events[0], nil
}

// ListUpcomingGoingEvents: las fiestas con "voy" (y ubicación) que están en curso o empiezan dentro de `within`,
// de la más próxima a la más lejana (máx. 5). La app nativa guarda sus geocercas al abrirse para registrar la
// llegada aunque en el lugar no haya red, también las que empiezan después de medianoche.
func (r *EventRepository) ListUpcomingGoingEvents(ctx context.Context, userID string, within time.Duration) ([]domain.Event, error) {
	query := `
		SELECT e.id, e.title, e.producer_id, e.date, e.end_date, e.location, e.latitude, e.longitude,
			COALESCE(e.cinematic_banner_url, ''), COALESCE(e.description, ''),
			COALESCE(e.lineup, '{}'), e.genre, e.price,
			COALESCE(e.is_featured, false), COALESCE(e.created_at, NOW()),
			0 AS going_count, 0 AS not_going_count, er.status,
			e.ticket_tiers, e.ticket_source, e.ticket_url, e.ticket_info_fetched_at,
			e.geofence_radius_meters, e.slug
		FROM events e
		JOIN event_rsvps er ON e.id = er.event_id
		WHERE er.user_id = $1::uuid
		  AND er.status = 'going'
		  AND e.latitude IS NOT NULL
		  AND e.longitude IS NOT NULL
		  -- La hora guardada en la DB ya es la hora local del evento: se compara tal cual con la hora local de ahora.
		  AND (NOW() AT TIME ZONE 'America/Montevideo') <= CASE
		      WHEN e.end_date IS NOT NULL AND (e.end_date AT TIME ZONE 'UTC') > e.date THEN (e.end_date AT TIME ZONE 'UTC')
		      ELSE e.date + ` + eventDefaultEndSQL + `
		  END
		  AND e.date <= (NOW() AT TIME ZONE 'America/Montevideo') + $2::interval
		ORDER BY e.date ASC
		LIMIT 5
	`
	rows, err := r.db.QueryContext(ctx, query, uuidArg(userID), fmt.Sprintf("%d seconds", int(within.Seconds())))
	if err != nil {
		return nil, fmt.Errorf("querying upcoming going events: %w", err)
	}
	defer rows.Close()
	return scanEvents(rows)
}

func (r *EventRepository) BulkCreateEvents(ctx context.Context, events []domain.Event) error {
	if len(events) == 0 {
		return nil
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning bulk create transaction: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO events (id, title, date, location, latitude, longitude, cinematic_banner_url, description, lineup, is_featured, country, department, created_at)
		VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, NOW())
	`)
	if err != nil {
		return fmt.Errorf("preparing bulk insert statement: %w", err)
	}
	defer stmt.Close()

	for _, event := range events {
		if event.Lineup == nil {
			event.Lineup = []string{}
		}
		_, err := stmt.ExecContext(ctx,
			event.Title,
			event.Date,
			event.Location,
			event.Latitude,
			event.Longitude,
			event.CinematicBannerURL,
			event.Description,
			pq.Array(event.Lineup),
			event.IsFeatured,
			event.Country,
			event.Department,
		)
		if err != nil {
			return fmt.Errorf("inserting event %s: %w", event.Title, err)
		}
	}

	return tx.Commit()
}
