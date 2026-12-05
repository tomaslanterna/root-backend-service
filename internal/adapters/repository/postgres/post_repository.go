package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type postRepository struct {
	db *sql.DB
	// likesTableReady: post_likes se crea la primera vez que alguien da like (no está en ningún InitSchema).
	// Antes corría CREATE TABLE IF NOT EXISTS en cada like: un viaje extra a la base y DDL en cada pedido.
	likesTableMu    sync.Mutex
	likesTableReady bool
}

func NewPostRepository(db *sql.DB) ports.PostRepository {
	return &postRepository{db: db}
}

// postVisibleSQL es la condición para que quien mira (viewerParam, texto; '' sin sesión) pueda ver el post p de
// autor u: no está oculto por moderación, el autor no está suspendido, no hay un bloqueo entre los dos y, si el
// perfil es privado, quien mira es el autor o lo sigue. Los posts de comunidades no dependen del perfil del autor.
func postVisibleSQL(viewerParam string) string {
	return `p.hidden_at IS NULL AND u.suspended_at IS NULL AND (p.community_id IS NOT NULL
		OR NOT COALESCE(u.is_private, false) OR u.id::text = ` + viewerParam + `
		OR ` + viewerParam + ` = ANY(COALESCE(u.followers, '{}'::text[]))) AND ` + notBlockedSQL("p.author_id", viewerParam)
}

// postVisibleTo responde si el post existe y quien mira lo puede ver (ver postVisibleSQL). Un id que no es UUID no existe.
func postVisibleTo(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...interface{}) *sql.Row
}, postID, viewerID string) (bool, error) {
	var visible bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM posts p LEFT JOIN users u ON u.id = p.author_id
		WHERE p.id = $1::uuid AND `+postVisibleSQL("$2")+`)`, uuidArg(postID), viewerID).Scan(&visible)
	return visible, err
}

// GetGlobalPosts: feed global. viewerID ('' sin sesión) saca los posts de personas bloqueadas en cualquier sentido.
func (r *postRepository) GetGlobalPosts(ctx context.Context, viewerID string, limit, offset int) ([]domain.Post, error) {
	query := `
		SELECT 
			p.id, p.author_id, p.event_id, p.community_id, p.title, p.content, p.long_content, 
			p.header_image_url, p.timestamp, p.is_featured,
			COALESCE(u.name, ''), COALESCE(u.avatar_url, ''), COALESCE(u.is_kyc_verified, false), COALESCE(u.username, '')
		FROM posts p
		LEFT JOIN users u ON p.author_id = u.id
		-- Los perfiles privados no aparecen en el feed global: sus posts los ven sus seguidores.
		WHERE p.community_id IS NULL AND p.hidden_at IS NULL AND NOT COALESCE(u.is_private, false)
			AND u.suspended_at IS NULL AND ` + notBlockedSQL("p.author_id", "$3") + `
		ORDER BY p.timestamp DESC
		LIMIT $1 OFFSET $2
	`
	rows, err := r.db.QueryContext(ctx, query, limit, offset, viewerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var posts []domain.Post
	for rows.Next() {
		var p domain.Post
		err := rows.Scan(
			&p.ID, &p.AuthorID, &p.EventID, &p.CommunityID, &p.Title,
			&p.Content, &p.LongContent, &p.HeaderImageURL, &p.Timestamp, &p.IsFeatured,
			&p.AuthorName, &p.AuthorAvatar, &p.IsVerified, &p.AuthorUsername,
		)
		if err != nil {
			return nil, err
		}
		p.Tags = []string{}
		p.LikesCount = 0 // Temporal hardcode
		posts = append(posts, p)
	}

	// Un corte a mitad de la iteración devolvía una página parcial (y has_more=false) sin error.
	return posts, rows.Err()
}

func (r *postRepository) GetFeaturedPosts(ctx context.Context, viewerID string, limit, offset int) ([]domain.Post, error) {
	query := `
		SELECT 
			p.id, p.author_id, p.event_id, p.community_id, p.title, p.content, p.long_content, 
			p.header_image_url, p.timestamp, p.is_featured,
			COALESCE(u.name, ''), COALESCE(u.avatar_url, ''), COALESCE(u.is_kyc_verified, false), COALESCE(u.username, '')
		FROM posts p
		LEFT JOIN users u ON p.author_id = u.id
		WHERE p.is_featured = TRUE AND p.community_id IS NULL AND p.hidden_at IS NULL AND NOT COALESCE(u.is_private, false)
			AND u.suspended_at IS NULL AND ` + notBlockedSQL("p.author_id", "$3") + `
		ORDER BY p.timestamp DESC
		LIMIT $1 OFFSET $2
	`
	rows, err := r.db.QueryContext(ctx, query, limit, offset, viewerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var posts []domain.Post
	for rows.Next() {
		var p domain.Post
		err := rows.Scan(
			&p.ID, &p.AuthorID, &p.EventID, &p.CommunityID, &p.Title,
			&p.Content, &p.LongContent, &p.HeaderImageURL, &p.Timestamp, &p.IsFeatured,
			&p.AuthorName, &p.AuthorAvatar, &p.IsVerified, &p.AuthorUsername,
		)
		if err != nil {
			return nil, err
		}
		p.Tags = []string{}
		p.LikesCount = 0
		posts = append(posts, p)
	}

	// Un corte a mitad de la iteración devolvía una página parcial (y has_more=false) sin error.
	return posts, rows.Err()
}

func (r *postRepository) GetFollowingPosts(ctx context.Context, userID string, limit, offset int) ([]domain.Post, error) {
	query := `
		SELECT 
			p.id, p.author_id, p.event_id, p.community_id, p.title, p.content, p.long_content, 
			p.header_image_url, p.timestamp, p.is_featured,
			COALESCE(u.name, ''), COALESCE(u.avatar_url, ''), COALESCE(u.is_kyc_verified, false), COALESCE(u.username, '')
		FROM posts p
		LEFT JOIN users u ON p.author_id = u.id
		JOIN users viewer ON viewer.id = $1::uuid
		WHERE p.author_id::text = ANY(COALESCE(viewer.following, '{}'::text[])) AND p.hidden_at IS NULL AND NOT p.is_wall_post
			AND u.suspended_at IS NULL
		ORDER BY p.timestamp DESC
		LIMIT $2 OFFSET $3
	`
	rows, err := r.db.QueryContext(ctx, query, uuidArg(userID), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var posts []domain.Post
	for rows.Next() {
		var p domain.Post
		err := rows.Scan(
			&p.ID, &p.AuthorID, &p.EventID, &p.CommunityID, &p.Title,
			&p.Content, &p.LongContent, &p.HeaderImageURL, &p.Timestamp, &p.IsFeatured,
			&p.AuthorName, &p.AuthorAvatar, &p.IsVerified, &p.AuthorUsername,
		)
		if err != nil {
			return nil, err
		}
		p.Tags = []string{}
		p.LikesCount = 0
		posts = append(posts, p)
	}

	// Un corte a mitad de la iteración devolvía una página parcial (y has_more=false) sin error.
	return posts, rows.Err()
}

// GetUserPosts devuelve los posts de un perfil (fuera de comunidades), del más nuevo al más viejo.
// Quien llama ya verificó que el perfil se puede ver.
func (r *postRepository) GetUserPosts(ctx context.Context, authorID string, limit, offset int) ([]domain.Post, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT
			p.id, p.author_id, p.event_id, p.community_id, p.title, p.content, p.long_content,
			p.header_image_url, p.timestamp, p.is_featured,
			COALESCE(u.name, ''), COALESCE(u.avatar_url, ''), COALESCE(u.is_kyc_verified, false), COALESCE(u.username, '')
		FROM posts p
		JOIN users u ON p.author_id = u.id
		WHERE p.author_id = $1::uuid AND p.community_id IS NULL AND p.hidden_at IS NULL AND u.suspended_at IS NULL
		ORDER BY p.timestamp DESC
		LIMIT $2 OFFSET $3
	`, uuidArg(authorID), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	posts := make([]domain.Post, 0)
	for rows.Next() {
		var p domain.Post
		if err := rows.Scan(
			&p.ID, &p.AuthorID, &p.EventID, &p.CommunityID, &p.Title,
			&p.Content, &p.LongContent, &p.HeaderImageURL, &p.Timestamp, &p.IsFeatured,
			&p.AuthorName, &p.AuthorAvatar, &p.IsVerified, &p.AuthorUsername,
		); err != nil {
			return nil, err
		}
		p.Tags = []string{}
		posts = append(posts, p)
	}
	return posts, rows.Err()
}

// errPostNotFound usa el mismo texto que ya reconocen los handlers ("post not found" → 404).
var errPostNotFound = errors.New("post not found")

func (r *postRepository) GetPostByID(ctx context.Context, id string, currentUserID string) (*domain.Post, error) {
	query := `
		SELECT 
			p.id, p.author_id, p.event_id, p.community_id, p.title, p.content, p.long_content, 
			p.header_image_url, p.timestamp, p.is_featured,
			COALESCE(u.name, ''), COALESCE(u.avatar_url, ''), COALESCE(u.is_kyc_verified, false), COALESCE(u.username, ''),
			COALESCE((SELECT COUNT(*) FROM post_likes WHERE post_id = p.id), 0) AS likes_count,
			EXISTS(SELECT 1 FROM post_likes WHERE post_id = p.id AND user_id = $3::uuid) AS is_liked
		FROM posts p
		LEFT JOIN users u ON p.author_id = u.id
		WHERE p.id = $1 AND ` + postVisibleSQL("$2") + `
	`
	var p domain.Post
	err := r.db.QueryRowContext(ctx, query, id, currentUserID, uuidArg(currentUserID)).Scan(
		&p.ID, &p.AuthorID, &p.EventID, &p.CommunityID, &p.Title,
		&p.Content, &p.LongContent, &p.HeaderImageURL, &p.Timestamp, &p.IsFeatured,
		&p.AuthorName, &p.AuthorAvatar, &p.IsVerified, &p.AuthorUsername,
		&p.LikesCount, &p.IsLiked,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, errPostNotFound
		}
		return nil, err
	}
	p.Tags = []string{}
	return &p, nil
}

// ensureLikesTable crea post_likes una sola vez por proceso. Si falla, se reintenta en el próximo like
// (igual que antes, el error se ignora: si la tabla no existe, la consulta siguiente lo reporta).
func (r *postRepository) ensureLikesTable(ctx context.Context) {
	r.likesTableMu.Lock()
	defer r.likesTableMu.Unlock()
	if r.likesTableReady {
		return
	}
	if _, err := r.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS post_likes (
			post_id UUID NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
			user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
			PRIMARY KEY (post_id, user_id)
		)
	`); err == nil {
		r.likesTableReady = true
	}
}

func (r *postRepository) ToggleLike(ctx context.Context, postID, userID string) (bool, int, error) {
	r.ensureLikesTable(ctx)

	// Solo se puede likear un post que quien llama puede ver (no oculto, sin bloqueo, perfil privado solo seguidores).
	if visible, err := postVisibleTo(ctx, r.db, postID, userID); err != nil {
		return false, 0, fmt.Errorf("checking post: %w", err)
	} else if !visible {
		return false, 0, errPostNotFound
	}

	var exists bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM post_likes WHERE post_id = $1 AND user_id = $2)`, postID, userID).Scan(&exists)
	if err != nil {
		return false, 0, fmt.Errorf("checking like: %w", err)
	}

	liked := false
	if exists {
		_, err = r.db.ExecContext(ctx, `DELETE FROM post_likes WHERE post_id = $1 AND user_id = $2`, postID, userID)
		if err != nil {
			return false, 0, fmt.Errorf("deleting like: %w", err)
		}
		liked = false
	} else {
		_, err = r.db.ExecContext(ctx, `INSERT INTO post_likes (post_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, postID, userID)
		if err != nil {
			return false, 0, fmt.Errorf("inserting like: %w", err)
		}
		liked = true
	}

	var count int
	err = r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM post_likes WHERE post_id = $1`, postID).Scan(&count)
	if err != nil {
		return liked, 0, fmt.Errorf("counting likes: %w", err)
	}

	return liked, count, nil
}

func (r *postRepository) GetCommunityPosts(ctx context.Context, communityID string, limit, offset int) ([]domain.Post, int, error) {
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM posts WHERE community_id = $1::uuid AND hidden_at IS NULL AND NOT is_wall_post`, uuidArg(communityID)).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count community announcements: %w", err)
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT p.id, p.author_id, p.event_id, p.community_id, p.title, p.content,
			p.long_content, p.header_image_url, p.timestamp, p.is_featured, p.is_pinned,
			COALESCE(u.name, ''), COALESCE(u.avatar_url, ''), COALESCE(u.is_kyc_verified, false), COALESCE(u.username, '')
		FROM posts p
		LEFT JOIN users u ON p.author_id = u.id
		-- Solo anuncios: las publicaciones de los miembros en el muro salen por /communities/{id}/wall.
		WHERE p.community_id = $1::uuid AND p.hidden_at IS NULL AND NOT p.is_wall_post
		ORDER BY p.is_pinned DESC, p.timestamp DESC, p.id DESC
		LIMIT $2 OFFSET $3`, uuidArg(communityID), limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("list community announcements: %w", err)
	}
	defer rows.Close()

	posts := make([]domain.Post, 0)
	for rows.Next() {
		var post domain.Post
		if err := rows.Scan(
			&post.ID, &post.AuthorID, &post.EventID, &post.CommunityID, &post.Title,
			&post.Content, &post.LongContent, &post.HeaderImageURL, &post.Timestamp,
			&post.IsFeatured, &post.IsPinned, &post.AuthorName, &post.AuthorAvatar, &post.IsVerified, &post.AuthorUsername,
		); err != nil {
			return nil, 0, fmt.Errorf("scan community announcement: %w", err)
		}
		post.Tags = []string{}
		posts = append(posts, post)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate community announcements: %w", err)
	}
	return posts, total, nil
}

func (r *postRepository) GetPostComments(ctx context.Context, postID, viewerID string, limit, offset int) ([]domain.EventComment, int, error) {
	if visible, err := postVisibleTo(ctx, r.db, postID, viewerID); err != nil {
		return nil, 0, err
	} else if !visible {
		return nil, 0, errPostNotFound
	}
	var total int
	if err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM comments c LEFT JOIN users u ON u.id = c.author_id
		WHERE c.target_type = 'post' AND c.target_id = $1::uuid AND u.suspended_at IS NULL
		AND `+notBlockedSQL("c.author_id", "$2"), uuidArg(postID), viewerID).Scan(&total); err != nil {
		return nil, 0, err
	}

	rows, err := r.db.QueryContext(ctx, `
		SELECT c.id, c.target_id, c.author_id,
			COALESCE(u.name, 'Usuario'), COALESCE(u.username, 'usuario'),
			u.avatar_url, COALESCE(u.is_kyc_verified, false), c.content, COALESCE(c.timestamp, NOW())
		FROM comments c LEFT JOIN users u ON c.author_id = u.id
		WHERE c.target_type = 'post' AND c.target_id = $1::uuid AND u.suspended_at IS NULL AND `+notBlockedSQL("c.author_id", "$4")+`
		ORDER BY c.timestamp DESC, c.id DESC LIMIT $2 OFFSET $3`, uuidArg(postID), limit, offset, viewerID)
	if err != nil {
		return nil, 0, err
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
			return nil, 0, err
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
		return nil, 0, err
	}
	return comments, total, nil
}

func (r *postRepository) CreatePostComment(ctx context.Context, postID, authorID, content string) (*domain.EventComment, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Antes alcanzaba con que el post existiera: se podía comentar un post oculto por moderación, uno de un perfil
	// privado que no se sigue o el de alguien que te bloqueó.
	visible, err := postVisibleTo(ctx, tx, postID, authorID)
	if err != nil {
		return nil, err
	}
	if !visible {
		return nil, errPostNotFound
	}

	comment := &domain.EventComment{TargetID: postID, AuthorID: authorID, Content: content}
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO comments (id, target_type, target_id, author_id, content, timestamp)
		SELECT gen_random_uuid(), 'post', $1::uuid, u.id, $3, NOW()
		FROM posts p, users u WHERE p.id = $1::uuid AND u.id = $2::uuid
		RETURNING id, timestamp`, postID, authorID, content).Scan(&comment.ID, &comment.Timestamp); err != nil {
		return nil, err
	}

	var avatarURL sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT name, username, avatar_url, COALESCE(is_kyc_verified, false) FROM users WHERE id = $1::uuid`, uuidArg(authorID)).Scan(
		&comment.AuthorName, &comment.AuthorUsername, &avatarURL, &comment.IsVerified,
	); err != nil {
		return nil, err
	}
	if avatarURL.Valid {
		comment.AuthorAvatar = &avatarURL.String
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return comment, nil
}

func (r *postRepository) CreatePost(ctx context.Context, post *domain.Post) error {
	query := `
		INSERT INTO posts (id, author_id, community_id, event_id, title, content, long_content, header_image_url, timestamp, is_featured)
		VALUES (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $7, NOW(), false)
		RETURNING id, timestamp
	`
	var communityID, eventID sql.NullString
	if post.CommunityID != nil && *post.CommunityID != "" {
		communityID = sql.NullString{String: *post.CommunityID, Valid: true}
	}
	if post.EventID != nil && *post.EventID != "" {
		eventID = sql.NullString{String: *post.EventID, Valid: true}
	}

	err := r.db.QueryRowContext(ctx, query,
		post.AuthorID,
		communityID,
		eventID,
		post.Title,
		post.Content,
		post.LongContent,
		post.HeaderImageURL,
	).Scan(&post.ID, &post.Timestamp)

	return err
}

// DeletePost borra el post de authorID en una transacción: primero sus comentarios (comments no tiene FK a posts) y
// después el post, que se lleva sus likes y reacciones por ON DELETE CASCADE. Las denuncias quedan (guardan una copia
// del contenido). Devuelve la imagen que tenía para que se borre del almacenamiento.
func (r *postRepository) DeletePost(ctx context.Context, postID, authorID string) (string, error) {
	id := uuidArg(postID)
	if id == nil {
		return "", domain.ErrPostNotFound
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("delete post: begin: %w", err)
	}
	defer tx.Rollback()

	var owner string
	var image sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT author_id::text, header_image_url FROM posts WHERE id = $1::uuid FOR UPDATE`, id).Scan(&owner, &image)
	if errors.Is(err, sql.ErrNoRows) {
		return "", domain.ErrPostNotFound
	}
	if err != nil {
		return "", fmt.Errorf("delete post: load: %w", err)
	}
	if owner != authorID {
		return "", domain.ErrNotPostAuthor
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM comments WHERE target_type = 'post' AND target_id = $1::uuid`, id); err != nil {
		return "", fmt.Errorf("delete post: comments: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM posts WHERE id = $1::uuid`, id); err != nil {
		return "", fmt.Errorf("delete post: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("delete post: commit: %w", err)
	}
	return image.String, nil
}
