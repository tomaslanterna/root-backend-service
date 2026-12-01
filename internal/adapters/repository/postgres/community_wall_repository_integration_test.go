package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/joho/godotenv"
	"github.com/lib/pq"
	"root-backend-service/internal/core/domain"
)

// Opt-in: crea un esquema aleatorio con las tablas mínimas y lo borra al terminar. No toca datos reales.
//
//	COMMUNITY_WALL_TEST_USE_LOCAL_ENV=1 go test ./internal/adapters/repository/postgres -run TestCommunityWallPostgresIntegration -v
//
// o definir COMMUNITY_WALL_TEST_DATABASE_URL con una base de pruebas.
func TestCommunityWallPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("COMMUNITY_WALL_TEST_DATABASE_URL")
	if dsn == "" && os.Getenv("COMMUNITY_WALL_TEST_USE_LOCAL_ENV") == "1" {
		values, err := godotenv.Read("../../../../.env")
		if err != nil {
			t.Fatal(err)
		}
		dsn = values["DATABASE_URL"]
	}
	if dsn == "" {
		t.Skip("set COMMUNITY_WALL_TEST_DATABASE_URL (or COMMUNITY_WALL_TEST_USE_LOCAL_ENV=1) to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "community_wall_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`); err != nil {
			t.Errorf("isolated schema cleanup: %v", err)
		}
	}()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	parsed.Host = strings.Replace(parsed.Host, "-pooler.", ".", 1)
	params := parsed.Query()
	// public queda al final para encontrar extensiones ya instaladas (unaccent, gen_random_uuid).
	params.Set("options", "-c search_path="+schema+",public")
	parsed.RawQuery = params.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(4)
	var actual string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&actual); err != nil || actual != schema {
		t.Fatalf("refusing to run fixtures outside the isolated schema: %q (%v)", actual, err)
	}

	// Columnas como en producción (posts.timestamp y comments.timestamp sin zona horaria).
	for _, statement := range []string{
		`CREATE TABLE users(id UUID PRIMARY KEY, name TEXT NOT NULL DEFAULT '', username TEXT UNIQUE NOT NULL, avatar_url TEXT,
 is_kyc_verified BOOLEAN DEFAULT FALSE, role VARCHAR NOT NULL DEFAULT 'USER', is_private BOOLEAN DEFAULT FALSE,
 followers TEXT[] DEFAULT '{}', following TEXT[] DEFAULT '{}', suspended_at TIMESTAMPTZ)`,
		`CREATE TABLE user_blocks(blocker_id UUID NOT NULL, blocked_id UUID NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY(blocker_id, blocked_id))`,
		`CREATE TABLE events(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), title VARCHAR NOT NULL, date TIMESTAMP NOT NULL)`,
		`CREATE TABLE communities(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), name VARCHAR NOT NULL, pr_owner_id UUID, cover_image_url TEXT,
 description TEXT, created_at TIMESTAMP DEFAULT now(), country_id VARCHAR)`,
		`CREATE TABLE community_members(community_id UUID NOT NULL, user_id UUID NOT NULL, joined_at TIMESTAMP DEFAULT now())`,
		`CREATE TABLE posts(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), author_id UUID, event_id UUID, community_id UUID, title VARCHAR,
 content TEXT NOT NULL, long_content TEXT, header_image_url TEXT, timestamp TIMESTAMP DEFAULT now(), is_featured BOOLEAN DEFAULT FALSE,
 hidden_at TIMESTAMPTZ)`,
		`CREATE TABLE comments(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), target_type VARCHAR NOT NULL, target_id UUID NOT NULL,
 author_id UUID, content TEXT NOT NULL, timestamp TIMESTAMP DEFAULT now())`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}

	communities := NewCommunityRepository(db).(*communityRepository)
	for i := 0; i < 2; i++ {
		if err := communities.InitSchema(ctx); err != nil {
			t.Fatalf("schema run %d (must be idempotent): %v", i+1, err)
		}
	}
	wall := NewCommunityWallRepository(db)
	posts := NewPostRepository(db)

	owner, ana, beto, caro := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	community, other := uuid.NewString(), uuid.NewString()
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO users(id, name, username, role, following) VALUES ($1,'Owner','owner','RRPP','{}'), ($2,'Ana','ana','USER',ARRAY[$1::text]),
		 ($3,'Beto','beto','USER',ARRAY[$2::text]), ($4,'Caro','caro','USER','{}')`, []any{owner, ana, beto, caro}},
		{`INSERT INTO user_blocks(blocker_id, blocked_id) VALUES ($1, $2)`, []any{ana, caro}},
		{`INSERT INTO communities(id, name, slug, category, pr_owner_id, country_id) VALUES ($1,'Techno','techno-test','general',$3,'UY'),
		 ($2,'Otra','otra-test','general',NULL,'UY')`, []any{community, other, owner}},
		// joined_at en el pasado: lo que se publica después cuenta como no leído.
		{`INSERT INTO community_members(community_id, user_id, joined_at) VALUES ($1,$2,now()-interval '1 day'),($1,$3,now()-interval '1 day'),($1,$4,now()-interval '1 day')`,
			[]any{community, ana, beto, caro}},
	} {
		if _, err := db.ExecContext(ctx, statement.query, statement.args...); err != nil {
			t.Fatal(err)
		}
	}

	announcementID, err := wall.CreateWallPost(ctx, community, owner, "Nueva fecha el sábado", true)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	anaPost, err := wall.CreateWallPost(ctx, community, ana, "¿Alguien va?", false)
	if err != nil {
		t.Fatal(err)
	}
	caroPost, err := wall.CreateWallPost(ctx, community, caro, "Hola a todos", false)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("el muro trae anuncios y publicaciones sin las de personas bloqueadas", func(t *testing.T) {
		list, total, err := wall.ListWallPosts(ctx, community, ana, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		if total != 2 || len(list) != 2 {
			t.Fatalf("Ana must not see Caro (blocked): total %d %+v", total, list)
		}
		if list[0].ID != anaPost || list[0].Kind != domain.WallPostKindPost || list[0].AuthorRole != "MEMBER" {
			t.Fatalf("newest first, member post: %+v", list[0])
		}
		if list[1].ID != announcementID || list[1].Kind != domain.WallPostKindAnnouncement || list[1].AuthorRole != "RRPP" {
			t.Fatalf("announcement by the owner: %+v", list[1])
		}
		if _, total, _ := wall.ListWallPosts(ctx, community, beto, 10, 0); total != 3 {
			t.Fatalf("Beto sees everything: %d", total)
		}
	})

	t.Run("anuncios, no leídos y feed de seguidos no incluyen las publicaciones de miembros", func(t *testing.T) {
		announcements, total, err := posts.GetCommunityPosts(ctx, community, 10, 0)
		if err != nil || total != 1 || len(announcements) != 1 || announcements[0].ID != announcementID {
			t.Fatalf("announcements: %v %d %+v", err, total, announcements)
		}
		detail, err := communities.GetCommunityByIDOrSlug(ctx, "techno-test", beto)
		if err != nil || detail.UnreadCount != 1 || !detail.IsMember || detail.CanPublish {
			t.Fatalf("unread must count announcements only: %v %+v", err, detail)
		}
		following, err := posts.GetFollowingPosts(ctx, beto, 10, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, post := range following {
			if post.ID == anaPost {
				t.Fatal("wall posts must stay inside the community")
			}
		}
	})

	t.Run("me gusta: pone, saca y lo refleja el muro", func(t *testing.T) {
		liked, count, err := wall.ToggleWallLike(ctx, community, anaPost, beto)
		if err != nil || !liked || count != 1 {
			t.Fatalf("like: %v %v %d", err, liked, count)
		}
		post, err := wall.GetWallPost(ctx, community, anaPost, beto)
		if err != nil || post.LikesCount != 1 || !post.IsLiked {
			t.Fatalf("after like: %v %+v", err, post)
		}
		if post, _ := wall.GetWallPost(ctx, community, anaPost, ana); post.IsLiked {
			t.Fatal("isLiked is per viewer")
		}
		liked, count, err = wall.ToggleWallLike(ctx, community, anaPost, beto)
		if err != nil || liked || count != 0 {
			t.Fatalf("unlike: %v %v %d", err, liked, count)
		}
	})

	t.Run("reacciones con emoji agrupadas por emoji", func(t *testing.T) {
		if _, err := wall.ToggleWallReaction(ctx, community, anaPost, beto, "🔥"); err != nil {
			t.Fatal(err)
		}
		if _, err := wall.ToggleWallReaction(ctx, community, anaPost, ana, "🔥"); err != nil {
			t.Fatal(err)
		}
		reactions, err := wall.ToggleWallReaction(ctx, community, anaPost, beto, "😂")
		if err != nil {
			t.Fatal(err)
		}
		if len(reactions) != 2 || reactions[0] != (domain.WallReaction{Emoji: "🔥", Count: 2, Reacted: true}) || reactions[1] != (domain.WallReaction{Emoji: "😂", Count: 1, Reacted: true}) {
			t.Fatalf("reactions: %+v", reactions)
		}
		reactions, err = wall.ToggleWallReaction(ctx, community, anaPost, beto, "🔥")
		if err != nil || len(reactions) != 2 || reactions[0] != (domain.WallReaction{Emoji: "🔥", Count: 1, Reacted: false}) {
			t.Fatalf("toggle off: %v %+v", err, reactions)
		}
		post, _ := wall.GetWallPost(ctx, community, anaPost, ana)
		if len(post.Reactions) != 2 || !post.Reactions[0].Reacted || post.Reactions[1].Reacted {
			t.Fatalf("list reactions for Ana: %+v", post.Reactions)
		}
	})

	t.Run("comentarios del más viejo al más nuevo, contados y sin bloqueados", func(t *testing.T) {
		first, err := wall.CreateWallComment(ctx, community, announcementID, beto, "Yo voy")
		if err != nil || first.AuthorUsername != "beto" || first.TargetID != announcementID {
			t.Fatalf("comment: %v %+v", err, first)
		}
		time.Sleep(10 * time.Millisecond)
		if _, err := wall.CreateWallComment(ctx, community, announcementID, caro, "Yo también"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
		if _, err := wall.CreateWallComment(ctx, community, announcementID, owner, "¡Los esperamos!"); err != nil {
			t.Fatal(err)
		}
		comments, total, err := wall.ListWallComments(ctx, community, announcementID, ana, 50, 0)
		if err != nil || total != 2 || len(comments) != 2 || comments[0].Content != "Yo voy" || comments[1].Content != "¡Los esperamos!" {
			t.Fatalf("Ana's comments: %v %d %+v", err, total, comments)
		}
		if _, total, _ := wall.ListWallComments(ctx, community, announcementID, beto, 50, 0); total != 3 {
			t.Fatalf("Beto sees all comments: %d", total)
		}
		post, _ := wall.GetWallPost(ctx, community, announcementID, ana)
		if post.CommentsCount != 2 {
			t.Fatalf("commentsCount for Ana: %d", post.CommentsCount)
		}
	})

	t.Run("publicaciones ocultas, de otra comunidad o de bloqueados no se pueden usar", func(t *testing.T) {
		if _, _, err := wall.ToggleWallLike(ctx, other, anaPost, beto); !errors.Is(err, domain.ErrCommunityTargetNotFound) {
			t.Fatalf("other community: %v", err)
		}
		if _, err := wall.CreateWallComment(ctx, community, caroPost, ana, "hola"); !errors.Is(err, domain.ErrCommunityTargetNotFound) {
			t.Fatalf("blocked author: %v", err)
		}
		if _, err := db.ExecContext(ctx, `UPDATE posts SET hidden_at = now() WHERE id = $1`, anaPost); err != nil {
			t.Fatal(err)
		}
		if _, err := wall.ToggleWallReaction(ctx, community, anaPost, beto, "🔥"); !errors.Is(err, domain.ErrCommunityTargetNotFound) {
			t.Fatalf("hidden post: %v", err)
		}
		if _, _, err := wall.ListWallComments(ctx, community, anaPost, beto, 10, 0); !errors.Is(err, domain.ErrCommunityTargetNotFound) {
			t.Fatalf("hidden post comments: %v", err)
		}
		if _, err := wall.GetWallPost(ctx, community, "not-a-uuid", beto); !errors.Is(err, domain.ErrCommunityTargetNotFound) {
			t.Fatalf("bad id: %v", err)
		}
	})
}
