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
	"github.com/joho/godotenv"
	"github.com/lib/pq"
)

// ToggleLike crea post_likes la primera vez y después ya no repite el CREATE TABLE. Opt-in:
//
//	AFTERS_TEST_USE_LOCAL_ENV=1 go test ./internal/adapters/repository/postgres -run TestToggleLikePostgresIntegration -v
func TestToggleLikePostgresIntegration(t *testing.T) {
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
	schema := "post_likes_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	userID, postID := uuid.NewString(), uuid.NewString()
	for _, statement := range []string{
		// Columnas que usa la condición de visibilidad de los posts (postVisibleSQL).
		`CREATE TABLE users(id UUID PRIMARY KEY, is_private BOOLEAN, followers TEXT[], suspended_at TIMESTAMPTZ)`,
		`CREATE TABLE posts(id UUID PRIMARY KEY, author_id UUID REFERENCES users(id), community_id UUID, hidden_at TIMESTAMPTZ)`,
		`CREATE TABLE user_blocks(blocker_id UUID NOT NULL, blocked_id UUID NOT NULL, PRIMARY KEY(blocker_id, blocked_id))`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO users(id) VALUES ($1)`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO posts(id, author_id) VALUES ($1, $2)`, postID, userID); err != nil {
		t.Fatal(err)
	}

	repo := NewPostRepository(db).(*postRepository)
	liked, count, err := repo.ToggleLike(ctx, postID, userID)
	if err != nil || !liked || count != 1 {
		t.Fatalf("first like: %v %d %v", liked, count, err)
	}
	if !repo.likesTableReady {
		t.Fatal("expected the table check to be remembered after it succeeded")
	}
	// Si la tabla se borrara por fuera, el repositorio ya no la recrea: confirma que no corre DDL en cada like.
	if _, err := db.ExecContext(ctx, `ALTER TABLE post_likes RENAME TO post_likes_moved`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.ToggleLike(ctx, postID, userID); err == nil {
		t.Fatal("expected no CREATE TABLE on the second like")
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE post_likes_moved RENAME TO post_likes`); err != nil {
		t.Fatal(err)
	}
	liked, count, err = repo.ToggleLike(ctx, postID, userID)
	if err != nil || liked || count != 0 {
		t.Fatalf("unlike: %v %d %v", liked, count, err)
	}
}
