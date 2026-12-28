package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type danceRepository struct {
	db *sql.DB
}

func NewDanceRepository(db *sql.DB) ports.DanceRepository {
	return &danceRepository{db: db}
}

// crewStepsScope define qué sesiones de baile suman para un integrante de una crew (alias: s=squads,
// sm=squad_members, ds=dance_sessions):
//   - crew permanente: solo las sesiones que EMPEZARON después de que la persona se unió a esa crew. No cuenta el
//     histórico anterior. Una sesión es una fila por (persona, evento) que acumula pasos, así que si la persona
//     ya estaba bailando cuando se unió, esa sesión no suma (no se pueden separar los pasos de antes y de después).
//   - crew temporal: únicamente las sesiones de su evento.
//
// Los pasos de eventos de prueba (events.test_only) no suman en ninguna crew.
const crewStepsScope = `(CASE WHEN s.type = 'temporary'
		THEN ds.event_id = s.event_id
		ELSE ds.start_time >= (COALESCE(sm.joined_at, s.created_at, TIMESTAMP '-infinity') AT TIME ZONE 'UTC') END
		AND NOT EXISTS (SELECT 1 FROM events te WHERE te.id = ds.event_id AND te.test_only))`

// InitSchema está congelado: es parte de la migración 1 (migrations/baseline.go). No editar;
// un cambio de esquema nuevo va en un archivo de migrations/sql/.
func (r *danceRepository) InitSchema(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning dance/crew schema migration: %w", err)
	}
	defer tx.Rollback()

	statements := []string{
		`ALTER TABLE squads ALTER COLUMN expires_at DROP NOT NULL`,
		`ALTER TABLE squads ALTER COLUMN expires_at SET DEFAULT (NOW() + INTERVAL '100 years')`,
		`CREATE TABLE IF NOT EXISTS squad_events (
			squad_id UUID NOT NULL REFERENCES squads(id) ON DELETE CASCADE,
			event_id UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
			created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
			PRIMARY KEY (squad_id, event_id)
		)`,
		`CREATE INDEX IF NOT EXISTS squad_events_squad_idx ON squad_events (squad_id)`,
		`CREATE INDEX IF NOT EXISTS squads_type_created_idx ON squads (type, created_at DESC)`,
		// Visibilidad: las crews que ya existían quedan privadas (se entraba solo con invitación).
		`ALTER TABLE squads ADD COLUMN IF NOT EXISTS is_public BOOLEAN NOT NULL DEFAULT false`,
		`CREATE INDEX IF NOT EXISTS squads_public_idx ON squads (is_public) WHERE type = 'permanent'`,
		`UPDATE dance_sessions SET is_validated = true WHERE is_validated = false AND steps_count > 0`,
	}

	for _, stmt := range statements {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("applying dance/crew schema migration: %w", err)
		}
	}

	return tx.Commit()
}

// SaveDanceSession suma pasos a la única sesión de la persona en la fiesta, con dos topes que se
// aplican en la base (atómicos aunque lleguen dos sincronizaciones juntas):
//   - ritmo: no más de MaxDanceStepsPerMinute por minuto desde que llegaste (ver danceCountingStartSQL);
//   - total: no más de MaxDanceStepsPerSession por fiesta.
//
// El inicio y el fin los pone el servidor (tu llegada y NOW()), nunca el cliente. La llegada es la primera
// confirmación por geocerca (event_attendance.confirmed_at): los pasos de antes de llegar no cuentan.
// Lo que exceda los topes se descarta sin error: el cliente sigue funcionando y el ranking no se infla.
// Pasado el fin de la fiesta más DanceSyncGraceAfterEnd no se guarda nada y devuelve ports.ErrDanceEventClosed.
func (r *danceRepository) SaveDanceSession(ctx context.Context, session *domain.DanceSession) error {
	upsertQuery := `
		WITH ev AS (
			SELECT ` + danceCountingStartSQL + ` AS start_at
			FROM events e
			LEFT JOIN event_attendance a ON a.event_id = e.id AND a.user_id = $2::uuid
			WHERE e.id = $3::uuid AND ` + danceWindowOpenSQL("$9") + `
		)
		INSERT INTO dance_sessions (id, user_id, event_id, steps_count, start_time, end_time, is_validated, created_at)
		SELECT $1::uuid, $2::uuid, $3::uuid, LEAST($4::int, $8::int,
				GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (NOW() - ev.start_at)) / 60 * $7::int))::int),
			ev.start_at, NOW(), $5::boolean, $6::timestamptz
		FROM ev
		ON CONFLICT (user_id, event_id)
		DO UPDATE SET
			steps_count = LEAST(
				dance_sessions.steps_count + $4::int,
				GREATEST(dance_sessions.steps_count, $8::int),
				GREATEST(dance_sessions.steps_count,
					FLOOR(EXTRACT(EPOCH FROM (NOW() - COALESCE(dance_sessions.start_time, dance_sessions.created_at, NOW()))) / 60 * $7::int)::int)
			),
			end_time = NOW(),
			is_validated = dance_sessions.is_validated OR EXCLUDED.is_validated
	`
	result, err := r.db.ExecContext(ctx, upsertQuery,
		session.ID, session.UserID, session.EventID, session.StepsCount,
		session.IsValidated, session.CreatedAt, ports.MaxDanceStepsPerMinute, ports.MaxDanceStepsPerSession,
		fmt.Sprintf("%d seconds", int(ports.DanceSyncGraceAfterEnd.Seconds())))
	if err != nil {
		return fmt.Errorf("saving dance session: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("checking saved dance session: %w", err)
	}
	if affected == 0 {
		// El evento existe (el servicio ya lo buscó): lo que filtró la consulta es la ventana.
		return ports.ErrDanceEventClosed
	}
	return nil
}

func (r *danceRepository) CreatePermanentCrew(ctx context.Context, creatorID string, req ports.CreateCrewRequest) (map[string]interface{}, error) {
	if _, err := uuid.Parse(creatorID); err != nil {
		return nil, errors.New("invalid creator user ID")
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "Nueva Crew"
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin create crew tx: %w", err)
	}
	defer tx.Rollback()

	crewID := uuid.NewString()
	chatID := uuid.NewString()
	inviteCode := strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:8])
	now := time.Now().UTC()
	expiresAt := now.AddDate(100, 0, 0)

	var eventIDs []string
	seenEvents := make(map[string]bool)
	if req.EventID != nil && strings.TrimSpace(*req.EventID) != "" {
		eid := strings.TrimSpace(*req.EventID)
		if _, err := uuid.Parse(eid); err == nil {
			eventIDs = append(eventIDs, eid)
			seenEvents[eid] = true
		}
	}
	for _, rawID := range req.EventIDs {
		eid := strings.TrimSpace(rawID)
		if _, err := uuid.Parse(eid); err == nil && !seenEvents[eid] {
			eventIDs = append(eventIDs, eid)
			seenEvents[eid] = true
		}
	}

	var primaryEventID interface{}
	if len(eventIDs) > 0 {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events e WHERE e.id = $1::uuid AND `+eventNotTestSQL+`)`, eventIDs[0]).Scan(&exists); err == nil && exists {
			primaryEventID = eventIDs[0]
		}
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO squads (id, event_id, name, chat_room_id, status, created_at, expires_at, type, invite_code, is_public)
		VALUES ($1::uuid, $2::uuid, $3, $4::uuid, 'active', $5, $6, 'permanent', $7, $8)
	`, crewID, primaryEventID, name, chatID, now, expiresAt, inviteCode, req.IsPublic)
	if err != nil {
		return nil, fmt.Errorf("inserting permanent crew: %w", err)
	}

	// Insert creator as host
	_, err = tx.ExecContext(ctx, `
		INSERT INTO squad_members (squad_id, user_id, role, has_ticket, joined_at)
		VALUES ($1::uuid, $2::uuid, 'host', false, $3)
		ON CONFLICT (squad_id, user_id) DO NOTHING
	`, crewID, creatorID, now)
	if err != nil {
		return nil, fmt.Errorf("inserting crew creator member: %w", err)
	}

	// Insert invited members (only valid existing users)
	for _, memberID := range req.MemberIDs {
		mid := strings.TrimSpace(memberID)
		if mid == "" || mid == creatorID {
			continue
		}
		if _, err := uuid.Parse(mid); err != nil {
			continue
		}
		if _, err := addCrewMemberTx(ctx, tx, crewID, creatorID, mid, now); err != nil {
			return nil, err
		}
	}

	// Create group chat and participants for the crew
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO chats (id, type, last_message, created_at, updated_at)
		VALUES ($1::uuid, 'CREWS', '', $2, $2)
		ON CONFLICT (id) DO NOTHING
	`, chatID, now); err != nil {
		return nil, fmt.Errorf("creating crew chat: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO chat_participants (chat_id, user_id, joined_at)
		SELECT $1::uuid, user_id, joined_at
		FROM squad_members
		WHERE squad_id = $2::uuid
		ON CONFLICT DO NOTHING
	`, chatID, crewID); err != nil {
		return nil, fmt.Errorf("adding crew chat participants: %w", err)
	}

	// Link associated events if provided
	for _, eid := range eventIDs {
		_, _ = tx.ExecContext(ctx, `
			INSERT INTO squad_events (squad_id, event_id, created_at)
			SELECT $1::uuid, e.id, $3
			FROM events e
			WHERE e.id = $2::uuid AND `+eventNotTestSQL+`
			ON CONFLICT (squad_id, event_id) DO NOTHING
		`, crewID, eid, now)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing create crew tx: %w", err)
	}

	return r.GetCrewByID(ctx, crewID)
}

// crewHostNotBlockedSQL: quien administra la crew y $2 no se bloquearon. A quien tiene un bloqueo se le responde igual
// que si la crew no existiera, para no revelarlo (como en addCrewMemberTx y en las crews temporales).
const crewHostNotBlockedSQL = `NOT EXISTS (
			SELECT 1 FROM squad_members h
			JOIN user_blocks b ON (b.blocker_id = h.user_id AND b.blocked_id = $2::uuid) OR (b.blocker_id = $2::uuid AND b.blocked_id = h.user_id)
			WHERE h.squad_id = squads.id AND h.role = 'host')`

// JoinPermanentCrew mete al usuario en la crew dueña de ese código de invitación. Solo vale el código:
// conocer el id de una crew no alcanza para entrar (el código se puede regenerar para anular un link).
func (r *danceRepository) JoinPermanentCrew(ctx context.Context, userID, codeOrID string) (map[string]interface{}, error) {
	if _, err := uuid.Parse(userID); err != nil {
		return nil, errors.New("invalid user ID")
	}
	cleanCode := strings.TrimSpace(codeOrID)
	if cleanCode == "" {
		return nil, errors.New("invite code is required")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin join crew tx: %w", err)
	}
	defer tx.Rollback()

	var squadID string
	var chatRoomID sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT id::text, COALESCE(chat_room_id::text, '')
		FROM squads
		WHERE type = 'permanent' AND COALESCE(invite_code, '') <> '' AND UPPER(invite_code) = UPPER($1)
		  AND `+crewHostNotBlockedSQL+`
		LIMIT 1
	`, cleanCode, userID).Scan(&squadID, &chatRoomID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("finding crew to join: %w", err)
	}

	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO squad_members (squad_id, user_id, role, has_ticket, joined_at)
		VALUES ($1::uuid, $2::uuid, 'member', false, $3)
		ON CONFLICT (squad_id, user_id) DO NOTHING
	`, squadID, userID, now); err != nil {
		return nil, fmt.Errorf("adding member to crew: %w", err)
	}

	if chatRoomID.Valid && chatRoomID.String != "" {
		_, _ = tx.ExecContext(ctx, `
			INSERT INTO chat_participants (chat_id, user_id, joined_at)
			VALUES ($1::uuid, $2::uuid, $3)
			ON CONFLICT DO NOTHING
		`, chatRoomID.String, userID, now)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing join crew tx: %w", err)
	}

	return r.GetCrewByID(ctx, squadID)
}

// JoinPublicCrew suma al usuario a una crew pública (y a su chat) sin código. Si la crew no existe o es
// privada devuelve sql.ErrNoRows: a una privada solo se entra con el link de invitación.
func (r *danceRepository) JoinPublicCrew(ctx context.Context, userID, squadID string) (map[string]interface{}, error) {
	if _, err := uuid.Parse(userID); err != nil {
		return nil, errors.New("invalid user ID")
	}
	if _, err := uuid.Parse(squadID); err != nil {
		return nil, sql.ErrNoRows
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin join public crew tx: %w", err)
	}
	defer tx.Rollback()

	var chatRoomID sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(chat_room_id::text, '')
		FROM squads
		WHERE id = $1::uuid AND type = 'permanent' AND is_public = true
		  AND `+crewHostNotBlockedSQL+`
	`, squadID, userID).Scan(&chatRoomID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("finding public crew: %w", err)
	}

	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO squad_members (squad_id, user_id, role, has_ticket, joined_at)
		VALUES ($1::uuid, $2::uuid, 'member', false, $3)
		ON CONFLICT (squad_id, user_id) DO NOTHING
	`, squadID, userID, now); err != nil {
		return nil, fmt.Errorf("adding member to public crew: %w", err)
	}
	if chatRoomID.Valid && chatRoomID.String != "" {
		_, _ = tx.ExecContext(ctx, `
			INSERT INTO chat_participants (chat_id, user_id, joined_at)
			VALUES ($1::uuid, $2::uuid, $3)
			ON CONFLICT DO NOTHING
		`, chatRoomID.String, userID, now)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing join public crew tx: %w", err)
	}
	return r.GetCrewByID(ctx, squadID)
}

// SetCrewVisibility cambia la crew entre pública y privada. Solo el host (quien la creó).
func (r *danceRepository) SetCrewVisibility(ctx context.Context, squadID, userID string, isPublic bool) error {
	if _, err := uuid.Parse(squadID); err != nil {
		return sql.ErrNoRows
	}
	if _, err := uuid.Parse(userID); err != nil {
		return ports.ErrNotCrewHost
	}
	var exists, isHost bool
	err := r.db.QueryRowContext(ctx, `
		SELECT true, EXISTS(
			SELECT 1 FROM squad_members m WHERE m.squad_id = s.id AND m.user_id = $2::uuid AND m.role = 'host'
		)
		FROM squads s
		WHERE s.id = $1::uuid AND s.type = 'permanent'
	`, squadID, userID).Scan(&exists, &isHost)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sql.ErrNoRows
		}
		return fmt.Errorf("checking crew host: %w", err)
	}
	if !isHost {
		return ports.ErrNotCrewHost
	}
	if _, err := r.db.ExecContext(ctx, `UPDATE squads SET is_public = $2 WHERE id = $1::uuid`, squadID, isPublic); err != nil {
		return fmt.Errorf("updating crew visibility: %w", err)
	}
	return nil
}

// DeleteCrew borra una crew permanente o temporal. Solo el host (quien la creó); las del matcher por swipe
// (event_match) vencen solas y no se borran a mano. Va todo en una transacción: solicitudes, eventos asociados,
// integrantes, la crew y su chat (mensajes y participantes). Los borrados son explícitos porque en producción
// no todas las FK hacia squads/chats tienen ON DELETE CASCADE. Las sesiones de baile son de cada persona y no
// se tocan: el ranking de la crew se calcula a partir de ellas y simplemente deja de existir.
func (r *danceRepository) DeleteCrew(ctx context.Context, squadID, userID string) error {
	if _, err := uuid.Parse(squadID); err != nil {
		return sql.ErrNoRows
	}
	if _, err := uuid.Parse(userID); err != nil {
		return ports.ErrNotCrewHost
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete crew tx: %w", err)
	}
	defer tx.Rollback()

	var chatRoomID sql.NullString
	var isHost bool
	err = tx.QueryRowContext(ctx, `
		SELECT s.chat_room_id::text, EXISTS(
			SELECT 1 FROM squad_members m WHERE m.squad_id = s.id AND m.user_id = $2::uuid AND m.role = 'host'
		)
		FROM squads s
		WHERE s.id = $1::uuid AND COALESCE(s.type, 'permanent') IN ('permanent', 'temporary')
		FOR UPDATE OF s
	`, squadID, userID).Scan(&chatRoomID, &isHost)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sql.ErrNoRows
		}
		return fmt.Errorf("checking crew host: %w", err)
	}
	if !isHost {
		return ports.ErrNotCrewHost
	}

	statements := []string{
		`DELETE FROM crew_join_requests WHERE crew_id = $1::uuid`,
		`DELETE FROM squad_events WHERE squad_id = $1::uuid`,
		`DELETE FROM squad_members WHERE squad_id = $1::uuid`,
		`DELETE FROM squads WHERE id = $1::uuid`,
	}
	for _, stmt := range statements {
		if _, err := tx.ExecContext(ctx, stmt, squadID); err != nil {
			return fmt.Errorf("deleting crew: %w", err)
		}
	}
	if chatRoomID.Valid && chatRoomID.String != "" {
		chatStatements := []string{
			`DELETE FROM messages WHERE chat_id = $1::uuid`,
			`DELETE FROM chat_participants WHERE chat_id = $1::uuid`,
			`DELETE FROM chats WHERE id = $1::uuid`,
		}
		for _, stmt := range chatStatements {
			if _, err := tx.ExecContext(ctx, stmt, chatRoomID.String); err != nil {
				return fmt.Errorf("deleting crew chat: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing delete crew tx: %w", err)
	}
	return nil
}

func (r *danceRepository) AddCrewMembers(ctx context.Context, squadID string, memberIDs []string, actorUserID string) (map[string]interface{}, error) {
	if _, err := uuid.Parse(squadID); err != nil {
		return nil, errors.New("invalid crew ID")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin add crew members tx: %w", err)
	}
	defer tx.Rollback()

	var chatRoomID sql.NullString
	var crewType string
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(chat_room_id::text, ''), COALESCE(type, 'permanent')
		FROM squads
		WHERE id = $1::uuid
		LIMIT 1
	`, squadID).Scan(&chatRoomID, &crewType)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, sql.ErrNoRows
		}
		return nil, fmt.Errorf("finding crew to add members: %w", err)
	}
	// Las crews temporales solo admiten gente con solicitudes que aprueba el host.
	if crewType == domain.CrewTypeTemporary {
		return nil, domain.ErrTempCrewManaged
	}
	// Las del matcher se arman solas con quienes hicieron match: el otro no aceptó a nadie más.
	if crewType != "permanent" {
		return nil, sql.ErrNoRows
	}
	// Solo un miembro suma gente. Antes actorUserID no se usaba: cualquiera entraba (o metía a otros) en
	// cualquier crew, privada incluida, y la respuesta le devolvía el código de invitación.
	if err := requireCrewMemberTx(ctx, tx, squadID, actorUserID); err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	for _, rawID := range memberIDs {
		mid := strings.TrimSpace(rawID)
		if mid == "" {
			continue
		}
		if _, err := uuid.Parse(mid); err != nil {
			continue
		}
		added, err := addCrewMemberTx(ctx, tx, squadID, actorUserID, mid, now)
		if err != nil {
			return nil, err
		}
		if added && chatRoomID.Valid && chatRoomID.String != "" {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO chat_participants (chat_id, user_id, joined_at)
				VALUES ($1::uuid, $2::uuid, $3)
				ON CONFLICT DO NOTHING
			`, chatRoomID.String, mid, now); err != nil {
				return nil, fmt.Errorf("adding crew chat participant: %w", err)
			}
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing add crew members tx: %w", err)
	}

	return r.GetCrewByID(ctx, squadID)
}

// RemoveCrewMember saca a userID de una crew permanente o temporal, de su chat y de "Buscar a la crew". Lo pide la
// propia persona (salir) o el host. El host no se puede ir: borra la crew.
func (r *danceRepository) RemoveCrewMember(ctx context.Context, squadID, userID, actorUserID string) error {
	for _, id := range []string{squadID, userID, actorUserID} {
		if _, err := uuid.Parse(id); err != nil {
			return ports.ErrNotCrewMember
		}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin remove crew member tx: %w", err)
	}
	defer tx.Rollback()

	var chatRoomID, role string
	var actorIsHost bool
	err = tx.QueryRowContext(ctx, `
		SELECT COALESCE(s.chat_room_id::text, ''), COALESCE(m.role, 'member'),
			EXISTS(SELECT 1 FROM squad_members a WHERE a.squad_id = s.id AND a.user_id = $3::uuid AND a.role = 'host')
		FROM squads s JOIN squad_members m ON m.squad_id = s.id AND m.user_id = $2::uuid
		WHERE s.id = $1::uuid AND COALESCE(s.type, 'permanent') IN ('permanent', 'temporary')
		FOR UPDATE OF s
	`, squadID, userID, actorUserID).Scan(&chatRoomID, &role, &actorIsHost)
	if errors.Is(err, sql.ErrNoRows) {
		return ports.ErrNotCrewMember
	}
	if err != nil {
		return fmt.Errorf("finding crew member: %w", err)
	}
	if userID != actorUserID && !actorIsHost {
		return ports.ErrNotCrewHost
	}
	if role == "host" {
		return ports.ErrCrewHostCannotLeave
	}
	if err := removeFromCrewTx(ctx, tx, squadID, userID); err != nil {
		return err
	}
	if chatRoomID != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM chat_participants WHERE chat_id = $1::uuid AND user_id = $2::uuid`, chatRoomID, userID); err != nil {
			return fmt.Errorf("removing crew chat participant: %w", err)
		}
	}
	// A quien sacó el host no le puede seguir sirviendo el link de invitación.
	if userID != actorUserID {
		if _, err := tx.ExecContext(ctx, `UPDATE squads SET invite_code = $2 WHERE id = $1::uuid AND COALESCE(type, 'permanent') = 'permanent'`, squadID, newCrewInviteCode()); err != nil {
			return fmt.Errorf("renewing invite code: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing remove crew member tx: %w", err)
	}
	return nil
}

// removeFromCrewTx borra la membresía y todo lo que esa persona compartía ahí en "Buscar a la crew".
func removeFromCrewTx(ctx context.Context, tx *sql.Tx, squadID, userID string) error {
	for _, stmt := range []string{
		`DELETE FROM crew_finder_locations WHERE squad_id = $1::uuid AND user_id = $2::uuid`,
		`DELETE FROM crew_finder_uwb_tokens WHERE squad_id = $1::uuid AND (from_user = $2::uuid OR to_user = $2::uuid)`,
		`DELETE FROM crew_finder_searching WHERE squad_id = $1::uuid AND (searcher_id = $2::uuid OR target_id = $2::uuid)`,
		`DELETE FROM crew_finder_auto_share WHERE squad_id = $1::uuid AND user_id = $2::uuid`,
		`DELETE FROM crew_finder_auto_share_optout WHERE squad_id = $1::uuid AND user_id = $2::uuid`,
		`DELETE FROM squad_members WHERE squad_id = $1::uuid AND user_id = $2::uuid`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, squadID, userID); err != nil {
			return fmt.Errorf("removing crew member: %w", err)
		}
	}
	return nil
}

func (r *danceRepository) CanViewCrew(ctx context.Context, squadID, viewerID string) (bool, error) {
	if _, err := uuid.Parse(squadID); err != nil {
		return false, nil
	}
	var visible bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM squads s WHERE s.id = $1::uuid AND (
			(s.type = 'temporary' AND EXISTS(SELECT 1 FROM squad_members hm JOIN users hu ON hu.id = hm.user_id
				WHERE hm.squad_id = s.id AND hm.role = 'host' AND `+tempCrewHostVisible("$2")+`)) OR (COALESCE(s.type, 'permanent') = 'permanent' AND s.is_public)
			OR EXISTS(SELECT 1 FROM squad_members m WHERE m.squad_id = s.id AND m.user_id = $2::uuid)))
	`, squadID, nullUUID(viewerID)).Scan(&visible)
	if err != nil {
		return false, fmt.Errorf("checking crew visibility: %w", err)
	}
	return visible, nil
}

// addCrewMemberTx suma a memberID a una crew permanente a pedido de actorID. Dice si quedó sumada recién ahora: una
// cuenta eliminada, alguien que ya estaba o una persona con un bloqueo (en cualquier sentido) con quien la suma se
// saltean sin error, para no revelar el bloqueo.
//
// Sumar a alguien no le pide permiso, así que si no sigue a quien la suma, "compartir con todas mis crews" no incluye
// a esta crew: si no, cualquiera recibía la ubicación de una persona con solo meterla en una crew propia.
func addCrewMemberTx(ctx context.Context, tx *sql.Tx, squadID, actorID, memberID string, now time.Time) (bool, error) {
	res, err := tx.ExecContext(ctx, `
		INSERT INTO squad_members (squad_id, user_id, role, has_ticket, joined_at)
		SELECT $1::uuid, u.id, 'member', false, $4
		FROM users u
		WHERE u.id = $2::uuid AND u.deleted_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM user_blocks b
			WHERE (b.blocker_id = $2::uuid AND b.blocked_id = $3::uuid) OR (b.blocker_id = $3::uuid AND b.blocked_id = $2::uuid))
		ON CONFLICT (squad_id, user_id) DO NOTHING
	`, squadID, memberID, actorID, now)
	if err != nil {
		return false, fmt.Errorf("inserting crew member %s: %w", memberID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("inserting crew member %s: %w", memberID, err)
	}
	if n == 0 {
		return false, nil
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO crew_finder_auto_share_optout (squad_id, user_id, added_by_other)
		SELECT $1::uuid, u.id, TRUE FROM users u
		WHERE u.id = $2::uuid AND NOT ($3::text = ANY(COALESCE(u.following, '{}'::text[])))
		ON CONFLICT (squad_id, user_id) DO UPDATE SET added_by_other = TRUE
	`, squadID, memberID, actorID); err != nil {
		return false, fmt.Errorf("keeping crew member %s out of auto share: %w", memberID, err)
	}
	return true, nil
}

// requireCrewMemberTx devuelve ports.ErrNotCrewMember si userID no es miembro de la crew.
func requireCrewMemberTx(ctx context.Context, tx *sql.Tx, squadID, userID string) error {
	if _, err := uuid.Parse(userID); err != nil {
		return ports.ErrNotCrewMember
	}
	var member bool
	if err := tx.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM squad_members WHERE squad_id = $1::uuid AND user_id = $2::uuid)
	`, squadID, userID).Scan(&member); err != nil {
		return fmt.Errorf("checking crew membership: %w", err)
	}
	if !member {
		return ports.ErrNotCrewMember
	}
	return nil
}

func (r *danceRepository) AddCrewEvent(ctx context.Context, squadID, eventID, userID string) error {
	if _, err := uuid.Parse(squadID); err != nil {
		return errors.New("invalid crew ID")
	}
	if _, err := uuid.Parse(eventID); err != nil {
		return errors.New("invalid event ID")
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM squads WHERE id = $1::uuid)`, squadID).Scan(&exists); err != nil || !exists {
		return sql.ErrNoRows
	}
	var crewType string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(type, 'permanent') FROM squads WHERE id = $1::uuid`, squadID).Scan(&crewType); err != nil {
		return err
	}
	if crewType == domain.CrewTypeTemporary {
		return domain.ErrTempCrewManaged
	}
	if crewType != "permanent" {
		return sql.ErrNoRows
	}
	if err := requireCrewMemberTx(ctx, tx, squadID, userID); err != nil {
		return err
	}
	// Un evento de prueba no se puede sumar a una crew (los eventos de crew son visibles para todos sus miembros).
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events e WHERE e.id = $1::uuid AND `+eventNotTestSQL+`)`, eventID).Scan(&exists); err != nil || !exists {
		return sql.ErrNoRows
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO squad_events (squad_id, event_id, created_at)
		VALUES ($1::uuid, $2::uuid, NOW())
		ON CONFLICT (squad_id, event_id) DO NOTHING
	`, squadID, eventID); err != nil {
		return err
	}

	_, _ = tx.ExecContext(ctx, `
		UPDATE squads SET event_id = COALESCE(event_id, $2::uuid) WHERE id = $1::uuid
	`, squadID, eventID)

	return tx.Commit()
}

func (r *danceRepository) GetCrewLeaderboardAllTime(ctx context.Context, squadID string) ([]map[string]interface{}, error) {
	if _, err := uuid.Parse(squadID); err != nil {
		return []map[string]interface{}{}, nil
	}

	query := `
		SELECT u.id, u.name, u.username, u.avatar_url, COALESCE(sm.role, 'member') as role,
		       COALESCE(SUM(ds.steps_count), 0) as total_steps
		FROM squad_members sm
		JOIN squads s ON s.id = sm.squad_id
		JOIN users u ON sm.user_id = u.id
		LEFT JOIN dance_sessions ds ON u.id = ds.user_id AND ` + crewStepsScope + `
		WHERE sm.squad_id = $1::uuid
		GROUP BY u.id, u.name, u.username, u.avatar_url, sm.role, sm.joined_at
		ORDER BY total_steps DESC, sm.joined_at ASC
	`
	rows, err := r.db.QueryContext(ctx, query, squadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	leaderboard := make([]map[string]interface{}, 0)
	for rows.Next() {
		var id, name, username, role string
		var avatarURL *string
		var totalSteps int
		if err := rows.Scan(&id, &name, &username, &avatarURL, &role, &totalSteps); err != nil {
			return nil, err
		}
		leaderboard = append(leaderboard, map[string]interface{}{
			"userId":    id,
			"name":      name,
			"username":  username,
			"avatarUrl": avatarURL,
			"role":      role,
			"steps":     totalSteps,
		})
	}
	return leaderboard, nil
}

func (r *danceRepository) GetCrewLeaderboardByEvent(ctx context.Context, squadID, eventID string) ([]map[string]interface{}, error) {
	if _, err := uuid.Parse(squadID); err != nil {
		return []map[string]interface{}{}, nil
	}
	if _, err := uuid.Parse(eventID); err != nil {
		return []map[string]interface{}{}, nil
	}

	query := `
		SELECT u.id, u.name, u.username, u.avatar_url, COALESCE(sm.role, 'member') as role,
		       COALESCE(SUM(ds.steps_count), 0) as total_steps
		FROM squad_members sm
		JOIN squads s ON s.id = sm.squad_id
		JOIN users u ON sm.user_id = u.id
		LEFT JOIN dance_sessions ds ON u.id = ds.user_id AND ds.event_id = $2::uuid AND ` + crewStepsScope + `
		WHERE sm.squad_id = $1::uuid
		GROUP BY u.id, u.name, u.username, u.avatar_url, sm.role, sm.joined_at
		ORDER BY total_steps DESC, sm.joined_at ASC
	`
	rows, err := r.db.QueryContext(ctx, query, squadID, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	leaderboard := make([]map[string]interface{}, 0)
	for rows.Next() {
		var id, name, username, role string
		var avatarURL *string
		var totalSteps int
		if err := rows.Scan(&id, &name, &username, &avatarURL, &role, &totalSteps); err != nil {
			return nil, err
		}
		leaderboard = append(leaderboard, map[string]interface{}{
			"userId":    id,
			"name":      name,
			"username":  username,
			"avatarUrl": avatarURL,
			"role":      role,
			"steps":     totalSteps,
		})
	}
	return leaderboard, nil
}

// CountCrewNightsWithSteps cuenta los eventos distintos en los que algún integrante sumó pasos que cuentan para
// la crew (crewStepsScope): así "N noches con la crew" coincide con el ranking general.
func (r *danceRepository) CountCrewNightsWithSteps(ctx context.Context, squadID string) (int, error) {
	if _, err := uuid.Parse(squadID); err != nil {
		return 0, nil
	}
	var nights int
	err := r.db.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT ds.event_id)
		FROM squad_members sm
		JOIN squads s ON s.id = sm.squad_id
		JOIN dance_sessions ds ON ds.user_id = sm.user_id AND `+crewStepsScope+`
		WHERE sm.squad_id = $1::uuid AND ds.event_id IS NOT NULL AND ds.steps_count > 0
	`, squadID).Scan(&nights)
	if err != nil {
		return 0, fmt.Errorf("counting crew nights with steps: %w", err)
	}
	return nights, nil
}

func (r *danceRepository) GetUserCrews(ctx context.Context, userID string) ([]map[string]interface{}, error) {
	if _, err := uuid.Parse(userID); err != nil {
		return []map[string]interface{}{}, nil
	}

	// crew_steps se calcula solo para las crews permanentes de esta persona: antes sumaba los pasos de todos los
	// miembros de todas las crews (incluidas temporales y del matcher) en cada pedido.
	query := `
		WITH my_crews AS (
			SELECT s.id
			FROM squads s
			JOIN squad_members mine ON mine.squad_id = s.id AND mine.user_id = $1::uuid
			WHERE s.type = 'permanent'
		),
		crew_steps AS (
			SELECT sm.squad_id, sm.user_id, COALESCE(SUM(ds.steps_count), 0) as total_steps
			FROM squad_members sm
			JOIN squads s ON s.id = sm.squad_id
			LEFT JOIN dance_sessions ds ON ds.user_id = sm.user_id AND ` + crewStepsScope + `
			WHERE sm.squad_id IN (SELECT id FROM my_crews)
			GROUP BY sm.squad_id, sm.user_id
		),
		crew_ranks AS (
			SELECT squad_id, user_id, total_steps,
				RANK() OVER (PARTITION BY squad_id ORDER BY total_steps DESC) as rank
			FROM crew_steps
		),
		crew_totals AS (
			SELECT squad_id,
				COALESCE(MAX(total_steps), 0) as top_steps,
				COALESCE(SUM(total_steps), 0) as crew_total_steps
			FROM crew_steps
			GROUP BY squad_id
		)
		SELECT s.id, s.name, COALESCE(s.type, 'permanent'), s.invite_code, s.status,
		       COALESCE(s.chat_room_id::text, ''), COALESCE(s.is_public, false),
		       (SELECT COUNT(*) FROM squad_members WHERE squad_id = s.id) as member_count,
		       COALESCE(ct.top_steps, 0) as top_steps,
		       COALESCE(ct.crew_total_steps, 0) as total_steps,
		       COALESCE(cr.rank, 0) as user_rank,
		       COALESCE((
		           SELECT jsonb_agg(
		               jsonb_build_object(
		                   'userId', u.id,
		                   'name', u.name,
		                   'username', u.username,
		                   'avatarUrl', u.avatar_url,
		                   'role', COALESCE(m.role, 'member')
		               ) ORDER BY m.joined_at ASC
		           )
		           FROM squad_members m
		           JOIN users u ON u.id = m.user_id
		           WHERE m.squad_id = s.id
		       ), '[]'::jsonb) as members_json
		FROM squads s
		JOIN squad_members sm ON sm.squad_id = s.id AND sm.user_id = $1::uuid
		LEFT JOIN crew_totals ct ON ct.squad_id = s.id
		LEFT JOIN crew_ranks cr ON cr.squad_id = s.id AND cr.user_id = $1::uuid
		WHERE s.type = 'permanent'
		ORDER BY s.created_at DESC
	`
	rows, err := r.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	crews := make([]map[string]interface{}, 0)
	for rows.Next() {
		var id, name, crewType, status, chatRoomID string
		var inviteCode *string
		var isPublic bool
		var memberCount, topSteps, totalSteps, userRank int
		var membersBytes []byte
		if err := rows.Scan(&id, &name, &crewType, &inviteCode, &status, &chatRoomID, &isPublic, &memberCount, &topSteps, &totalSteps, &userRank, &membersBytes); err != nil {
			return nil, err
		}
		var members []map[string]interface{}
		_ = json.Unmarshal(membersBytes, &members)

		crews = append(crews, map[string]interface{}{
			"id":          id,
			"name":        name,
			"type":        crewType,
			"inviteCode":  inviteCode,
			"status":      status,
			"chatRoomId":  chatRoomID,
			"isPublic":    isPublic,
			"memberCount": memberCount,
			"topSteps":    topSteps,
			"totalSteps":  totalSteps,
			"userRank":    userRank,
			"members":     members,
		})
	}
	return crews, nil
}

func (r *danceRepository) GetAllCrews(ctx context.Context) ([]map[string]interface{}, error) {
	// crew_steps se calcula solo para las crews que se listan (permanentes y públicas), no para todas.
	query := `
		WITH crew_steps AS (
			SELECT sm.squad_id, sm.user_id, COALESCE(SUM(ds.steps_count), 0) as total_steps
			FROM squad_members sm
			JOIN squads s ON s.id = sm.squad_id
			LEFT JOIN dance_sessions ds ON ds.user_id = sm.user_id AND ` + crewStepsScope + `
			WHERE s.type = 'permanent' AND s.is_public = true
			GROUP BY sm.squad_id, sm.user_id
		),
		crew_totals AS (
			SELECT squad_id,
				COALESCE(MAX(total_steps), 0) as top_steps,
				COALESCE(SUM(total_steps), 0) as crew_total_steps
			FROM crew_steps
			GROUP BY squad_id
		)
		SELECT s.id, s.name, COALESCE(s.type, 'permanent'), s.invite_code, s.status,
		       COALESCE(s.chat_room_id::text, ''), COALESCE(s.is_public, false),
		       (SELECT COUNT(*) FROM squad_members WHERE squad_id = s.id) as member_count,
		       COALESCE(ct.top_steps, 0) as top_steps,
		       COALESCE(ct.crew_total_steps, 0) as total_steps,
		       0 as user_rank,
		       COALESCE((
		           SELECT jsonb_agg(
		               jsonb_build_object(
		                   'userId', u.id,
		                   'name', u.name,
		                   'username', u.username,
		                   'avatarUrl', u.avatar_url,
		                   'role', COALESCE(m.role, 'member')
		               ) ORDER BY m.joined_at ASC
		           )
		           FROM squad_members m
		           JOIN users u ON u.id = m.user_id
		           WHERE m.squad_id = s.id
		       ), '[]'::jsonb) as members_json
		FROM squads s
		LEFT JOIN crew_totals ct ON ct.squad_id = s.id
		WHERE s.type = 'permanent' AND s.is_public = true
		ORDER BY COALESCE(ct.crew_total_steps, 0) DESC, s.created_at DESC
		LIMIT 200
	`
	rows, err := r.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	crews := make([]map[string]interface{}, 0)
	for rows.Next() {
		var id, name, crewType, status, chatRoomID string
		var inviteCode *string
		var isPublic bool
		var memberCount, topSteps, totalSteps, userRank int
		var membersBytes []byte
		if err := rows.Scan(&id, &name, &crewType, &inviteCode, &status, &chatRoomID, &isPublic, &memberCount, &topSteps, &totalSteps, &userRank, &membersBytes); err != nil {
			return nil, err
		}
		var members []map[string]interface{}
		_ = json.Unmarshal(membersBytes, &members)

		crews = append(crews, map[string]interface{}{
			"id":          id,
			"name":        name,
			"type":        crewType,
			"inviteCode":  inviteCode,
			"status":      status,
			"chatRoomId":  chatRoomID,
			"isPublic":    isPublic,
			"memberCount": memberCount,
			"topSteps":    topSteps,
			"totalSteps":  totalSteps,
			"userRank":    userRank,
			"members":     members,
		})
	}
	return crews, nil
}

func (r *danceRepository) GetUserDanceSessions(ctx context.Context, userID string) ([]map[string]interface{}, error) {
	query := `
		SELECT ds.id, ds.event_id, e.title, ds.steps_count, 
		       ds.start_time, ds.end_time, ds.is_validated
		FROM dance_sessions ds
		JOIN events e ON e.id = ds.event_id
		WHERE ds.user_id = $1
		ORDER BY ds.start_time DESC
	`
	rows, err := r.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sessions []map[string]interface{}
	for rows.Next() {
		var id, eventID, title string
		var stepsCount int
		var startTime, endTime string
		var isValidated bool
		if err := rows.Scan(&id, &eventID, &title, &stepsCount, &startTime, &endTime, &isValidated); err != nil {
			return nil, err
		}
		sessions = append(sessions, map[string]interface{}{
			"id":          id,
			"eventId":     eventID,
			"eventTitle":  title,
			"stepsCount":  stepsCount,
			"startTime":   startTime,
			"endTime":     endTime,
			"isValidated": isValidated,
		})
	}
	return sessions, nil
}

func (r *danceRepository) GetCrewByID(ctx context.Context, squadID string) (map[string]interface{}, error) {
	if _, err := uuid.Parse(squadID); err != nil {
		return nil, sql.ErrNoRows
	}

	query := `
		SELECT s.id, s.name, COALESCE(s.type, 'permanent'), s.invite_code, s.status,
		       COALESCE(s.chat_room_id::text, ''), COALESCE(s.is_public, false),
		       COUNT(sm.user_id) as member_count
		FROM squads s
		LEFT JOIN squad_members sm ON sm.squad_id = s.id
		WHERE s.id = $1::uuid
		GROUP BY s.id, s.name, s.type, s.invite_code, s.status, s.chat_room_id, s.is_public
	`
	var id, name, crewType, status, chatRoomID string
	var inviteCode *string
	var isPublic bool
	var memberCount int
	err := r.db.QueryRowContext(ctx, query, squadID).Scan(&id, &name, &crewType, &inviteCode, &status, &chatRoomID, &isPublic, &memberCount)
	if err != nil {
		return nil, err
	}

	leaderboardAllTime, err := r.GetCrewLeaderboardAllTime(ctx, squadID)
	if err != nil {
		leaderboardAllTime = []map[string]interface{}{}
	}

	topSteps := 0
	totalSteps := 0
	for i, entry := range leaderboardAllTime {
		if steps, ok := entry["steps"].(int); ok {
			if i == 0 {
				topSteps = steps
			}
			totalSteps += steps
		}
	}

	events, err := r.GetCrewEvents(ctx, squadID)
	if err != nil {
		events = []map[string]interface{}{}
	}

	return map[string]interface{}{
		"id":                 id,
		"name":               name,
		"type":               crewType,
		"inviteCode":         inviteCode,
		"invite_code":        inviteCode,
		"status":             status,
		"chatRoomId":         chatRoomID,
		"isPublic":           isPublic,
		"memberCount":        memberCount,
		"topSteps":           topSteps,
		"totalSteps":         totalSteps,
		"members":            leaderboardAllTime,
		"leaderboardAllTime": leaderboardAllTime,
		"events":             events,
	}, nil
}

func (r *danceRepository) IsCrewMember(ctx context.Context, squadID, userID string) (bool, error) {
	if _, err := uuid.Parse(squadID); err != nil {
		return false, nil
	}
	if _, err := uuid.Parse(userID); err != nil {
		return false, nil
	}
	var member bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM squad_members WHERE squad_id = $1::uuid AND user_id = $2::uuid)`, squadID, userID).Scan(&member)
	return member, err
}

func newCrewInviteCode() string {
	return strings.ToUpper(strings.ReplaceAll(uuid.NewString(), "-", "")[:10])
}

// RegenerateCrewInviteCode crea un código nuevo para la crew; el anterior deja de funcionar al instante.
// Puede hacerlo cualquier miembro. Devuelve sql.ErrNoRows si la crew no existe o el usuario no es miembro.
func (r *danceRepository) RegenerateCrewInviteCode(ctx context.Context, squadID, userID string) (string, error) {
	member, err := r.IsCrewMember(ctx, squadID, userID)
	if err != nil {
		return "", fmt.Errorf("checking crew membership: %w", err)
	}
	if !member {
		return "", sql.ErrNoRows
	}
	for attempt := 0; attempt < 5; attempt++ {
		code := newCrewInviteCode()
		result, err := r.db.ExecContext(ctx, `
			UPDATE squads s SET invite_code = $1
			WHERE s.id = $2::uuid AND COALESCE(s.type, 'permanent') = 'permanent'
			  AND NOT EXISTS (SELECT 1 FROM squads o WHERE UPPER(o.invite_code) = $1)
		`, code, squadID)
		if err != nil {
			return "", fmt.Errorf("regenerating invite code: %w", err)
		}
		if n, _ := result.RowsAffected(); n == 1 {
			return code, nil
		}
		// 0 filas: la crew no es permanente o el código ya existía; si la crew existe se reintenta con otro código.
		var exists bool
		if err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM squads WHERE id = $1::uuid AND COALESCE(type, 'permanent') = 'permanent')`, squadID).Scan(&exists); err != nil || !exists {
			return "", sql.ErrNoRows
		}
	}
	return "", errors.New("could not generate a unique invite code")
}

// GetCrewInvitePreview devuelve lo mínimo para mostrar "te invitaron a esta crew" antes de unirse:
// nombre, cantidad de miembros y algunos miembros. No expone pasos, eventos ni el chat.
func (r *danceRepository) GetCrewInvitePreview(ctx context.Context, inviteCode, viewerID string) (map[string]interface{}, error) {
	code := strings.TrimSpace(inviteCode)
	if code == "" {
		return nil, sql.ErrNoRows
	}
	var id, name string
	var memberCount int
	err := r.db.QueryRowContext(ctx, `
		SELECT s.id::text, s.name, (SELECT COUNT(*) FROM squad_members sm WHERE sm.squad_id = s.id)
		FROM squads s
		WHERE COALESCE(s.type, 'permanent') = 'permanent' AND COALESCE(s.invite_code, '') <> '' AND UPPER(s.invite_code) = UPPER($1)
		LIMIT 1
	`, code).Scan(&id, &name, &memberCount)
	if err != nil {
		return nil, err
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT u.name, u.username, u.avatar_url
		FROM squad_members sm JOIN users u ON u.id = sm.user_id
		WHERE sm.squad_id = $1::uuid
		ORDER BY sm.joined_at ASC
		LIMIT 5
	`, id)
	if err != nil {
		return nil, fmt.Errorf("loading crew members preview: %w", err)
	}
	defer rows.Close()
	members := []map[string]interface{}{}
	for rows.Next() {
		var mName, mUsername string
		var avatar *string
		if err := rows.Scan(&mName, &mUsername, &avatar); err != nil {
			return nil, err
		}
		members = append(members, map[string]interface{}{"name": mName, "username": mUsername, "avatarUrl": avatar})
	}

	already, _ := r.IsCrewMember(ctx, id, viewerID)
	return map[string]interface{}{
		"crewId":        id,
		"name":          name,
		"memberCount":   memberCount,
		"members":       members,
		"alreadyMember": already,
	}, nil
}

func (r *danceRepository) GetCrewEvents(ctx context.Context, squadID string) ([]map[string]interface{}, error) {
	if _, err := uuid.Parse(squadID); err != nil {
		return []map[string]interface{}{}, nil
	}

	query := `
		WITH crew_event_ids AS (
			SELECT event_id FROM squad_events WHERE squad_id = $1::uuid
			UNION
			SELECT event_id FROM squads WHERE id = $1::uuid AND event_id IS NOT NULL
			UNION
			SELECT ds.event_id
			FROM dance_sessions ds
			JOIN squad_members sm ON ds.user_id = sm.user_id
			WHERE sm.squad_id = $1::uuid
			UNION
			SELECT er.event_id
			FROM event_rsvps er
			JOIN squad_members sm ON er.user_id = sm.user_id
			WHERE sm.squad_id = $1::uuid AND er.status = 'going'
		)
		SELECT e.id, e.title, e.date, e.location, e.price, e.cinematic_banner_url,
		       COALESCE((
		           -- Mismo alcance que el ranking (crewStepsScope): no suma pasos de antes de unirse.
		           SELECT SUM(ds.steps_count)
		           FROM dance_sessions ds
		           JOIN squad_members sm ON sm.user_id = ds.user_id
		           JOIN squads s ON s.id = sm.squad_id
		           WHERE sm.squad_id = $1::uuid AND ds.event_id = e.id AND ` + crewStepsScope + `
		       ), 0) AS crew_steps,
		       COALESCE((
		           SELECT COUNT(*)
		           FROM event_rsvps er
		           WHERE er.event_id = e.id AND er.status = 'going'
		       ), 0) AS going_count
		FROM events e
		JOIN crew_event_ids cei ON cei.event_id = e.id
		WHERE ` + eventNotTestSQL + `
		ORDER BY e.date DESC
	`
	rows, err := r.db.QueryContext(ctx, query, squadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	events := make([]map[string]interface{}, 0)
	for rows.Next() {
		var id, title, location string
		var date time.Time
		var price *float64
		var cinematicBannerURL *string
		var crewSteps, goingCount int
		if err := rows.Scan(&id, &title, &date, &location, &price, &cinematicBannerURL, &crewSteps, &goingCount); err != nil {
			return nil, err
		}

		var finalPrice float64
		if price != nil {
			finalPrice = *price
		}

		events = append(events, map[string]interface{}{
			"id":                 id,
			"title":              title,
			"date":               date.Format(time.RFC3339),
			"location":           location,
			"price":              finalPrice,
			"cinematicBannerUrl": cinematicBannerURL,
			"crewSteps":          crewSteps,
			"goingCount":         goingCount,
		})
	}
	return events, nil
}

func (r *danceRepository) RankingViewer(ctx context.Context, viewerID string) (following, blocked []string, err error) {
	err = r.db.QueryRowContext(ctx, `
		SELECT COALESCE(u.following, '{}'::text[]), ARRAY(
			SELECT CASE WHEN b.blocker_id = u.id THEN b.blocked_id ELSE b.blocker_id END::text
			FROM user_blocks b WHERE b.blocker_id = u.id OR b.blocked_id = u.id)
		FROM users u WHERE u.id = $1::uuid`, nullUUID(viewerID)).Scan(pq.Array(&following), pq.Array(&blocked))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("loading ranking viewer: %w", err)
	}
	return following, blocked, nil
}

func (r *danceRepository) GetEventLiveRanking(ctx context.Context, eventID string) (map[string]interface{}, error) {
	if _, err := uuid.Parse(eventID); err != nil {
		return map[string]interface{}{
			"eventId":         eventID,
			"totalDancers":    0,
			"activeDancers":   0,
			"totalEventSteps": 0,
			"data":            []map[string]interface{}{},
		}, nil
	}

	query := `
		WITH event_participants AS (
			SELECT user_id,
			       MIN(confirmed_at) AS joined_at,
			       BOOL_OR(departed_at IS NULL) AS in_venue
			FROM event_attendance
			WHERE event_id = $1::uuid
			GROUP BY user_id
			UNION
			SELECT user_id,
			       MIN(created_at) AS joined_at,
			       BOOL_OR(end_time >= NOW() - INTERVAL '45 minutes') AS in_venue
			FROM dance_sessions
			WHERE event_id = $1::uuid
			GROUP BY user_id
		),
		merged_participants AS (
			SELECT user_id,
			       MIN(joined_at) AS joined_at,
			       BOOL_OR(in_venue) AS is_active
			FROM event_participants
			GROUP BY user_id
		),
		user_event_steps AS (
			SELECT user_id,
			       COALESCE(SUM(steps_count), 0) AS steps,
			       MAX(end_time) AS last_sync
			FROM dance_sessions
			WHERE event_id = $1::uuid
			GROUP BY user_id
		)
		SELECT u.id,
		       u.name,
		       u.username,
		       u.avatar_url,
		       COALESCE(ues.steps, 0) AS steps,
		       COALESCE(mp.is_active, false) OR (ues.last_sync IS NOT NULL AND ues.last_sync >= NOW() - INTERVAL '45 minutes') AS is_active,
		       COALESCE(ues.last_sync, mp.joined_at, NOW()) AS updated_at,
		       COALESCE(u.is_private, false)
		FROM merged_participants mp
		JOIN users u ON u.id = mp.user_id AND u.suspended_at IS NULL AND u.deleted_at IS NULL
		LEFT JOIN user_event_steps ues ON ues.user_id = mp.user_id
		ORDER BY steps DESC, mp.joined_at ASC
	`
	rows, err := r.db.QueryContext(ctx, query, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	entries := make([]map[string]interface{}, 0)
	totalEventSteps := 0
	activeDancers := 0
	rank := 1

	for rows.Next() {
		var userID, name, username string
		var avatarURL *string
		var steps int
		var isActive, isPrivate bool
		var updatedAt time.Time
		if err := rows.Scan(&userID, &name, &username, &avatarURL, &steps, &isActive, &updatedAt, &isPrivate); err != nil {
			return nil, err
		}
		totalEventSteps += steps
		if isActive {
			activeDancers++
		}
		entries = append(entries, map[string]interface{}{
			"rank":      rank,
			"userId":    userID,
			"name":      name,
			"username":  username,
			"avatarUrl": avatarURL,
			"steps":     steps,
			"isActive":  isActive,
			"isPrivate": isPrivate,
			"updatedAt": updatedAt.Format(time.RFC3339),
		})
		rank++
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading live ranking: %w", err)
	}

	return map[string]interface{}{
		"eventId":         eventID,
		"totalDancers":    len(entries),
		"activeDancers":   activeDancers,
		"totalEventSteps": totalEventSteps,
		"data":            entries,
	}, nil
}
