package postgres

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Opt-in, en un esquema aislado que se borra al terminar:
//
//	POST_VISIBILITY_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestPostVisibility -v
//
// Bloqueos, perfiles privados, cuentas suspendidas y posts ocultos en feeds, detalle, likes y comentarios.
func TestPostVisibilityPostgres(t *testing.T) {
	dsn := os.Getenv("POST_VISIBILITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set POST_VISIBILITY_TEST_DATABASE_URL to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "post_visibility_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	params := parsed.Query()
	params.Set("options", "-c search_path="+schema)
	parsed.RawQuery = params.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE users(id UUID PRIMARY KEY, name TEXT, username TEXT, avatar_url TEXT, is_kyc_verified BOOLEAN DEFAULT FALSE,
			is_private BOOLEAN DEFAULT FALSE, followers TEXT[] DEFAULT '{}', following TEXT[] DEFAULT '{}', suspended_at TIMESTAMPTZ, deleted_at TIMESTAMPTZ)`,
		`CREATE TABLE posts(id UUID PRIMARY KEY, author_id UUID REFERENCES users(id), event_id UUID, community_id UUID, title TEXT,
			content TEXT, long_content TEXT, header_image_url TEXT, timestamp TIMESTAMPTZ DEFAULT NOW(), is_featured BOOLEAN DEFAULT FALSE, hidden_at TIMESTAMPTZ)`,
		`CREATE TABLE user_blocks(blocker_id UUID, blocked_id UUID, PRIMARY KEY(blocker_id, blocked_id))`,
		`CREATE TABLE post_likes(post_id UUID NOT NULL, user_id UUID NOT NULL, created_at TIMESTAMPTZ DEFAULT now(), PRIMARY KEY(post_id, user_id))`,
		`CREATE TABLE comments(id UUID PRIMARY KEY, target_type TEXT, target_id UUID, author_id UUID REFERENCES users(id), content TEXT, timestamp TIMESTAMPTZ)`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	viewer, blocker, private, follower, suspended, public := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	mustExec := func(q string, args ...interface{}) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{viewer, blocker, follower, public} {
		mustExec(`INSERT INTO users(id, name, username) VALUES ($1, 'x', $2)`, id, id)
	}
	mustExec(`INSERT INTO users(id, name, username, is_private, followers) VALUES ($1, 'x', $3, TRUE, ARRAY[$2])`, private, follower, private)
	mustExec(`INSERT INTO users(id, name, username, suspended_at) VALUES ($1, 'x', $2, NOW())`, suspended, suspended)
	mustExec(`INSERT INTO user_blocks(blocker_id, blocked_id) VALUES ($1, $2)`, blocker, viewer)

	posts := map[string]string{}
	for name, author := range map[string]string{"blocker": blocker, "private": private, "suspended": suspended, "public": public} {
		posts[name] = uuid.NewString()
		mustExec(`INSERT INTO posts(id, author_id, content, is_featured) VALUES ($1, $2, 'hola', TRUE)`, posts[name], author)
	}
	posts["hidden"] = uuid.NewString()
	mustExec(`INSERT INTO posts(id, author_id, content, hidden_at) VALUES ($1, $2, 'oculto', NOW())`, posts["hidden"], public)

	repo := &postRepository{db: db}

	// La cantidad de la cabecera del perfil es la de la grilla: sin los ocultos ni los de comunidades.
	mustExec(`INSERT INTO posts(id, author_id, community_id, content) VALUES ($1, $2, $3, 'muro')`, uuid.NewString(), public, uuid.NewString())
	for name, want := range map[string]int{public: 1, private: 1, suspended: 0, viewer: 0} {
		grid, err := repo.GetUserPosts(ctx, name, 50, 0)
		if err != nil {
			t.Fatal(err)
		}
		if count, err := (&userRepository{db: db}).CountUserPosts(ctx, name); err != nil || count != want || count != len(grid) {
			t.Errorf("CountUserPosts = %d (%v), want %d, grid %d", count, err, want, len(grid))
		}
	}

	ids := func(feed string, viewerID string) map[string]bool {
		t.Helper()
		var got []struct{ ID string }
		var err error
		switch feed {
		case "global":
			list, e := repo.GetGlobalPosts(ctx, viewerID, 50, 0)
			err = e
			for _, p := range list {
				got = append(got, struct{ ID string }{p.ID})
			}
		case "featured":
			list, e := repo.GetFeaturedPosts(ctx, viewerID, 50, 0)
			err = e
			for _, p := range list {
				got = append(got, struct{ ID string }{p.ID})
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, p := range got {
			out[p.ID] = true
		}
		return out
	}
	for _, feed := range []string{"global", "featured"} {
		seen := ids(feed, viewer)
		if seen[posts["blocker"]] || seen[posts["suspended"]] || seen[posts["private"]] || seen[posts["hidden"]] || !seen[posts["public"]] {
			t.Errorf("%s feed for viewer: %v", feed, seen)
		}
		if anon := ids(feed, ""); !anon[posts["blocker"]] || anon[posts["suspended"]] {
			t.Errorf("%s feed without session: %v", feed, anon)
		}
	}

	for name, want := range map[string]bool{"blocker": false, "private": false, "suspended": false, "hidden": false, "public": true} {
		_, err := repo.GetPostByID(ctx, posts[name], viewer)
		if got := err == nil; got != want {
			t.Errorf("GetPostByID(%s) visible=%v want %v (err %v)", name, got, want, err)
		}
		_, _, likeErr := repo.ToggleLike(ctx, posts[name], viewer)
		if got := likeErr == nil; got != want {
			t.Errorf("ToggleLike(%s) ok=%v want %v (err %v)", name, got, want, likeErr)
		}
		_, commentErr := repo.CreatePostComment(ctx, posts[name], viewer, "hola")
		if got := commentErr == nil; got != want {
			t.Errorf("CreatePostComment(%s) ok=%v want %v (err %v)", name, got, want, commentErr)
		}
		_, _, listErr := repo.GetPostComments(ctx, posts[name], viewer, 20, 0)
		if got := listErr == nil; got != want {
			t.Errorf("GetPostComments(%s) ok=%v want %v (err %v)", name, got, want, listErr)
		}
	}
	// Quien sigue al perfil privado sí lo ve.
	if _, err := repo.GetPostByID(ctx, posts["private"], follower); err != nil {
		t.Errorf("follower should see private post: %v", err)
	}
	if _, err := repo.GetPostByID(ctx, posts["private"], private); err != nil {
		t.Errorf("author should see own private post: %v", err)
	}
	// Comentarios de una cuenta suspendida no se listan.
	mustExec(`INSERT INTO comments(id, target_type, target_id, author_id, content, timestamp) VALUES ($1, 'post', $2, $3, 'spam', NOW())`, uuid.NewString(), posts["public"], suspended)
	comments, total, err := repo.GetPostComments(ctx, posts["public"], "", 20, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range comments {
		if c.AuthorID == suspended {
			t.Errorf("suspended author's comment listed")
		}
	}
	if total != len(comments) {
		t.Errorf("total %d != listed %d", total, len(comments))
	}
}
