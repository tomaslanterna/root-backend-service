package postgres

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"root-backend-service/internal/core/domain"
)

// Opt-in, en un esquema aislado que se borra al terminar:
//
//	DIRECT_CHAT_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestCreateDirectChatConcurrent -v
func TestCreateDirectChatConcurrent(t *testing.T) {
	dsn := os.Getenv("DIRECT_CHAT_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set DIRECT_CHAT_TEST_DATABASE_URL to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "direct_chat_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	db.SetMaxOpenConns(8)
	for _, stmt := range []string{
		`CREATE TABLE users(id UUID PRIMARY KEY, deleted_at TIMESTAMPTZ)`,
		`CREATE TABLE chats(id UUID PRIMARY KEY, type VARCHAR NOT NULL, last_message TEXT, created_at TIMESTAMPTZ, updated_at TIMESTAMPTZ)`,
		`CREATE TABLE chat_participants(chat_id UUID REFERENCES chats(id), user_id UUID REFERENCES users(id), joined_at TIMESTAMPTZ, PRIMARY KEY(chat_id, user_id))`,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	a, b := uuid.NewString(), uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO users(id) VALUES ($1), ($2)`, a, b); err != nil {
		t.Fatal(err)
	}
	repo := &chatRepository{db: db}

	var wg sync.WaitGroup
	ids := make([]string, 8)
	errs := make([]error, 8)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			from, to := a, b
			if i%2 == 1 {
				from, to = b, a
			}
			now := time.Now()
			ids[i], errs[i] = repo.CreateDirectChat(ctx, &domain.Chat{ID: uuid.NewString(), Type: domain.ChatTypeDirect, CreatedAt: now, UpdatedAt: now}, from, to)
		}(i)
	}
	wg.Wait()
	for i := range ids {
		if errs[i] != nil {
			t.Fatalf("request %d: %v", i, errs[i])
		}
		if ids[i] != ids[0] {
			t.Fatalf("concurrent requests created different chats: %v", ids)
		}
	}
	var chats int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM chats`).Scan(&chats); err != nil || chats != 1 {
		t.Fatalf("chats = %d (%v), want 1", chats, err)
	}

	// Destino inexistente: error y ningún chat a medias.
	_, err = repo.CreateDirectChat(ctx, &domain.Chat{ID: uuid.NewString(), Type: domain.ChatTypeDirect}, a, uuid.NewString())
	if !errors.Is(err, domain.ErrUserNotFound) {
		t.Fatalf("missing target: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM chats`).Scan(&chats); err != nil || chats != 1 {
		t.Fatalf("orphan chat left behind: chats = %d", chats)
	}
}
