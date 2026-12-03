package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Muro de comunidades. Las tablas y columnas que usa (posts.is_wall_post, post_reactions, post_likes y el índice de
// comentarios de posts) las crea communityRepository.InitSchema: ver communityWallSchema.
type communityWallRepository struct {
	db *sql.DB
}

func NewCommunityWallRepository(db *sql.DB) ports.CommunityWallRepository {
	return &communityWallRepository{db: db}
}

// communityWallSchema son los cambios de base del muro. Son idempotentes y livianos: la columna nueva tiene default
// constante (no reescribe la tabla) y las tablas/índices se crean una sola vez.
func communityWallSchema() []string {
	return []string{
		// Publicaciones de los miembros en el muro. FALSE = anuncio del RRPP (lo de siempre): así el canal, los no
		// leídos y las notificaciones de anuncios no cambian.
		`ALTER TABLE posts ADD COLUMN IF NOT EXISTS is_wall_post BOOLEAN NOT NULL DEFAULT FALSE`,
		// Antes se creaba recién con el primer "me gusta"; el muro la necesita para listar.
		`CREATE TABLE IF NOT EXISTS post_likes (
			post_id UUID NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
			user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
			PRIMARY KEY (post_id, user_id)
		)`,
		// Reacciones con emoji: varias por persona, una vez cada emoji.
		`CREATE TABLE IF NOT EXISTS post_reactions (
			post_id UUID NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
			user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			emoji TEXT NOT NULL CHECK (octet_length(emoji) BETWEEN 1 AND 32),
			created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			PRIMARY KEY (post_id, user_id, emoji)
		)`,
		// Comentarios de una publicación en orden (el índice existente solo cubre los de eventos).
		`CREATE INDEX IF NOT EXISTS post_comments_target_time_idx ON comments (target_id, "timestamp", id) WHERE target_type = 'post'`,
	}
}

// wallPostSelect lista publicaciones visibles del muro. $1 = comunidad (uuid), $2 = quien mira (texto, puede ser ”).
func wallPostSelect() string {
	return `
		SELECT p.id, p.community_id, p.is_wall_post, COALESCE(p.author_id::text, ''),
			COALESCE(u.name, ''), COALESCE(u.username, ''), COALESCE(u.avatar_url, ''), COALESCE(u.is_kyc_verified, FALSE),
			(u.id IS NOT NULL AND (u.id = c.pr_owner_id OR UPPER(COALESCE(u.role, '')) = 'ADMIN'
				OR EXISTS (SELECT 1 FROM community_managers cm WHERE cm.community_id = c.id AND cm.user_id = u.id))),
			p.title, p.content, p.long_content, p.header_image_url, p.event_id, p.is_pinned, p.timestamp,
			(SELECT COUNT(*)::int FROM post_likes l WHERE l.post_id = p.id),
			EXISTS (SELECT 1 FROM post_likes l WHERE l.post_id = p.id AND l.user_id::text = $2),
			(SELECT COUNT(*)::int FROM comments cm WHERE cm.target_type = 'post' AND cm.target_id = p.id
				AND ` + notBlockedSQL("cm.author_id", "$2") + `),
			COALESCE((
				SELECT json_agg(json_build_object('emoji', x.emoji, 'count', x.n, 'reacted', x.mine) ORDER BY x.first_at, x.emoji)
				FROM (
					SELECT r.emoji, COUNT(*)::int AS n, BOOL_OR(r.user_id::text = $2) AS mine, MIN(r.created_at) AS first_at
					FROM post_reactions r WHERE r.post_id = p.id GROUP BY r.emoji
				) x
			), '[]'::json)
		FROM posts p
		JOIN communities c ON c.id = p.community_id
		LEFT JOIN users u ON u.id = p.author_id
		WHERE p.community_id = $1::uuid AND p.hidden_at IS NULL AND ` + notBlockedSQL("p.author_id", "$2")
}

func scanWallPost(scanner interface{ Scan(...any) error }) (*domain.WallPost, error) {
	var post domain.WallPost
	var isWallPost, isStaff bool
	var reactions []byte
	if err := scanner.Scan(
		&post.ID, &post.CommunityID, &isWallPost, &post.AuthorID,
		&post.AuthorName, &post.AuthorUsername, &post.AuthorAvatar, &post.IsVerified, &isStaff,
		&post.Title, &post.Content, &post.LongContent, &post.HeaderImageURL, &post.EventID, &post.IsPinned, &post.Timestamp,
		&post.LikesCount, &post.IsLiked, &post.CommentsCount, &reactions,
	); err != nil {
		return nil, err
	}
	post.Kind = domain.WallPostKindAnnouncement
	if isWallPost {
		post.Kind = domain.WallPostKindPost
	}
	post.AuthorRole = "MEMBER"
	if isStaff {
		post.AuthorRole = "RRPP"
	}
	post.Reactions = []domain.WallReaction{}
	if err := json.Unmarshal(reactions, &post.Reactions); err != nil {
		return nil, fmt.Errorf("decode wall reactions: %w", err)
	}
	return &post, nil
}

func (r *communityWallRepository) ListWallPosts(ctx context.Context, communityID, viewerID string, limit, offset int) ([]domain.WallPost, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*)::int FROM posts p
		WHERE p.community_id = $1::uuid AND p.hidden_at IS NULL AND `+notBlockedSQL("p.author_id", "$2"),
		communityID, viewerID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count wall posts: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, wallPostSelect()+`
		ORDER BY p.is_pinned DESC, p.timestamp DESC, p.id DESC
		LIMIT $3 OFFSET $4`, communityID, viewerID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list wall posts: %w", err)
	}
	defer rows.Close()
	posts := make([]domain.WallPost, 0)
	for rows.Next() {
		post, err := scanWallPost(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("scan wall post: %w", err)
		}
		posts = append(posts, *post)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate wall posts: %w", err)
	}
	return posts, total, nil
}

func (r *communityWallRepository) GetWallPost(ctx context.Context, communityID, postID, viewerID string) (*domain.WallPost, error) {
	post, err := scanWallPost(r.db.QueryRowContext(ctx, wallPostSelect()+` AND p.id::text = $3`, communityID, viewerID, postID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrCommunityTargetNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get wall post: %w", err)
	}
	return post, nil
}

func (r *communityWallRepository) CreateWallPost(ctx context.Context, communityID, authorID, content string, announcement bool) (string, error) {
	var id string
	err := r.db.QueryRowContext(ctx, `
		INSERT INTO posts (id, author_id, community_id, content, timestamp, is_featured, is_wall_post)
		VALUES (gen_random_uuid(), $1::uuid, $2::uuid, $3, NOW(), FALSE, $4)
		RETURNING id`, authorID, communityID, content, !announcement).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("create wall post: %w", err)
	}
	return id, nil
}

// visiblePost bloquea la fila de la publicación (si es visible para quien actúa) dentro de tx.
func visiblePost(ctx context.Context, tx *sql.Tx, communityID, postID, userID string) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT p.id FROM posts p
		WHERE p.id::text = $1 AND p.community_id = $2::uuid AND p.hidden_at IS NULL AND `+notBlockedSQL("p.author_id", "$3")+`
		FOR SHARE`, postID, communityID, userID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrCommunityTargetNotFound
	}
	if err != nil {
		return fmt.Errorf("find wall post: %w", err)
	}
	return nil
}

func (r *communityWallRepository) ToggleWallLike(ctx context.Context, communityID, postID, userID string) (bool, int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, 0, fmt.Errorf("begin wall like: %w", err)
	}
	defer tx.Rollback()
	if err := visiblePost(ctx, tx, communityID, postID, userID); err != nil {
		return false, 0, err
	}
	// Borrar primero: si no había, se inserta. Dos toques simultáneos no rompen la PK (ON CONFLICT).
	result, err := tx.ExecContext(ctx, `DELETE FROM post_likes WHERE post_id = $1::uuid AND user_id = $2::uuid`, postID, userID)
	if err != nil {
		return false, 0, fmt.Errorf("remove wall like: %w", err)
	}
	removed, _ := result.RowsAffected()
	liked := removed == 0
	if liked {
		if _, err := tx.ExecContext(ctx, `INSERT INTO post_likes (post_id, user_id) VALUES ($1::uuid, $2::uuid) ON CONFLICT DO NOTHING`, postID, userID); err != nil {
			return false, 0, fmt.Errorf("add wall like: %w", err)
		}
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*)::int FROM post_likes WHERE post_id = $1::uuid`, postID).Scan(&count); err != nil {
		return false, 0, fmt.Errorf("count wall likes: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return false, 0, fmt.Errorf("commit wall like: %w", err)
	}
	return liked, count, nil
}

func (r *communityWallRepository) ToggleWallReaction(ctx context.Context, communityID, postID, userID, emoji string) ([]domain.WallReaction, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin wall reaction: %w", err)
	}
	defer tx.Rollback()
	if err := visiblePost(ctx, tx, communityID, postID, userID); err != nil {
		return nil, err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM post_reactions WHERE post_id = $1::uuid AND user_id = $2::uuid AND emoji = $3`, postID, userID, emoji)
	if err != nil {
		return nil, fmt.Errorf("remove wall reaction: %w", err)
	}
	if removed, _ := result.RowsAffected(); removed == 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO post_reactions (post_id, user_id, emoji) VALUES ($1::uuid, $2::uuid, $3) ON CONFLICT DO NOTHING`, postID, userID, emoji); err != nil {
			return nil, fmt.Errorf("add wall reaction: %w", err)
		}
	}
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(json_agg(json_build_object('emoji', x.emoji, 'count', x.n, 'reacted', x.mine) ORDER BY x.first_at, x.emoji), '[]'::json)
		FROM (SELECT emoji, COUNT(*)::int AS n, BOOL_OR(user_id = $2::uuid) AS mine, MIN(created_at) AS first_at
			FROM post_reactions WHERE post_id = $1::uuid GROUP BY emoji) x`, postID, userID).Scan(&raw); err != nil {
		return nil, fmt.Errorf("list wall reactions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit wall reaction: %w", err)
	}
	reactions := []domain.WallReaction{}
	if err := json.Unmarshal(raw, &reactions); err != nil {
		return nil, fmt.Errorf("decode wall reactions: %w", err)
	}
	return reactions, nil
}

func (r *communityWallRepository) ListWallComments(ctx context.Context, communityID, postID, viewerID string, limit, offset int) ([]domain.EventComment, int, error) {
	var visible bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM posts p WHERE p.id::text = $1 AND p.community_id = $2::uuid
		AND p.hidden_at IS NULL AND `+notBlockedSQL("p.author_id", "$3")+`)`, postID, communityID, viewerID).Scan(&visible); err != nil {
		return nil, 0, fmt.Errorf("find wall post: %w", err)
	}
	if !visible {
		return nil, 0, domain.ErrCommunityTargetNotFound
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*)::int FROM comments c WHERE c.target_type = 'post' AND c.target_id::text = $1
		AND `+notBlockedSQL("c.author_id", "$2"), postID, viewerID).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count wall comments: %w", err)
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT c.id, c.target_id, COALESCE(c.author_id::text, ''), COALESCE(u.name, 'Usuario'), COALESCE(u.username, 'usuario'),
			u.avatar_url, COALESCE(u.is_kyc_verified, false), c.content, COALESCE(c.timestamp, NOW())
		FROM comments c LEFT JOIN users u ON u.id = c.author_id
		WHERE c.target_type = 'post' AND c.target_id::text = $1 AND `+notBlockedSQL("c.author_id", "$2")+`
		ORDER BY c.timestamp ASC, c.id ASC LIMIT $3 OFFSET $4`, postID, viewerID, limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list wall comments: %w", err)
	}
	defer rows.Close()
	comments := make([]domain.EventComment, 0)
	for rows.Next() {
		var comment domain.EventComment
		var avatar sql.NullString
		if err := rows.Scan(&comment.ID, &comment.TargetID, &comment.AuthorID, &comment.AuthorName, &comment.AuthorUsername,
			&avatar, &comment.IsVerified, &comment.Content, &comment.Timestamp); err != nil {
			return nil, 0, fmt.Errorf("scan wall comment: %w", err)
		}
		if avatar.Valid && avatar.String != "" {
			comment.AuthorAvatar = &avatar.String
		}
		comments = append(comments, comment)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate wall comments: %w", err)
	}
	return comments, total, nil
}

func (r *communityWallRepository) CreateWallComment(ctx context.Context, communityID, postID, authorID, content string) (*domain.EventComment, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin wall comment: %w", err)
	}
	defer tx.Rollback()
	if err := visiblePost(ctx, tx, communityID, postID, authorID); err != nil {
		return nil, err
	}
	comment := &domain.EventComment{TargetID: postID, AuthorID: authorID, Content: content}
	var avatar sql.NullString
	if err := tx.QueryRowContext(ctx, `
		WITH inserted AS (
			INSERT INTO comments (id, target_type, target_id, author_id, content, timestamp)
			VALUES (gen_random_uuid(), 'post', $1::uuid, $2::uuid, $3, NOW())
			RETURNING id, timestamp
		)
		SELECT inserted.id, inserted.timestamp, COALESCE(u.name, 'Usuario'), COALESCE(u.username, 'usuario'), u.avatar_url,
			COALESCE(u.is_kyc_verified, false)
		FROM inserted JOIN users u ON u.id = $2::uuid`, postID, authorID, content).Scan(
		&comment.ID, &comment.Timestamp, &comment.AuthorName, &comment.AuthorUsername, &avatar, &comment.IsVerified,
	); err != nil {
		return nil, fmt.Errorf("create wall comment: %w", err)
	}
	if avatar.Valid && avatar.String != "" {
		comment.AuthorAvatar = &avatar.String
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit wall comment: %w", err)
	}
	return comment, nil
}
