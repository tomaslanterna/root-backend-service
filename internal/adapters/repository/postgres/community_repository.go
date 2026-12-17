package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"strings"

	"github.com/google/uuid"
)

type communityRepository struct {
	db *sql.DB
}

func NewCommunityRepository(db *sql.DB) ports.CommunityRepository {
	return &communityRepository{db: db}
}

// InitSchema está congelado: es parte de la migración 1 (migrations/baseline.go). No editar;
// un cambio de esquema nuevo va en un archivo de migrations/sql/.
func (r *communityRepository) InitSchema(ctx context.Context) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin community schema transaction: %w", err)
	}
	defer tx.Rollback()

	statements := []string{
		`SELECT pg_advisory_xact_lock(hashtext('root_community_schema'))`,
		`CREATE EXTENSION IF NOT EXISTS unaccent`,
		`ALTER TABLE communities ADD COLUMN IF NOT EXISTS slug TEXT`,
		`ALTER TABLE communities ADD COLUMN IF NOT EXISTS category TEXT`,
		`ALTER TABLE communities ADD COLUMN IF NOT EXISTS zone TEXT`,
		`ALTER TABLE communities ADD COLUMN IF NOT EXISTS is_active BOOLEAN NOT NULL DEFAULT TRUE`,
		`ALTER TABLE communities ALTER COLUMN pr_owner_id DROP NOT NULL`,
		`UPDATE communities SET slug = 'community-' || id::text WHERE slug IS NULL OR BTRIM(slug) = ''`,
		`UPDATE communities SET category = 'general' WHERE category IS NULL OR BTRIM(category) = ''`,
		`ALTER TABLE communities ALTER COLUMN slug SET NOT NULL`,
		`ALTER TABLE communities ALTER COLUMN category SET NOT NULL`,
		`ALTER TABLE communities ALTER COLUMN category SET DEFAULT 'general'`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_communities_slug_unique ON communities (LOWER(slug))`,
		`CREATE INDEX IF NOT EXISTS idx_communities_discovery ON communities (is_active, country_id, category, name)`,
		`DELETE FROM community_members a USING community_members b WHERE a.ctid < b.ctid AND a.community_id = b.community_id AND a.user_id = b.user_id`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_community_members_unique ON community_members (community_id, user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_community_members_user ON community_members (user_id, joined_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_community_members_community ON community_members (community_id)`,
		`ALTER TABLE community_members ADD COLUMN IF NOT EXISTS muted BOOLEAN NOT NULL DEFAULT FALSE`,
		`ALTER TABLE community_members ADD COLUMN IF NOT EXISTS last_read_at TIMESTAMPTZ`,
		`ALTER TABLE community_members ADD COLUMN IF NOT EXISTS last_read_post_id UUID`,
		`ALTER TABLE posts ADD COLUMN IF NOT EXISTS is_pinned BOOLEAN NOT NULL DEFAULT FALSE`,
		`CREATE INDEX IF NOT EXISTS idx_posts_community_pinned ON posts (community_id, is_pinned DESC, timestamp DESC, id DESC) WHERE community_id IS NOT NULL`,
		`CREATE TABLE IF NOT EXISTS community_reports (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			community_id UUID NOT NULL REFERENCES communities(id) ON DELETE CASCADE,
			reporter_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			target_type TEXT NOT NULL CHECK (target_type IN ('post','comment')),
			target_id UUID NOT NULL, reason TEXT NOT NULL CHECK (reason IN ('spam','abuse','other')),
			details TEXT NOT NULL CHECK (char_length(details) <= 1000), content_snapshot TEXT NOT NULL,
			status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','reviewed','dismissed')),
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), reviewed_at TIMESTAMPTZ,
			reviewer_id UUID REFERENCES users(id) ON DELETE SET NULL,
			UNIQUE(reporter_id, target_type, target_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_community_reports_review ON community_reports(community_id, status, created_at DESC, id DESC)`,
		`CREATE TABLE IF NOT EXISTS community_managers (
			community_id UUID NOT NULL REFERENCES communities(id) ON DELETE CASCADE,
			user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			assigned_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			PRIMARY KEY (community_id, user_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_community_managers_user ON community_managers (user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_posts_community_timestamp ON posts (community_id, timestamp DESC, id) WHERE community_id IS NOT NULL`,
		`CREATE TABLE IF NOT EXISTS community_chat_settings (
			community_id UUID PRIMARY KEY REFERENCES communities(id) ON DELETE CASCADE,
			mode TEXT NOT NULL DEFAULT 'broadcast_only' CHECK (mode IN ('broadcast_only', 'open_chat')),
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			updated_by UUID REFERENCES users(id) ON DELETE SET NULL
		)`,
		`CREATE TABLE IF NOT EXISTS community_messages (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			community_id UUID NOT NULL REFERENCES communities(id) ON DELETE CASCADE,
			sender_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			content TEXT NOT NULL CHECK (char_length(BTRIM(content)) > 0 AND char_length(content) <= 4000),
			timestamp TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`,
		`CREATE INDEX IF NOT EXISTS idx_community_messages_stream ON community_messages (community_id, timestamp DESC, id DESC)`,
		`CREATE TABLE IF NOT EXISTS community_message_reactions (
			id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
			message_id UUID NOT NULL REFERENCES community_messages(id) ON DELETE CASCADE,
			user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			emoji TEXT NOT NULL CHECK (char_length(BTRIM(emoji)) > 0 AND char_length(emoji) <= 16),
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			UNIQUE (message_id, user_id, emoji)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_community_reactions_message ON community_message_reactions (message_id)`,
		`CREATE TABLE IF NOT EXISTS community_promoted_events (
			community_id UUID NOT NULL REFERENCES communities(id) ON DELETE CASCADE,
			event_id UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
			added_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			display_order INT NOT NULL DEFAULT 0,
			PRIMARY KEY (community_id, event_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_community_promoted_events_comm ON community_promoted_events (community_id, display_order ASC, added_at DESC)`,
	}
	// Muro: publicaciones de los miembros, reacciones con emoji y orden de comentarios.
	statements = append(statements, communityWallSchema()...)
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("initialize community schema: %w", err)
		}
	}

	seedQuery := `
		INSERT INTO communities (
			id, name, slug, category, zone, pr_owner_id, country_id,
			cover_image_url, description, created_at, is_active
		) VALUES
			-- Cachengue y Reggaetón se sacaron (2026-11-30): no volver a sembrarlas.
			(gen_random_uuid(), 'Electrónica', 'electronica', 'electrónica', NULL, NULL, 'UY', '', 'Para quienes viven la electrónica, sus fechas, artistas y novedades.', NOW(), TRUE)
		ON CONFLICT (LOWER(slug)) DO UPDATE SET
			is_active = TRUE,
			zone = CASE WHEN communities.zone = 'Uruguay' THEN NULL ELSE communities.zone END
	`
	if _, err := tx.ExecContext(ctx, seedQuery); err != nil {
		return fmt.Errorf("seed predefined communities: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit community schema transaction: %w", err)
	}
	return nil
}

func communitySelect() string {
	return `
		SELECT c.id, c.name, c.slug, c.category, COALESCE(c.zone, ''), c.pr_owner_id,
			c.country_id, COALESCE(c.cover_image_url, ''), COALESCE(c.description, ''),
			c.created_at, COALESCE(mc.members_count, 0),
			(vm.user_id IS NOT NULL),
			COALESCE((
				-- Gestiona la comunidad su dueño, sus managers o un ADMIN de la plataforma. El rol RRPP global no alcanza:
				-- un RRPP solo gestiona las comunidades que son suyas.
				EXISTS (SELECT 1 FROM users viewer WHERE viewer.id::text = $1 AND UPPER(viewer.role) = 'ADMIN')
				OR EXISTS (
					SELECT 1 FROM users owner_user
					WHERE owner_user.id = c.pr_owner_id AND owner_user.id::text = $1
				)
				OR EXISTS (
					SELECT 1 FROM community_managers manager
					WHERE manager.community_id = c.id AND manager.user_id::text = $1
				)
			), FALSE),
			c.is_active, COALESCE(vm.muted, FALSE),
			(SELECT COUNT(*)::int FROM posts unread WHERE unread.community_id = c.id AND NOT unread.is_wall_post
			 AND vm.user_id IS NOT NULL AND unread.hidden_at IS NULL AND unread.author_id::text <> vm.user_id::text AND (unread.timestamp, unread.id) >
			 (COALESCE(vm.last_read_at, vm.joined_at), COALESCE(vm.last_read_post_id, 'ffffffff-ffff-ffff-ffff-ffffffffffff'::uuid))),
			contact.id, COALESCE(contact.name, ''), COALESCE(contact.username, ''), COALESCE(contact.avatar_url, '')
		FROM communities c
		LEFT JOIN community_members vm ON vm.community_id = c.id AND vm.user_id = NULLIF($1, '')::uuid
		LEFT JOIN LATERAL (
			SELECT u.id, u.name, u.username, u.avatar_url FROM (
				SELECT c.pr_owner_id AS id UNION SELECT cm.user_id FROM community_managers cm WHERE cm.community_id = c.id
			) candidates JOIN users u ON u.id = candidates.id
			WHERE UPPER(u.role) = 'RRPP'
			ORDER BY (u.id = c.pr_owner_id) DESC NULLS LAST, u.id ASC LIMIT 1
		) contact ON TRUE
		LEFT JOIN (
			SELECT community_id, COUNT(*)::int AS members_count
			FROM community_members GROUP BY community_id
		) mc ON mc.community_id = c.id
	`
}

func scanCommunity(scanner interface{ Scan(...any) error }) (*domain.Community, error) {
	var community domain.Community
	var contactID sql.NullString
	var contact domain.CommunityContact
	if err := scanner.Scan(
		&community.ID, &community.Name, &community.Slug, &community.Category, &community.Zone,
		&community.PROwnerID, &community.CountryID, &community.CoverImageURL, &community.Description,
		&community.CreatedAt, &community.MembersCount, &community.IsMember, &community.CanPublish,
		&community.IsActive, &community.Muted, &community.UnreadCount,
		&contactID, &contact.Name, &contact.Username, &contact.AvatarURL,
	); err != nil {
		return nil, err
	}
	if contactID.Valid {
		contact.ID = contactID.String
		community.Contact = &contact
	}
	return &community, nil
}

func (r *communityRepository) GetCommunities(ctx context.Context, filter domain.CommunityFilter, currentUserID string) ([]domain.Community, int, error) {
	countWhere, countArgs := buildCommunityWhere(filter, 1)
	countQuery := "SELECT COUNT(*) FROM communities c WHERE " + countWhere
	var total int
	if err := r.db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count communities: %w", err)
	}

	where, filterArgs := buildCommunityWhere(filter, 2)
	args := append([]any{currentUserID}, filterArgs...)
	args = append(args, filter.Limit, filter.Offset)
	query := communitySelect() + " WHERE " + where + fmt.Sprintf(" ORDER BY c.name ASC, c.id ASC LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list communities: %w", err)
	}
	defer rows.Close()

	communities := make([]domain.Community, 0)
	for rows.Next() {
		community, err := scanCommunity(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan community: %w", err)
		}
		communities = append(communities, *community)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate communities: %w", err)
	}
	return communities, total, nil
}

func buildCommunityWhere(filter domain.CommunityFilter, firstPlaceholder int) (string, []any) {
	conditions := []string{"c.is_active = TRUE"}
	args := make([]any, 0, 4)
	addCondition := func(format, value string) {
		placeholder := firstPlaceholder + len(args)
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf(format, placeholder))
	}
	if filter.Country != "" {
		addCondition("UPPER(c.country_id) = UPPER($%d)", filter.Country)
	}
	if filter.Category != "" {
		addCondition("unaccent(LOWER(c.category)) = unaccent(LOWER($%d))", filter.Category)
	}
	if filter.Department != "" {
		addCondition("unaccent(LOWER(COALESCE(c.zone, ''))) = unaccent(LOWER($%d))", filter.Department)
	}
	if filter.Query != "" {
		placeholder := firstPlaceholder + len(args)
		args = append(args, filter.Query)
		conditions = append(conditions, fmt.Sprintf("(unaccent(LOWER(c.name)) LIKE '%%' || unaccent(LOWER($%d)) || '%%' OR unaccent(LOWER(COALESCE(c.description, ''))) LIKE '%%' || unaccent(LOWER($%d)) || '%%')", placeholder, placeholder))
	}
	if filter.Scope == "mine" || (filter.Scope == "explore" && filter.ViewerID != "") {
		prefix := "EXISTS"
		if filter.Scope == "explore" {
			prefix = "NOT EXISTS"
		}
		addCondition(prefix+" (SELECT 1 FROM community_members scope_member WHERE scope_member.community_id = c.id AND scope_member.user_id::text = $%d)", filter.ViewerID)
	}
	return strings.Join(conditions, " AND "), args
}

func (r *communityRepository) GetCommunityByIDOrSlug(ctx context.Context, identifier string, currentUserID string) (*domain.Community, error) {
	query := communitySelect() + " WHERE c.is_active = TRUE AND (c.id::text = $2 OR LOWER(c.slug) = LOWER($2))"
	community, err := scanCommunity(r.db.QueryRowContext(ctx, query, currentUserID, identifier))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrCommunityNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get community: %w", err)
	}
	return community, nil
}

func (r *communityRepository) JoinCommunity(ctx context.Context, communityID, userID string) (int, error) {
	return r.changeMembership(ctx, communityID, userID, true)
}

func (r *communityRepository) LeaveCommunity(ctx context.Context, communityID, userID string) (int, error) {
	return r.changeMembership(ctx, communityID, userID, false)
}

func (r *communityRepository) changeMembership(ctx context.Context, communityID, userID string, join bool) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin membership transaction: %w", err)
	}
	defer tx.Rollback()

	var resolvedID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM communities WHERE is_active = TRUE AND (id::text = $1 OR LOWER(slug) = LOWER($1))`, communityID).Scan(&resolvedID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, domain.ErrCommunityNotFound
		}
		return 0, fmt.Errorf("resolve community membership: %w", err)
	}

	if join {
		if _, err := tx.ExecContext(ctx, `INSERT INTO community_members (community_id, user_id, joined_at) VALUES ($1::uuid, $2::uuid, NOW()) ON CONFLICT (community_id, user_id) DO NOTHING`, resolvedID, userID); err != nil {
			return 0, fmt.Errorf("join community: %w", err)
		}
	} else if _, err := tx.ExecContext(ctx, `DELETE FROM community_members WHERE community_id = $1::uuid AND user_id = $2::uuid`, resolvedID, userID); err != nil {
		return 0, fmt.Errorf("leave community: %w", err)
	}

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM community_members WHERE community_id = $1::uuid`, resolvedID).Scan(&count); err != nil {
		return 0, fmt.Errorf("count community members: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit membership transaction: %w", err)
	}
	return count, nil
}

func (r *communityRepository) GetUserCommunities(ctx context.Context, username, currentUserID string) ([]domain.Community, error) {
	query := communitySelect() + `
		JOIN community_members profile_membership ON profile_membership.community_id = c.id
		JOIN users profile_user ON profile_user.id = profile_membership.user_id
		WHERE c.is_active = TRUE AND profile_user.username = $2
		ORDER BY c.name ASC, c.id ASC`
	rows, err := r.db.QueryContext(ctx, query, currentUserID, username)
	if err != nil {
		return nil, fmt.Errorf("get user communities: %w", err)
	}
	return collectCommunities(rows)
}

func (r *communityRepository) GetCurrentUserCommunities(ctx context.Context, userID string) ([]domain.Community, error) {
	query := communitySelect() + `
		JOIN community_members my_membership ON my_membership.community_id = c.id
		WHERE c.is_active = TRUE AND my_membership.user_id::text = $1
		ORDER BY my_membership.joined_at DESC, c.id ASC`
	rows, err := r.db.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, fmt.Errorf("get current user communities: %w", err)
	}
	return collectCommunities(rows)
}

func collectCommunities(rows *sql.Rows) ([]domain.Community, error) {
	defer rows.Close()
	communities := make([]domain.Community, 0)
	for rows.Next() {
		community, err := scanCommunity(rows)
		if err != nil {
			return nil, fmt.Errorf("scan community: %w", err)
		}
		communities = append(communities, *community)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate communities: %w", err)
	}
	return communities, nil
}

func (r *communityRepository) SetCommunityCover(ctx context.Context, communityID, coverKey string) error {
	result, err := r.db.ExecContext(ctx, `UPDATE communities SET cover_image_url = $2 WHERE id::text = $1 AND is_active = TRUE`, communityID, coverKey)
	if err != nil {
		return fmt.Errorf("set community cover: %w", err)
	}
	if rows, err := result.RowsAffected(); err == nil && rows == 0 {
		return domain.ErrCommunityNotFound
	}
	return nil
}

func (r *communityRepository) CanPublish(ctx context.Context, communityID, userID string) (bool, bool, error) {
	var exists, allowed bool
	err := r.db.QueryRowContext(ctx, `
		SELECT TRUE, COALESCE((
			-- Mismo criterio que communitySelect: dueño, managers o ADMIN (no cualquier RRPP).
			EXISTS (SELECT 1 FROM users u WHERE u.id::text = $2 AND UPPER(u.role) = 'ADMIN')
			OR EXISTS (
				SELECT 1 FROM users owner_user
				WHERE owner_user.id = c.pr_owner_id AND owner_user.id::text = $2
			)
			OR EXISTS (
				SELECT 1 FROM community_managers cm
				WHERE cm.community_id = c.id AND cm.user_id::text = $2
			)
		), FALSE)
		FROM communities c
		WHERE c.is_active = TRUE AND (c.id::text = $1 OR LOWER(c.slug) = LOWER($1))`, communityID, userID).Scan(&exists, &allowed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("check community publish permission: %w", err)
	}
	return exists, allowed, nil
}

// slugAttempts: cuántas variantes del slug (nombre, nombre-2, …) se prueban antes de agregarle un sufijo al azar.
const slugAttempts = 20

func (r *communityRepository) CreateCommunity(ctx context.Context, ownerID string, input domain.CreateCommunityInput) (string, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin create community transaction: %w", err)
	}
	defer tx.Rollback()

	// Crear comunidades es de los RRPP (y ADMIN): quien la crea queda como su dueño y es quien la gestiona.
	var role string
	err = tx.QueryRowContext(ctx, `SELECT UPPER(COALESCE(role, '')) FROM users WHERE id::text = $1`, ownerID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", domain.ErrCommunityForbidden
	}
	if err != nil {
		return "", fmt.Errorf("check community creator role: %w", err)
	}
	if role != "RRPP" && role != "ADMIN" {
		return "", domain.ErrCommunityForbidden
	}

	base := domain.CommunitySlug(input.Name)
	if base == "" {
		return "", domain.ErrCommunityInvalid
	}
	var communityID string
	for attempt := 1; attempt <= slugAttempts+1 && communityID == ""; attempt++ {
		slug := base
		switch {
		case attempt > slugAttempts:
			slug = base + "-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:6]
		case attempt > 1:
			slug = fmt.Sprintf("%s-%d", base, attempt)
		}
		// Si el slug ya existe no inserta nada (y no aborta la transacción): se prueba el siguiente.
		err = tx.QueryRowContext(ctx, `
			INSERT INTO communities (id, name, slug, category, zone, pr_owner_id, country_id, cover_image_url, description, created_at, is_active)
			VALUES (gen_random_uuid(), $1, $2, $3, NULLIF($4, ''), $5::uuid, $6, '', $7, NOW(), TRUE)
			ON CONFLICT DO NOTHING
			RETURNING id::text`,
			input.Name, slug, input.Category, input.Zone, ownerID, input.CountryID, input.Description,
		).Scan(&communityID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", fmt.Errorf("insert community: %w", err)
		}
	}
	if communityID == "" {
		return "", fmt.Errorf("insert community: no free slug for %q", base)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO community_members (community_id, user_id, joined_at) VALUES ($1::uuid, $2::uuid, NOW()) ON CONFLICT (community_id, user_id) DO NOTHING`, communityID, ownerID); err != nil {
		return "", fmt.Errorf("add community owner as member: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit create community: %w", err)
	}
	return communityID, nil
}
