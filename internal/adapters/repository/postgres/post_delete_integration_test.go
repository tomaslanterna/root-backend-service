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

// DeletePost borra el post con sus comentarios, likes y reacciones, y solo lo puede hacer su autor. Opt-in:
//
//	AFTERS_TEST_USE_LOCAL_ENV=1 go test ./internal/adapters/repository/postgres -run TestDeletePostPostgresIntegration -v
func TestDeletePostPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("AFTERS_TEST_DATABASE_URL")
	if dsn == "" && os.Getenv("AFTERS_TEST_USE_LOCAL_ENV") == "1" {
		values, err := godotenv.Read("../../../../.env")
		if err != nil {
			t.Fatal(err)
		}
		dsn = values["DATABASE_URL"]
	}
	if dsn == "" {
		t.Skip("set AFTERS_TEST_DATABASE_URL (or AFTERS_TEST_USE_LOCAL_ENV=1) to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "post_delete_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	params.Set("options", "-c search_path="+schema)
	parsed.RawQuery = params.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var actual string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&actual); err != nil || actual != schema {
		t.Fatalf("refusing to run fixtures outside the isolated schema: %q (%v)", actual, err)
	}

	author, other := uuid.NewString(), uuid.NewString()
	post, keep := uuid.NewString(), uuid.NewString()
	for _, statement := range []string{
		`CREATE TABLE users(id UUID PRIMARY KEY)`,
		`CREATE TABLE posts(id UUID PRIMARY KEY, author_id UUID REFERENCES users(id), header_image_url TEXT)`,
		`CREATE TABLE comments(id UUID PRIMARY KEY, target_type TEXT NOT NULL, target_id UUID NOT NULL)`,
		`CREATE TABLE post_likes(post_id UUID NOT NULL REFERENCES posts(id) ON DELETE CASCADE, user_id UUID NOT NULL)`,
		`CREATE TABLE post_reactions(post_id UUID NOT NULL REFERENCES posts(id) ON DELETE CASCADE, user_id UUID NOT NULL, emoji TEXT)`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	mustExec := func(query string, args ...interface{}) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(`INSERT INTO users(id) VALUES ($1), ($2)`, author, other)
	mustExec(`INSERT INTO posts(id, author_id, header_image_url) VALUES ($1, $2, $3), ($4, $2, NULL)`, post, author, "posts/"+author+"/a.jpg", keep)
	mustExec(`INSERT INTO comments(id, target_type, target_id) VALUES ($1, 'post', $3), ($2, 'post', $4)`, uuid.NewString(), uuid.NewString(), post, keep)
	mustExec(`INSERT INTO post_likes(post_id, user_id) VALUES ($1, $2), ($3, $2)`, post, other, keep)
	mustExec(`INSERT INTO post_reactions(post_id, user_id, emoji) VALUES ($1, $2, '🔥')`, post, other)

	count := func(query string, args ...interface{}) int {
		t.Helper()
		var n int
		if err := db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	repo := NewPostRepository(db)

	if _, err := repo.DeletePost(ctx, post, other); !errors.Is(err, domain.ErrNotPostAuthor) {
		t.Fatalf("otra persona: err = %v, want ErrNotPostAuthor", err)
	}
	if count(`SELECT COUNT(*) FROM posts WHERE id = $1`, post) != 1 {
		t.Fatal("el post de otra persona no se tiene que borrar")
	}

	image, err := repo.DeletePost(ctx, post, author)
	if err != nil || image != "posts/"+author+"/a.jpg" {
		t.Fatalf("DeletePost = %q, %v", image, err)
	}
	if n := count(`SELECT COUNT(*) FROM posts WHERE id = $1`, post); n != 0 {
		t.Fatalf("post still there (%d)", n)
	}
	if n := count(`SELECT COUNT(*) FROM comments WHERE target_id = $1`, post); n != 0 {
		t.Fatalf("comments of the deleted post left: %d", n)
	}
	if n := count(`SELECT COUNT(*) FROM post_likes WHERE post_id = $1`, post) + count(`SELECT COUNT(*) FROM post_reactions WHERE post_id = $1`, post); n != 0 {
		t.Fatalf("likes/reactions left: %d", n)
	}
	if count(`SELECT COUNT(*) FROM comments WHERE target_id = $1`, keep) != 1 || count(`SELECT COUNT(*) FROM post_likes WHERE post_id = $1`, keep) != 1 {
		t.Fatal("touched another post's comments or likes")
	}

	if _, err := repo.DeletePost(ctx, post, author); !errors.Is(err, domain.ErrPostNotFound) {
		t.Fatalf("de nuevo: err = %v, want ErrPostNotFound", err)
	}
	if _, err := repo.DeletePost(ctx, "no-es-uuid", author); !errors.Is(err, domain.ErrPostNotFound) {
		t.Fatalf("id inválido: err = %v, want ErrPostNotFound", err)
	}
}
