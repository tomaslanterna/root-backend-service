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

// "Buscar a la crew" (migración 00010): crew_finder_locations y crew_finder_uwb_tokens. Ver domain/crew_finder.go.
type crewFinderRepository struct {
	db *sql.DB
}

func NewCrewFinderRepository(db *sql.DB) ports.CrewFinderRepository {
	return &crewFinderRepository{db: db}
}

// crewFinderBlockedSQL: hay un bloqueo en cualquier sentido entre `a` y `b` (expresiones uuid).
func crewFinderBlockedSQL(a, b string) string {
	return `EXISTS (SELECT 1 FROM user_blocks ub WHERE (ub.blocker_id = ` + a + ` AND ub.blocked_id = ` + b + `)
		OR (ub.blocker_id = ` + b + ` AND ub.blocked_id = ` + a + `))`
}

// crewFinderAutoSQL: si userCol comparte en las fiestas con squadCol. Por crew (crew_finder_auto_share) o para todas
// sus crews (crew_finder_auto_share_all) menos las que apagó a mano (crew_finder_auto_share_optout).
func crewFinderAutoSQL(squadCol, userCol string) string {
	return `(EXISTS(SELECT 1 FROM crew_finder_auto_share a WHERE a.squad_id = ` + squadCol + ` AND a.user_id = ` + userCol + `)
		OR (EXISTS(SELECT 1 FROM crew_finder_auto_share_all g WHERE g.user_id = ` + userCol + `)
			AND NOT EXISTS(SELECT 1 FROM crew_finder_auto_share_optout o WHERE o.squad_id = ` + squadCol + ` AND o.user_id = ` + userCol + `)))`
}

func (r *crewFinderRepository) isMember(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...interface{}) *sql.Row
}, crewID, userID string) (bool, error) {
	var member bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM squad_members WHERE squad_id = $1::uuid AND user_id = $2::uuid)`,
		uuidArg(crewID), uuidArg(userID)).Scan(&member)
	return member, err
}

func (r *crewFinderRepository) FinderMembers(ctx context.Context, crewID, viewerID string, locatedAfter, tokenAfter time.Time) ([]domain.CrewFinderMember, domain.CrewFinderViewer, error) {
	var (
		viewerMember bool
		viewer       domain.CrewFinderViewer
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM squad_members WHERE squad_id = $1::uuid AND user_id = $2::uuid),
		       EXISTS(SELECT 1 FROM crew_finder_locations WHERE squad_id = $1::uuid AND user_id = $2::uuid AND updated_at > $3),
		       `+crewFinderAutoSQL("$1::uuid", "$2::uuid"),
		uuidArg(crewID), uuidArg(viewerID), locatedAfter).Scan(&viewerMember, &viewer.Sharing, &viewer.AutoShare)
	if err != nil {
		return nil, viewer, fmt.Errorf("checking crew finder viewer: %w", err)
	}
	if !viewerMember {
		return nil, viewer, domain.ErrCrewFinderNotMember
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT u.id::text, COALESCE(u.name, ''), COALESCE(u.username, ''), u.avatar_url,
		       l.latitude, l.longitude, l.accuracy_m, l.located_at, l.updated_at, COALESCE(l.background, FALSE),
		       t.token,
		       `+crewFinderAutoSQL("sm.squad_id", "sm.user_id")+`,
		       (b.user_id IS NOT NULL AND `+crewFinderAutoSQL("sm.squad_id", "sm.user_id")+`),
		       EXISTS(SELECT 1 FROM crew_finder_searching s
		              WHERE s.squad_id = sm.squad_id AND s.searcher_id = sm.user_id AND s.target_id = $2::uuid
		                AND s.updated_at > NOW() - $6::interval)
		FROM squad_members sm
		JOIN users u ON u.id = sm.user_id
		LEFT JOIN crew_finder_locations l
		       ON l.squad_id = sm.squad_id AND l.user_id = sm.user_id AND l.updated_at > $3
		LEFT JOIN crew_finder_uwb_tokens t
		       ON t.squad_id = sm.squad_id AND t.from_user = sm.user_id AND t.to_user = $2::uuid
		      AND t.updated_at > CASE WHEN t.background THEN NOW() - $5::interval ELSE $4 END
		LEFT JOIN crew_finder_background b
		       ON b.user_id = sm.user_id AND b.updated_at > NOW() - $5::interval
		WHERE sm.squad_id = $1::uuid AND sm.user_id <> $2::uuid
		  AND NOT `+crewFinderBlockedSQL("$2::uuid", "sm.user_id")+`
		ORDER BY (l.updated_at IS NULL), l.updated_at DESC, LOWER(COALESCE(u.name, u.username, '')), u.id`,
		uuidArg(crewID), uuidArg(viewerID), locatedAfter, tokenAfter,
		pgInterval(domain.CrewFinderBackgroundWindow), pgInterval(domain.CrewFinderSearchingWindow))
	if err != nil {
		return nil, viewer, fmt.Errorf("listing crew finder members: %w", err)
	}
	defer rows.Close()
	members := []domain.CrewFinderMember{}
	for rows.Next() {
		var (
			m                   domain.CrewFinderMember
			avatar, token       sql.NullString
			lat, lng, accuracy  sql.NullFloat64
			locatedAt, lastSeen sql.NullTime
		)
		if err := rows.Scan(&m.UserID, &m.Name, &m.Username, &avatar, &lat, &lng, &accuracy, &locatedAt, &lastSeen, &m.SeenInBackground, &token, &m.AutoShare, &m.Reachable, &m.SearchingYou); err != nil {
			return nil, viewer, fmt.Errorf("scanning crew finder member: %w", err)
		}
		if avatar.Valid && avatar.String != "" {
			value := avatar.String
			m.AvatarURL = &value
		}
		if lastSeen.Valid {
			at := lastSeen.Time.UTC()
			m.LastSeenAt = &at
		}
		if lastSeen.Valid && lat.Valid && lng.Valid && accuracy.Valid && locatedAt.Valid {
			m.Location = &domain.CrewFinderLocation{Latitude: lat.Float64, Longitude: lng.Float64, Accuracy: accuracy.Float64, At: locatedAt.Time.UTC()}
		}
		if token.Valid && token.String != "" {
			value := token.String
			m.UWBToken = &value
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, viewer, fmt.Errorf("listing crew finder members: %w", err)
	}
	return members, viewer, nil
}

func (r *crewFinderRepository) ShareFinder(ctx context.Context, crewID, userID string, fix *domain.CrewFinderFix, tokens []domain.CrewFinderToken) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	member, err := r.isMember(ctx, tx, crewID, userID)
	if err != nil {
		return fmt.Errorf("checking crew finder member: %w", err)
	}
	if !member {
		return domain.ErrCrewFinderNotMember
	}
	// Lo vencido de la crew se borra acá: son pocas filas por crew y así no hace falta un job aparte.
	if _, err := tx.ExecContext(ctx, `DELETE FROM crew_finder_locations WHERE squad_id = $1::uuid AND updated_at < NOW() - $2::interval`,
		uuidArg(crewID), pgInterval(domain.CrewFinderLocationTTL)); err != nil {
		return fmt.Errorf("pruning crew finder locations: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM crew_finder_uwb_tokens WHERE squad_id = $1::uuid AND updated_at < NOW() - $2::interval`,
		uuidArg(crewID), pgInterval(10*domain.CrewFinderUWBTokenTTL)); err != nil {
		return fmt.Errorf("pruning crew finder tokens: %w", err)
	}

	if fix != nil {
		// Una lectura más vieja que la guardada no la pisa (llegan fuera de orden con mala señal).
		_, err = tx.ExecContext(ctx, `
			INSERT INTO crew_finder_locations (squad_id, user_id, latitude, longitude, accuracy_m, located_at, updated_at)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, NOW())
			`+crewFinderLocationUpsertSQL,
			uuidArg(crewID), uuidArg(userID), fix.Latitude, fix.Longitude, fix.Accuracy, fix.ObservedAt.UTC())
	} else {
		_, err = tx.ExecContext(ctx, `
			INSERT INTO crew_finder_locations (squad_id, user_id, updated_at) VALUES ($1::uuid, $2::uuid, NOW())
			ON CONFLICT (squad_id, user_id) DO UPDATE SET updated_at = NOW(), background = FALSE`,
			uuidArg(crewID), uuidArg(userID))
	}
	if err != nil {
		return fmt.Errorf("saving crew finder location: %w", err)
	}

	for _, token := range tokens {
		// Solo para integrantes de la misma crew; para otra persona no hace nada.
		_, err := tx.ExecContext(ctx, `
			INSERT INTO crew_finder_uwb_tokens (squad_id, from_user, to_user, token, updated_at, background)
			SELECT $1::uuid, $2::uuid, sm.user_id, $4, NOW(), FALSE
			FROM squad_members sm
			WHERE sm.squad_id = $1::uuid AND sm.user_id = $3::uuid AND sm.user_id <> $2::uuid
			ON CONFLICT (squad_id, from_user, to_user) DO UPDATE SET token = EXCLUDED.token, updated_at = NOW(), background = FALSE`,
			uuidArg(crewID), uuidArg(userID), uuidArg(token.ToUserID), token.Token)
		if err != nil {
			return fmt.Errorf("saving crew finder token: %w", err)
		}
	}
	return tx.Commit()
}

func (r *crewFinderRepository) StopFinder(ctx context.Context, crewID, userID string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM crew_finder_locations WHERE squad_id = $1::uuid AND user_id = $2::uuid`,
		uuidArg(crewID), uuidArg(userID)); err != nil {
		return fmt.Errorf("deleting crew finder location: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM crew_finder_uwb_tokens WHERE squad_id = $1::uuid AND (from_user = $2::uuid OR to_user = $2::uuid)`,
		uuidArg(crewID), uuidArg(userID)); err != nil {
		return fmt.Errorf("deleting crew finder tokens: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM crew_finder_searching WHERE squad_id = $1::uuid AND (searcher_id = $2::uuid OR target_id = $2::uuid)`,
		uuidArg(crewID), uuidArg(userID)); err != nil {
		return fmt.Errorf("deleting crew finder searching: %w", err)
	}
	return tx.Commit()
}

func (r *crewFinderRepository) PingTarget(ctx context.Context, crewID, actorID, targetID string) (string, error) {
	var (
		actorMember, targetAvailable bool
		actorName                    sql.NullString
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS(SELECT 1 FROM squad_members WHERE squad_id = $1::uuid AND user_id = $2::uuid),
		       EXISTS(SELECT 1 FROM squad_members WHERE squad_id = $1::uuid AND user_id = $3::uuid)
		         AND NOT `+crewFinderBlockedSQL("$2::uuid", "$3::uuid")+`,
		       (SELECT COALESCE(NULLIF(name, ''), username) FROM users WHERE id = $2::uuid)`,
		uuidArg(crewID), uuidArg(actorID), uuidArg(targetID)).Scan(&actorMember, &targetAvailable, &actorName)
	if errors.Is(err, sql.ErrNoRows) {
		return "", domain.ErrCrewFinderNotMember
	}
	if err != nil {
		return "", fmt.Errorf("checking crew finder ping: %w", err)
	}
	if !actorMember {
		return "", domain.ErrCrewFinderNotMember
	}
	if !targetAvailable {
		return "", domain.ErrCrewFinderPeer
	}
	return actorName.String, nil
}

// crewFinderLocationUpsertSQL: una lectura más vieja que la guardada no la pisa (llegan fuera de orden con mala
// señal), pero igual renueva updated_at. background es siempre el del último envío (la pantalla abierta o la app con
// el teléfono bloqueado, migración 00017).
const crewFinderLocationUpsertSQL = `ON CONFLICT (squad_id, user_id) DO UPDATE SET
	latitude   = CASE WHEN crew_finder_locations.located_at IS NULL OR EXCLUDED.located_at >= crew_finder_locations.located_at THEN EXCLUDED.latitude ELSE crew_finder_locations.latitude END,
	longitude  = CASE WHEN crew_finder_locations.located_at IS NULL OR EXCLUDED.located_at >= crew_finder_locations.located_at THEN EXCLUDED.longitude ELSE crew_finder_locations.longitude END,
	accuracy_m = CASE WHEN crew_finder_locations.located_at IS NULL OR EXCLUDED.located_at >= crew_finder_locations.located_at THEN EXCLUDED.accuracy_m ELSE crew_finder_locations.accuracy_m END,
	located_at = GREATEST(crew_finder_locations.located_at, EXCLUDED.located_at),
	updated_at = NOW(),
	background = EXCLUDED.background`

func (r *crewFinderRepository) SetAutoShare(ctx context.Context, crewID, userID string, enabled bool) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	member, err := r.isMember(ctx, tx, crewID, userID)
	if err != nil {
		return fmt.Errorf("checking crew finder member: %w", err)
	}
	if !member {
		return domain.ErrCrewFinderNotMember
	}
	if enabled {
		_, err = tx.ExecContext(ctx, `INSERT INTO crew_finder_auto_share (squad_id, user_id) VALUES ($1::uuid, $2::uuid) ON CONFLICT DO NOTHING`,
			uuidArg(crewID), uuidArg(userID))
		if err != nil {
			return fmt.Errorf("enabling crew finder auto share: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM crew_finder_auto_share_optout WHERE squad_id = $1::uuid AND user_id = $2::uuid`,
			uuidArg(crewID), uuidArg(userID)); err != nil {
			return fmt.Errorf("clearing crew finder auto share opt-out: %w", err)
		}
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM crew_finder_auto_share WHERE squad_id = $1::uuid AND user_id = $2::uuid`,
		uuidArg(crewID), uuidArg(userID)); err != nil {
		return fmt.Errorf("disabling crew finder auto share: %w", err)
	}
	// Con "todas mis crews" activado, apagarla acá la deja afuera (y no se vuelve a prender sola).
	if _, err := tx.ExecContext(ctx, `INSERT INTO crew_finder_auto_share_optout (squad_id, user_id) VALUES ($1::uuid, $2::uuid) ON CONFLICT DO NOTHING`,
		uuidArg(crewID), uuidArg(userID)); err != nil {
		return fmt.Errorf("adding crew finder auto share opt-out: %w", err)
	}
	// Apagarlo deja de mostrar la ubicación en el acto, como "Dejar de compartir".
	if _, err := tx.ExecContext(ctx, `DELETE FROM crew_finder_locations WHERE squad_id = $1::uuid AND user_id = $2::uuid`,
		uuidArg(crewID), uuidArg(userID)); err != nil {
		return fmt.Errorf("deleting crew finder location: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM crew_finder_uwb_tokens WHERE squad_id = $1::uuid AND (from_user = $2::uuid OR to_user = $2::uuid)`,
		uuidArg(crewID), uuidArg(userID)); err != nil {
		return fmt.Errorf("deleting crew finder tokens: %w", err)
	}
	return tx.Commit()
}

func (r *crewFinderRepository) AutoShareFix(ctx context.Context, userID string, fix domain.CrewFinderFix, lead, tail time.Duration) (int, error) {
	// Solo crews de las que sigue siendo parte y solo si tiene una fiesta con "voy" en la ventana (viaje + fiesta).
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO crew_finder_locations (squad_id, user_id, latitude, longitude, accuracy_m, located_at, updated_at)
		SELECT sm.squad_id, sm.user_id, $2, $3, $4, $5, NOW()
		FROM squad_members sm
		WHERE sm.user_id = $1::uuid
		  AND `+crewFinderAutoSQL("sm.squad_id", "sm.user_id")+`
		  AND EXISTS (
			SELECT 1 FROM event_rsvps er JOIN events e ON e.id = er.event_id
			WHERE er.user_id = $1::uuid AND er.status = 'going'
			  AND NOW() >= `+danceEventStartSQL+` - $6::interval
			  AND NOW() <= `+danceEventEndSQL+` + $7::interval)
		`+crewFinderLocationUpsertSQL,
		uuidArg(userID), fix.Latitude, fix.Longitude, fix.Accuracy, fix.ObservedAt.UTC(), pgInterval(lead), pgInterval(tail))
	if err != nil {
		return 0, fmt.Errorf("auto sharing crew finder location: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("auto sharing crew finder location: %w", err)
	}
	return int(n), nil
}

func (r *crewFinderRepository) GlobalAutoShare(ctx context.Context, userID string) (bool, error) {
	var enabled bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM crew_finder_auto_share_all WHERE user_id = $1::uuid)`,
		uuidArg(userID)).Scan(&enabled)
	if err != nil {
		return false, fmt.Errorf("reading crew finder global auto share: %w", err)
	}
	return enabled, nil
}

func (r *crewFinderRepository) SetGlobalAutoShare(ctx context.Context, userID string, enabled bool) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Activar o apagar para todas empieza de cero: se olvidan las crews apagadas a mano. Las crews donde te sumó
	// alguien que no seguís siguen afuera: esas se activan de a una (SetAutoShare).
	if _, err := tx.ExecContext(ctx, `DELETE FROM crew_finder_auto_share_optout WHERE user_id = $1::uuid AND NOT added_by_other`, uuidArg(userID)); err != nil {
		return fmt.Errorf("clearing crew finder auto share opt-outs: %w", err)
	}
	if enabled {
		if _, err := tx.ExecContext(ctx, `INSERT INTO crew_finder_auto_share_all (user_id) VALUES ($1::uuid) ON CONFLICT DO NOTHING`,
			uuidArg(userID)); err != nil {
			return fmt.Errorf("enabling crew finder global auto share: %w", err)
		}
		return tx.Commit()
	}
	// Apagarlo deja de compartir en todas las crews en el acto.
	for _, q := range []string{
		`DELETE FROM crew_finder_auto_share_all WHERE user_id = $1::uuid`,
		`DELETE FROM crew_finder_auto_share WHERE user_id = $1::uuid`,
		`DELETE FROM crew_finder_locations WHERE user_id = $1::uuid`,
		`DELETE FROM crew_finder_uwb_tokens WHERE from_user = $1::uuid OR to_user = $1::uuid`,
		`DELETE FROM crew_finder_searching WHERE searcher_id = $1::uuid OR target_id = $1::uuid`,
		`DELETE FROM crew_finder_background WHERE user_id = $1::uuid`,
	} {
		if _, err := tx.ExecContext(ctx, q, uuidArg(userID)); err != nil {
			return fmt.Errorf("disabling crew finder global auto share: %w", err)
		}
	}
	return tx.Commit()
}

// pgInterval pasa una duración como intervalo de PostgreSQL ("1800 seconds").
func pgInterval(d time.Duration) string {
	return fmt.Sprintf("%d milliseconds", d.Milliseconds())
}
