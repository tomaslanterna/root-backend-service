package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"root-backend-service/internal/core/domain"
)

// "Buscar a la crew" con el teléfono bloqueado (migración 00014). Ver domain/crew_finder_background.go.

func (r *crewFinderRepository) SetSearching(ctx context.Context, crewID, userID, targetID string) error {
	if targetID == "" {
		if _, err := r.db.ExecContext(ctx, `DELETE FROM crew_finder_searching WHERE squad_id = $1::uuid AND searcher_id = $2::uuid`,
			uuidArg(crewID), uuidArg(userID)); err != nil {
			return fmt.Errorf("clearing crew finder searching: %w", err)
		}
		return nil
	}
	// Solo si los dos son de la crew; si no, no hace nada (igual que los tokens).
	_, err := r.db.ExecContext(ctx, `
		INSERT INTO crew_finder_searching (squad_id, searcher_id, target_id, updated_at)
		SELECT $1::uuid, $2::uuid, sm.user_id, NOW()
		FROM squad_members sm
		WHERE sm.squad_id = $1::uuid AND sm.user_id = $3::uuid AND sm.user_id <> $2::uuid
		  AND EXISTS(SELECT 1 FROM squad_members me WHERE me.squad_id = $1::uuid AND me.user_id = $2::uuid)
		ON CONFLICT (squad_id, searcher_id) DO UPDATE SET target_id = EXCLUDED.target_id, updated_at = NOW()`,
		uuidArg(crewID), uuidArg(userID), uuidArg(targetID))
	if err != nil {
		return fmt.Errorf("saving crew finder searching: %w", err)
	}
	return nil
}

func (r *crewFinderRepository) BackgroundShare(ctx context.Context, userID string, fix *domain.CrewFinderFix, tokens []domain.CrewFinderToken, lead, tail time.Duration) (*domain.CrewFinderBackgroundState, error) {
	state := &domain.CrewFinderBackgroundState{}
	// La fiesta con "voy" en la ventana (viaje + fiesta + un rato después) y si comparte en alguna crew.
	var (
		until     sql.NullTime
		autoCrews bool
	)
	err := r.db.QueryRowContext(ctx, `
		SELECT (SELECT MAX(`+danceEventEndSQL+` + $3::interval)
		        FROM event_rsvps er JOIN events e ON e.id = er.event_id
		        WHERE er.user_id = $1::uuid AND er.status = 'going'
		          AND NOW() >= `+danceEventStartSQL+` - $2::interval
		          AND NOW() <= `+danceEventEndSQL+` + $3::interval),
		       EXISTS(SELECT 1 FROM squad_members sm WHERE sm.user_id = $1::uuid AND `+crewFinderAutoSQL("sm.squad_id", "sm.user_id")+`)`,
		uuidArg(userID), pgInterval(lead), pgInterval(tail)).Scan(&until, &autoCrews)
	if err != nil {
		return nil, fmt.Errorf("checking crew finder background window: %w", err)
	}
	if !until.Valid || !autoCrews {
		return state, nil
	}
	at := until.Time.UTC()
	state.Active = true
	state.Until = &at

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO crew_finder_background (user_id, updated_at) VALUES ($1::uuid, NOW())
		ON CONFLICT (user_id) DO UPDATE SET updated_at = NOW()`, uuidArg(userID)); err != nil {
		return nil, fmt.Errorf("saving crew finder background: %w", err)
	}
	if fix != nil {
		// La lectura de GPS con el teléfono bloqueado (00017), en las crews donde comparte en las fiestas. Marcada como
		// de segundo plano: la crew la ve, pero no como pantalla abierta.
		res, err := tx.ExecContext(ctx, `
			INSERT INTO crew_finder_locations (squad_id, user_id, latitude, longitude, accuracy_m, located_at, updated_at, background)
			SELECT sm.squad_id, sm.user_id, $2, $3, $4, $5, NOW(), TRUE
			FROM squad_members sm
			WHERE sm.user_id = $1::uuid AND `+crewFinderAutoSQL("sm.squad_id", "sm.user_id")+`
			`+crewFinderLocationUpsertSQL,
			uuidArg(userID), fix.Latitude, fix.Longitude, fix.Accuracy, fix.ObservedAt.UTC())
		if err != nil {
			return nil, fmt.Errorf("saving crew finder background location: %w", err)
		}
		if n, err := res.RowsAffected(); err == nil && n > 0 {
			state.LocationSaved = true
		}
	}
	for _, token := range tokens {
		// En cada crew que comparten y donde userID comparte en las fiestas; para otra persona no hace nada.
		_, err := tx.ExecContext(ctx, `
			INSERT INTO crew_finder_uwb_tokens (squad_id, from_user, to_user, token, updated_at, background)
			SELECT me.squad_id, me.user_id, sm.user_id, $3, NOW(), TRUE
			FROM squad_members me
			JOIN squad_members sm ON sm.squad_id = me.squad_id AND sm.user_id = $2::uuid AND sm.user_id <> me.user_id
			WHERE me.user_id = $1::uuid AND `+crewFinderAutoSQL("me.squad_id", "me.user_id")+`
			ON CONFLICT (squad_id, from_user, to_user) DO UPDATE SET token = EXCLUDED.token, updated_at = NOW(), background = TRUE`,
			uuidArg(userID), uuidArg(token.ToUserID), token.Token)
		if err != nil {
			return nil, fmt.Errorf("saving crew finder background token: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}

	// Con quién: integrantes de tus crews con "compartir en las fiestas" que tienen la pantalla abierta (una ubicación
	// mandada con el teléfono bloqueado no cuenta) o cuya app también avisa desde segundo plano. Nunca con un bloqueo. Uno por persona (si comparten varias crews, la que tiene
	// token o búsqueda primero).
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT ON (sm.user_id)
		       sm.user_id::text, COALESCE(NULLIF(u.name, ''), u.username, ''), sm.squad_id::text, t.token,
		       COALESCE(l.updated_at > NOW() - $2::interval AND NOT l.background, FALSE),
		       EXISTS(SELECT 1 FROM crew_finder_searching s
		              WHERE s.squad_id = sm.squad_id AND s.searcher_id = sm.user_id AND s.target_id = $1::uuid
		                AND s.updated_at > NOW() - $4::interval) AS searching
		FROM squad_members me
		JOIN squad_members sm ON sm.squad_id = me.squad_id AND sm.user_id <> me.user_id
		JOIN users u ON u.id = sm.user_id
		LEFT JOIN crew_finder_locations l ON l.squad_id = sm.squad_id AND l.user_id = sm.user_id
		LEFT JOIN crew_finder_background b ON b.user_id = sm.user_id
		LEFT JOIN crew_finder_uwb_tokens t
		       ON t.squad_id = sm.squad_id AND t.from_user = sm.user_id AND t.to_user = me.user_id
		      AND t.updated_at > NOW() - CASE WHEN t.background THEN $3::interval ELSE $5::interval END
		WHERE me.user_id = $1::uuid
		  AND `+crewFinderAutoSQL("me.squad_id", "me.user_id")+`
		  AND NOT `+crewFinderBlockedSQL("me.user_id", "sm.user_id")+`
		  AND ((l.updated_at > NOW() - $2::interval AND NOT l.background)
		       OR (b.updated_at > NOW() - $3::interval AND `+crewFinderAutoSQL("sm.squad_id", "sm.user_id")+`))
		ORDER BY sm.user_id, searching DESC, (t.token IS NULL), sm.squad_id`,
		uuidArg(userID), pgInterval(domain.CrewFinderLiveWindow), pgInterval(domain.CrewFinderBackgroundWindow),
		pgInterval(domain.CrewFinderSearchingWindow), pgInterval(domain.CrewFinderUWBTokenTTL))
	if err != nil {
		return nil, fmt.Errorf("listing crew finder background peers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			peer  domain.CrewFinderBackgroundPeer
			token sql.NullString
		)
		if err := rows.Scan(&peer.UserID, &peer.Name, &peer.CrewID, &token, &peer.Live, &peer.SearchingYou); err != nil {
			return nil, fmt.Errorf("scanning crew finder background peer: %w", err)
		}
		if token.Valid && token.String != "" {
			value := token.String
			peer.UWBToken = &value
		}
		state.Peers = append(state.Peers, peer)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing crew finder background peers: %w", err)
	}
	return state, nil
}

// NearbyPeers: ver ports.CrewFinderRepository. Las claves del Bluetooth directo para el teléfono bloqueado (tercera
// etapa): quien te puede buscar tiene que poder ser reconocido aunque en la fiesta no haya datos.
func (r *crewFinderRepository) NearbyPeers(ctx context.Context, userID string, limit int) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT DISTINCT sm.user_id::text
		FROM squad_members me
		JOIN squad_members sm ON sm.squad_id = me.squad_id AND sm.user_id <> me.user_id
		WHERE me.user_id = $1::uuid
		  AND `+crewFinderAutoSQL("me.squad_id", "me.user_id")+`
		  AND NOT `+crewFinderBlockedSQL("me.user_id", "sm.user_id")+`
		  AND (`+crewFinderAutoSQL("sm.squad_id", "sm.user_id")+`
		       OR EXISTS(SELECT 1 FROM crew_finder_locations l
		                 WHERE l.squad_id = sm.squad_id AND l.user_id = sm.user_id AND l.updated_at > NOW() - $2::interval))
		ORDER BY 1
		LIMIT $3`,
		uuidArg(userID), pgInterval(domain.CrewFinderLocationTTL), limit)
	if err != nil {
		return nil, fmt.Errorf("listing crew finder nearby peers: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scanning crew finder nearby peer: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing crew finder nearby peers: %w", err)
	}
	return ids, nil
}
