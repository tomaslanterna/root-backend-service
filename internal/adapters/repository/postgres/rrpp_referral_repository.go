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

// Links de RRPP. Ver domain/rrpp_referral.go y la migración 00012.
type rrppReferralRepository struct {
	db *sql.DB
}

func NewRRPPReferralRepository(db *sql.DB) ports.RRPPReferralRepository {
	return &rrppReferralRepository{db: db}
}

func (r *rrppReferralRepository) ViewerRole(ctx context.Context, userID string) (string, error) {
	var role sql.NullString
	err := r.db.QueryRowContext(ctx, `SELECT role FROM users WHERE id = $1::uuid AND deleted_at IS NULL`, uuidArg(userID)).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("loading viewer role: %w", err)
	}
	return role.String, nil
}

func (r *rrppReferralRepository) FindRRPPByAlias(ctx context.Context, alias string) (string, error) {
	var id string
	err := r.db.QueryRowContext(ctx, `
		SELECT id::text FROM users
		WHERE LOWER(username) = LOWER($1) AND deleted_at IS NULL AND suspended_at IS NULL
		  AND UPPER(TRIM(role)) IN ('RRPP', 'ADMIN')
		LIMIT 1`, alias).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("finding rrpp by alias: %w", err)
	}
	return id, nil
}

func (r *rrppReferralRepository) RecordEventReferral(ctx context.Context, eventIdentifier, userID, rrppID string) (bool, error) {
	clause, eventArg := eventLookupClause("e", "$1", eventIdentifier)
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO rrpp_event_referrals (event_id, user_id, rrpp_id)
		SELECT e.id, $2::uuid, $3::uuid
		FROM events e
		JOIN event_rsvps er ON er.event_id = e.id AND er.user_id = $2::uuid AND er.status = 'going'
		WHERE `+clause+` AND NOT COALESCE(e.test_only, false) AND $2::uuid <> $3::uuid
		ON CONFLICT (event_id, user_id) DO NOTHING`, eventArg, uuidArg(userID), uuidArg(rrppID))
	if err != nil {
		return false, fmt.Errorf("recording event referral: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (r *rrppReferralRepository) RecordSignupReferral(ctx context.Context, userID, rrppID, eventIdentifier string, createdAfter time.Time) (bool, error) {
	eventSQL, eventArg := "NULL::uuid", interface{}(nil)
	if eventIdentifier != "" {
		clause, arg := eventLookupClause("e", "$4", eventIdentifier)
		eventSQL, eventArg = `(SELECT e.id FROM events e WHERE `+clause+` AND NOT COALESCE(e.test_only, false))`, arg
	} else {
		eventSQL = "$4::uuid"
	}
	res, err := r.db.ExecContext(ctx, `
		INSERT INTO rrpp_signup_referrals (user_id, rrpp_id, event_id)
		SELECT u.id, $2::uuid, `+eventSQL+`
		FROM users u
		WHERE u.id = $1::uuid AND u.created_at > $3 AND u.deleted_at IS NULL AND u.id <> $2::uuid
		ON CONFLICT (user_id) DO NOTHING`, uuidArg(userID), uuidArg(rrppID), createdAfter, eventArg)
	if err != nil {
		return false, fmt.Errorf("recording signup referral: %w", err)
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// rrppFunnelSQL: los números de los referidos de un RRPP (`rrpp`) en un evento (`event`), en una subconsulta lateral.
const rrppFunnelSQL = `
	SELECT COUNT(*)::int AS referred,
	       COUNT(*) FILTER (WHERE er.status = 'going')::int AS going,
	       COUNT(ea.user_id)::int AS arrived,
	       (SELECT COUNT(*)::int FROM event_ticket_clicks c WHERE c.event_id = %[1]s AND c.rrpp_id = %[2]s) AS clicks
	FROM rrpp_event_referrals rr
	LEFT JOIN event_rsvps er ON er.event_id = rr.event_id AND er.user_id = rr.user_id
	LEFT JOIN event_attendance ea ON ea.event_id = rr.event_id AND ea.user_id = rr.user_id
	WHERE rr.event_id = %[1]s AND rr.rrpp_id = %[2]s`

func (r *rrppReferralRepository) Panel(ctx context.Context, rrppID string, limit int) (*domain.RRPPPanel, error) {
	panel := &domain.RRPPPanel{Events: []domain.RRPPPanelEvent{}}
	err := r.db.QueryRowContext(ctx, `
		SELECT COALESCE(u.username, ''), (SELECT COUNT(*)::int FROM rrpp_signup_referrals s WHERE s.rrpp_id = u.id)
		FROM users u WHERE u.id = $1::uuid`, uuidArg(rrppID)).Scan(&panel.Username, &panel.Signups)
	if errors.Is(err, sql.ErrNoRows) {
		return panel, nil
	}
	if err != nil {
		return nil, fmt.Errorf("loading rrpp panel header: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, `
		WITH mine AS (
			SELECT event_id FROM rrpp_event_referrals WHERE rrpp_id = $1::uuid
			UNION
			SELECT event_id FROM event_rrpps WHERE user_id = $1::uuid
			UNION
			SELECT event_id FROM event_ticket_clicks WHERE rrpp_id = $1::uuid
		)
		SELECT e.id::text, COALESCE(e.title, ''), COALESCE(e.slug, ''), e.date, e.end_date, COALESCE(e.location, ''),
		       EXISTS(SELECT 1 FROM event_rrpps o WHERE o.event_id = e.id AND o.user_id = $1::uuid),
		       f.referred, f.going, f.arrived, f.clicks
		FROM mine
		JOIN events e ON e.id = mine.event_id AND NOT COALESCE(e.test_only, false)
		CROSS JOIN LATERAL (`+fmt.Sprintf(rrppFunnelSQL, "e.id", "$1::uuid")+`) f
		ORDER BY e.date DESC, e.id
		LIMIT $2`, uuidArg(rrppID), limit)
	if err != nil {
		return nil, fmt.Errorf("listing rrpp panel events: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			ev  domain.RRPPPanelEvent
			end sql.NullTime
		)
		if err := rows.Scan(&ev.EventID, &ev.Title, &ev.Slug, &ev.Date, &end, &ev.Location, &ev.Official,
			&ev.Referred, &ev.Going, &ev.Arrived, &ev.TicketClicks); err != nil {
			return nil, fmt.Errorf("scanning rrpp panel event: %w", err)
		}
		if end.Valid {
			ev.EndDate = &end.Time
		}
		panel.Events = append(panel.Events, ev)
	}
	return panel, rows.Err()
}

func (r *rrppReferralRepository) EventRanking(ctx context.Context, eventIdentifier string) (*domain.RRPPRanking, error) {
	clause, eventArg := eventLookupClause("e", "$1", eventIdentifier)
	ranking := &domain.RRPPRanking{RRPPs: []domain.RRPPRankingEntry{}}
	err := r.db.QueryRowContext(ctx, `SELECT e.id::text, COALESCE(e.title, ''),
		(SELECT COUNT(*)::int FROM event_ticket_clicks c WHERE c.event_id = e.id) FROM events e WHERE `+clause+
		` AND NOT COALESCE(e.test_only, false)`, eventArg).Scan(&ranking.EventID, &ranking.Title, &ranking.TicketClicks)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrEventNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("loading ranking event: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, `
		WITH rrpps AS (
			SELECT rrpp_id AS user_id FROM rrpp_event_referrals WHERE event_id = $1::uuid
			UNION
			SELECT user_id FROM event_rrpps WHERE event_id = $1::uuid
			UNION
			SELECT rrpp_id FROM event_ticket_clicks WHERE event_id = $1::uuid AND rrpp_id IS NOT NULL
		)
		SELECT u.id::text, COALESCE(u.name, ''), COALESCE(u.username, ''), u.avatar_url,
		       EXISTS(SELECT 1 FROM event_rrpps o WHERE o.event_id = $1::uuid AND o.user_id = u.id),
		       f.referred, f.going, f.arrived, f.clicks
		FROM rrpps
		JOIN users u ON u.id = rrpps.user_id AND u.deleted_at IS NULL
		CROSS JOIN LATERAL (`+fmt.Sprintf(rrppFunnelSQL, "$1::uuid", "u.id")+`) f
		ORDER BY f.arrived DESC, f.going DESC, f.referred DESC, LOWER(COALESCE(u.name, u.username, '')), u.id`,
		ranking.EventID)
	if err != nil {
		return nil, fmt.Errorf("listing event rrpp ranking: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			entry  domain.RRPPRankingEntry
			avatar sql.NullString
		)
		if err := rows.Scan(&entry.UserID, &entry.Name, &entry.Username, &avatar, &entry.Official,
			&entry.Referred, &entry.Going, &entry.Arrived, &entry.TicketClicks); err != nil {
			return nil, fmt.Errorf("scanning event rrpp ranking: %w", err)
		}
		if avatar.Valid && avatar.String != "" {
			entry.AvatarURL = &avatar.String
		}
		ranking.RRPPs = append(ranking.RRPPs, entry)
	}
	return ranking, rows.Err()
}
