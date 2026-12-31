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

// Llegada diferida y puesta al día después de la fiesta (ports.DanceRecoveryRepository). Ver
// ports.ReportDanceArrivalRequest para el porqué.

var _ ports.DanceRecoveryRepository = (*danceRepository)(nil)

// ReportArrival valida una lectura de GPS tomada a la hora `ObservedAt` con las mismas reglas que live-status
// (RSVP "voy", la fiesta ya empezó y no terminó, dentro de la geocerca) y registra la asistencia con esa hora. Si ya
// había asistencia la adelanta (LEAST): una lectura sin conexión de la 1:00 que llega después de una confirmación de
// las 3:00 no tiene que perder esas dos horas. Lo mismo con el inicio de la sesión de baile, que marca desde cuándo
// corren los topes de pasos.
func (r *danceRepository) ReportArrival(ctx context.Context, userID string, req ports.ReportDanceArrivalRequest) (*domain.DanceArrival, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin dance arrival: %w", err)
	}
	defer tx.Rollback()

	var eventID string
	err = tx.QueryRowContext(ctx, `
		WITH ev AS (
			SELECT e.id
			FROM events e
			JOIN event_rsvps er ON er.event_id = e.id AND er.user_id = $1::uuid AND er.status = 'going'
			WHERE e.id = $2::uuid
			  AND e.latitude IS NOT NULL AND e.longitude IS NOT NULL
			  AND $3::timestamptz >= `+danceEventStartSQL+`
			  AND $3::timestamptz <= `+danceEventEndSQL+`
			  AND `+danceDistanceSQL("$4", "$5")+` <= COALESCE(e.geofence_radius_meters, 300)
		)
		INSERT INTO event_attendance (user_id, event_id, source, confirmed_at)
		SELECT $1::uuid, ev.id, 'geofence', $3::timestamptz FROM ev
		ON CONFLICT (user_id, event_id)
		DO UPDATE SET confirmed_at = LEAST(event_attendance.confirmed_at, EXCLUDED.confirmed_at)
		RETURNING event_id`,
		uuidArg(userID), uuidArg(req.EventID), req.ObservedAt, req.Lat, req.Lng,
	).Scan(&eventID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ports.ErrDanceArrivalRejected
	}
	if err != nil {
		return nil, fmt.Errorf("confirming dance arrival: %w", err)
	}

	// Sesión de baile desde la llegada (menos la ventana de ports.DanceArrivalLookback). Si ya existía, su inicio solo
	// se adelanta; queda validada porque la asistencia ya está probada.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO dance_sessions (id, user_id, event_id, steps_count, start_time, end_time, is_validated, created_at)
		SELECT gen_random_uuid(), $1::uuid, e.id, 0, `+danceCountingStartSQL+`, NOW(), true, NOW()
		FROM events e
		JOIN event_attendance a ON a.event_id = e.id AND a.user_id = $1::uuid
		WHERE e.id = $2::uuid
		ON CONFLICT (user_id, event_id) DO UPDATE SET
			start_time = LEAST(COALESCE(dance_sessions.start_time, EXCLUDED.start_time), EXCLUDED.start_time),
			is_validated = true`,
		uuidArg(userID), eventID,
	); err != nil {
		return nil, fmt.Errorf("starting dance session for arrival: %w", err)
	}

	var arrival domain.DanceArrival
	if err := tx.QueryRowContext(ctx, `
		SELECT a.confirmed_at, ds.start_time, ds.steps_count
		FROM event_attendance a
		JOIN dance_sessions ds ON ds.user_id = a.user_id AND ds.event_id = a.event_id
		WHERE a.user_id = $1::uuid AND a.event_id = $2::uuid`,
		uuidArg(userID), eventID,
	).Scan(&arrival.ArrivedAt, &arrival.CountFrom, &arrival.Steps); err != nil {
		return nil, fmt.Errorf("reading dance arrival: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit dance arrival: %w", err)
	}
	return &arrival, nil
}

// ListPendingCatchUps devuelve las fiestas que terminaron hace menos de maxAge en las que tenés asistencia, con desde
// cuándo cuentan tus pasos y los que ya tiene guardados el backend. Como mucho 10, la más reciente primero. Solo las
// que ya cerraron el sync en vivo (fin + ports.DanceCatchUpOpensAfterEnd): así ni las apps que esperan menos piden
// una puesta al día antes de tiempo.
func (r *danceRepository) ListPendingCatchUps(ctx context.Context, userID string, maxAge time.Duration) ([]ports.DanceCatchUp, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT e.id, COALESCE(e.title, ''), `+danceCatchUpStartSQL+`, `+danceEventEndSQL+`,
			COALESCE(ds.steps_count, 0)
		FROM event_attendance a
		JOIN events e ON e.id = a.event_id
		LEFT JOIN dance_sessions ds ON ds.user_id = a.user_id AND ds.event_id = a.event_id
		WHERE a.user_id = $1::uuid
		  -- Acota por el índice (user_id, confirmed_at): una fiesta dura menos de 2 días.
		  AND a.confirmed_at >= NOW() - $2::interval - INTERVAL '2 days'
		  AND NOW() > `+danceEventEndSQL+` + $3::interval
		  AND NOW() <= `+danceEventEndSQL+` + $2::interval
		  -- Una asistencia cargada a mano después de la fiesta no tiene ventana de pasos.
		  AND `+danceCatchUpStartSQL+` < `+danceEventEndSQL+`
		ORDER BY 4 DESC
		LIMIT 10`,
		uuidArg(userID), intervalArg(maxAge), intervalArg(ports.DanceCatchUpOpensAfterEnd),
	)
	if err != nil {
		return nil, fmt.Errorf("listing dance catch-ups: %w", err)
	}
	defer rows.Close()
	items := make([]ports.DanceCatchUp, 0)
	for rows.Next() {
		var item ports.DanceCatchUp
		if err := rows.Scan(&item.EventID, &item.Title, &item.CountFrom, &item.EndsAt, &item.Steps); err != nil {
			return nil, fmt.Errorf("scanning dance catch-up: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing dance catch-ups: %w", err)
	}
	return items, nil
}

// CatchUpSteps guarda el total de pasos de una fiesta ya terminada: el mayor entre lo que había y el total recibido,
// con el tope por minuto contado desde danceCatchUpStartSQL hasta `To` (o el fin de la fiesta) y el tope por sesión.
// No toca start_time (los rankings de una crew lo comparan con cuándo entraste a ella). Como guarda un total y no suma, reintentar no duplica. Solo con asistencia y entre el cierre del sync en
// vivo (fin + ports.DanceCatchUpOpensAfterEnd) y fin + maxAge: antes, el sync todavía suma deltas y uno que llegara
// después de este total se contaría dos veces (ports.ErrDanceCatchUpTooEarly, la app reintenta más tarde).
func (r *danceRepository) CatchUpSteps(ctx context.Context, userID string, req ports.DanceCatchUpRequest, maxAge time.Duration) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin dance catch-up: %w", err)
	}
	defer tx.Rollback()

	// Sin asistencia no hay puesta al día; con la fiesta en curso o el sync en vivo todavía abierto, es temprano.
	var tooEarly bool
	err = tx.QueryRowContext(ctx, `
		SELECT NOW() <= `+danceEventEndSQL+` + $3::interval
		FROM event_attendance a
		JOIN events e ON e.id = a.event_id
		WHERE a.user_id = $1::uuid AND a.event_id = $2::uuid`,
		uuidArg(userID), uuidArg(req.EventID), intervalArg(ports.DanceCatchUpOpensAfterEnd),
	).Scan(&tooEarly)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ports.ErrDanceCatchUpNotAllowed
	}
	if err != nil {
		return 0, fmt.Errorf("checking dance catch-up window: %w", err)
	}
	if tooEarly {
		return 0, ports.ErrDanceCatchUpTooEarly
	}

	// Si live-status registró la asistencia pero no llegó a crear la sesión, se crea acá.
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO dance_sessions (id, user_id, event_id, steps_count, start_time, end_time, is_validated, created_at)
		SELECT gen_random_uuid(), a.user_id, e.id, 0, `+danceCountingStartSQL+`, NOW(), true, NOW()
		FROM event_attendance a
		JOIN events e ON e.id = a.event_id
		WHERE a.user_id = $1::uuid AND a.event_id = $2::uuid
		ON CONFLICT (user_id, event_id) DO NOTHING`,
		uuidArg(userID), uuidArg(req.EventID),
	); err != nil {
		return 0, fmt.Errorf("ensuring dance session for catch-up: %w", err)
	}

	var to interface{}
	if req.To != nil {
		to = *req.To
	}
	var steps, before int
	var from, until time.Time
	err = tx.QueryRowContext(ctx, `
		WITH s AS (
			SELECT ds.id, ds.steps_count AS before, `+danceCatchUpStartSQL+` AS start_at, `+danceEventEndSQL+` AS end_at
			FROM dance_sessions ds
			JOIN events e ON e.id = ds.event_id
			JOIN event_attendance a ON a.user_id = ds.user_id AND a.event_id = ds.event_id
			WHERE ds.user_id = $1::uuid AND ds.event_id = $2::uuid
			FOR UPDATE OF ds
		)
		UPDATE dance_sessions ds SET
			steps_count = GREATEST(ds.steps_count, LEAST($3::int, $4::int,
				GREATEST(0, FLOOR(EXTRACT(EPOCH FROM (LEAST(COALESCE($5::timestamptz, s.end_at), s.end_at) - s.start_at)) / 60 * $6::int))::int)),
			end_time = NOW(),
			is_validated = true
		FROM s
		WHERE ds.id = s.id AND NOW() > s.end_at + $8::interval AND NOW() <= s.end_at + $7::interval
		RETURNING ds.steps_count, s.before, s.start_at, LEAST(COALESCE($5::timestamptz, s.end_at), s.end_at)`,
		uuidArg(userID), uuidArg(req.EventID), req.TotalSteps, ports.MaxDanceStepsPerSession, to,
		ports.MaxDanceStepsPerMinute, intervalArg(maxAge), intervalArg(ports.DanceCatchUpOpensAfterEnd),
	).Scan(&steps, &before, &from, &until)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ports.ErrDanceCatchUpNotAllowed
	}
	if err != nil {
		return 0, fmt.Errorf("saving dance catch-up: %w", err)
	}

	// Qué leyó el teléfono, para entender los casos en que faltan pasos.
	if req.From != nil {
		from = *req.From
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO dance_step_reports (user_id, event_id, window_from, window_to, total_steps, health_steps, sensor_steps,
			steps_before, steps_after, platform)
		SELECT $1::uuid, $2::uuid, $3::timestamptz, $4::timestamptz, $5::int, $6::int, $7::int, $8::int, $9::int, NULLIF($10::text, '')
		WHERE (SELECT COUNT(*) FROM dance_step_reports WHERE user_id = $1::uuid AND event_id = $2::uuid) < $11::int`,
		uuidArg(userID), uuidArg(req.EventID), from, until, req.TotalSteps, req.HealthSteps, req.SensorSteps,
		before, steps, req.Platform, ports.MaxDanceStepReportsPerParty,
	); err != nil {
		return 0, fmt.Errorf("saving dance step report: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit dance catch-up: %w", err)
	}
	return steps, nil
}

// PruneStepReports borra las lecturas de la puesta al día más viejas que maxAge.
func (r *danceRepository) PruneStepReports(ctx context.Context, maxAge time.Duration) error {
	if _, err := r.db.ExecContext(ctx, `DELETE FROM dance_step_reports WHERE created_at < NOW() - $1::interval`, intervalArg(maxAge)); err != nil {
		return fmt.Errorf("pruning dance step reports: %w", err)
	}
	return nil
}

// intervalArg pasa una duración como interval de PostgreSQL.
func intervalArg(d time.Duration) string {
	return fmt.Sprintf("%d seconds", int64(d.Seconds()))
}
