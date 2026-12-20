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
	"github.com/lib/pq"

	"root-backend-service/internal/core/domain"
)

// "No me interesa" contra un PostgreSQL de verdad, en un schema aislado:
//
//	EVENTS_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestEventDismissalsPostgres -v
func TestEventDismissalsPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("EVENTS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set EVENTS_TEST_DATABASE_URL to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "dismissals_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	var active string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&active); err != nil || active != schema {
		t.Fatalf("refusing writes: expected isolated schema %s, got %s (%v)", schema, active, err)
	}

	migration, err := os.ReadFile("migrations/sql/00018_no_me_interesa.sql")
	if err != nil {
		t.Fatal(err)
	}
	up := strings.SplitN(strings.SplitN(string(migration), "-- +goose Up", 2)[1], "-- +goose Down", 2)[0]
	for _, stmt := range []string{
		`CREATE TABLE users (id UUID PRIMARY KEY)`,
		`CREATE TABLE events (id UUID PRIMARY KEY, title TEXT NOT NULL, date TIMESTAMP NOT NULL, end_date TIMESTAMPTZ,
			genre TEXT, test_only BOOLEAN NOT NULL DEFAULT false)`,
		up,
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%v\n%s", err, stmt)
		}
	}
	user := uuid.NewString()
	future, past, testOnly := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id) VALUES ($1)`, user); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO events (id, title, date, genre, test_only) VALUES
		($1, 'futuro', (NOW() AT TIME ZONE 'America/Montevideo') + INTERVAL '2 days', 'Hard Techno', false),
		($2, 'pasado', (NOW() AT TIME ZONE 'America/Montevideo') - INTERVAL '3 days', 'House', false),
		($3, 'prueba', (NOW() AT TIME ZONE 'America/Montevideo') + INTERVAL '1 day', 'House', true)`,
		future, past, testOnly); err != nil {
		t.Fatal(err)
	}

	repo := NewEventDismissalRepository(db)
	for _, id := range []string{future, past} {
		if err := repo.Dismiss(ctx, user, id, domain.DismissSourceFeatured); err != nil {
			t.Fatal(err)
		}
	}
	// Repetir no es error.
	if err := repo.Dismiss(ctx, user, future, domain.DismissSourceMenu); err != nil {
		t.Fatal(err)
	}
	if err := repo.Dismiss(ctx, user, testOnly, domain.DismissSourceMenu); !errors.Is(err, domain.ErrDismissEventNotFound) {
		t.Fatalf("evento de prueba: %v", err)
	}
	if err := repo.Dismiss(ctx, user, uuid.NewString(), domain.DismissSourceMenu); !errors.Is(err, domain.ErrDismissEventNotFound) {
		t.Fatalf("evento inexistente: %v", err)
	}

	ids, err := repo.ListUpcoming(ctx, user, 10)
	if err != nil || len(ids) != 1 || ids[0] != future {
		t.Fatalf("próximos: %v %v", ids, err)
	}
	signals, err := repo.Signals(ctx, user)
	if err != nil || !signals.EventIDs[future] || !signals.EventIDs[past] || signals.Genres["hard techno"] != 1 || signals.Genres["house"] != 1 {
		t.Fatalf("señales: %+v %v", signals, err)
	}

	if err := repo.Undo(ctx, user, future); err != nil {
		t.Fatal(err)
	}
	if err := repo.Undo(ctx, user, future); err != nil {
		t.Fatal(err)
	}
	if ids, err := repo.ListUpcoming(ctx, user, 10); err != nil || len(ids) != 0 {
		t.Fatalf("después de deshacer: %v %v", ids, err)
	}
}
