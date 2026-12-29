package postgres_test

import (
	"context"
	"database/sql"
	"io"
	"log"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"root-backend-service/internal/adapters/repository/postgres/migrations"
)

// Tablas base que en producción se crearon a mano, con las columnas que usa el código. El resto sale de las
// migraciones reales, así que estos tests corren contra el mismo esquema que la API.
var fullSchemaBase = []string{
	`CREATE TABLE users(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), email TEXT UNIQUE, password_hash TEXT NOT NULL DEFAULT '', name TEXT, username TEXT UNIQUE,
	 role VARCHAR NOT NULL DEFAULT 'USER', avatar_url TEXT, dob VARCHAR, document_id VARCHAR, country VARCHAR(2), followers TEXT[] DEFAULT '{}', following TEXT[] DEFAULT '{}',
	 is_kyc_verified BOOLEAN DEFAULT FALSE, created_at TIMESTAMP DEFAULT now(), updated_at TIMESTAMP DEFAULT now(),
	 accepted_terms_at TIMESTAMPTZ, terms_version VARCHAR, deleted_at TIMESTAMPTZ, suspended_at TIMESTAMPTZ)`,
	`CREATE TABLE deleted_accounts(user_id UUID PRIMARY KEY, snapshot JSONB, deleted_at TIMESTAMPTZ DEFAULT now(), purge_after TIMESTAMPTZ, purged_at TIMESTAMPTZ)`,
	`CREATE TABLE apple_identities(apple_sub TEXT PRIMARY KEY, user_id UUID NOT NULL REFERENCES users(id))`,
	`CREATE TABLE kyc_sessions(id TEXT PRIMARY KEY, user_id UUID NOT NULL REFERENCES users(id), status VARCHAR NOT NULL, document_type TEXT, document_country TEXT, extracted_data JSONB, failure_reason TEXT,
	 doc_front_url TEXT, doc_back_url TEXT, face_url TEXT, match_score NUMERIC, gemini_response JSONB, created_at TIMESTAMP DEFAULT now(), updated_at TIMESTAMP DEFAULT now(), expires_at TIMESTAMP)`,
	`CREATE TABLE events(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), title TEXT NOT NULL DEFAULT 'x', date TIMESTAMP NOT NULL DEFAULT now(), location TEXT,
	 cinematic_banner_url TEXT, producer_id UUID, latitude NUMERIC(10,8), longitude NUMERIC(11,8), geofence_radius_meters INTEGER DEFAULT 700, description TEXT, lineup TEXT[], genre TEXT, price NUMERIC, is_featured BOOLEAN, created_at TIMESTAMP DEFAULT now())`,
	`CREATE TABLE event_rsvps(user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE, event_id UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
	 status VARCHAR, created_at TIMESTAMP DEFAULT now(), PRIMARY KEY(user_id, event_id))`,
	`CREATE TABLE event_swipes(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), event_id UUID REFERENCES events(id), user_id UUID REFERENCES users(id),
	 has_crew BOOLEAN NOT NULL DEFAULT false, created_at TIMESTAMP DEFAULT now())`,
	`CREATE TABLE chats(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), type VARCHAR NOT NULL, last_message TEXT, created_at TIMESTAMP DEFAULT now(), updated_at TIMESTAMP DEFAULT now())`,
	`CREATE TABLE chat_participants(chat_id UUID NOT NULL REFERENCES chats(id) ON DELETE CASCADE, user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	 joined_at TIMESTAMP DEFAULT now(), PRIMARY KEY(chat_id, user_id))`,
	`CREATE TABLE messages(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), chat_id UUID REFERENCES chats(id) ON DELETE CASCADE, sender_id UUID REFERENCES users(id),
	 content TEXT NOT NULL, type VARCHAR NOT NULL DEFAULT 'text', metadata JSONB, timestamp TIMESTAMP DEFAULT now())`,
	`CREATE TABLE squads(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), event_id UUID REFERENCES events(id) ON DELETE CASCADE, name VARCHAR NOT NULL DEFAULT 'x',
	 chat_room_id UUID, status VARCHAR DEFAULT 'active', created_at TIMESTAMP DEFAULT now(), expires_at TIMESTAMP NOT NULL DEFAULT now(), type VARCHAR DEFAULT 'event_match', invite_code VARCHAR(16))`,
	`CREATE TABLE squad_members(squad_id UUID NOT NULL REFERENCES squads(id) ON DELETE CASCADE, user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	 role VARCHAR DEFAULT 'member', has_ticket BOOLEAN DEFAULT FALSE, joined_at TIMESTAMP DEFAULT now(), PRIMARY KEY(squad_id, user_id))`,
	`CREATE TABLE comments(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), target_id UUID, target_type TEXT, author_id UUID, author_name TEXT, author_username TEXT, author_avatar TEXT,
	 content TEXT, timestamp TIMESTAMP DEFAULT now())`,
	`CREATE TABLE communities(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), name TEXT NOT NULL, pr_owner_id UUID NOT NULL REFERENCES users(id),
	 country_id TEXT, cover_image_url TEXT, description TEXT, created_at TIMESTAMP DEFAULT now())`,
	`CREATE TABLE community_members(community_id UUID NOT NULL REFERENCES communities(id) ON DELETE CASCADE, user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	 joined_at TIMESTAMP DEFAULT now())`,
	`CREATE TABLE posts(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), author_id UUID REFERENCES users(id), community_id UUID REFERENCES communities(id),
	 title TEXT, body_text TEXT, header_image_url TEXT, timestamp TIMESTAMP DEFAULT now(), hidden_at TIMESTAMPTZ)`,
	`CREATE TABLE user_blocks(blocker_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE, blocked_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	 created_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY(blocker_id, blocked_id))`,
	`CREATE TABLE dance_sessions(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), user_id UUID NOT NULL REFERENCES users(id), event_id UUID NOT NULL REFERENCES events(id),
	 steps_count INTEGER NOT NULL DEFAULT 0, is_validated BOOLEAN DEFAULT TRUE, start_time TIMESTAMP, end_time TIMESTAMP, created_at TIMESTAMP DEFAULT now(), UNIQUE(user_id, event_id))`,
	`CREATE TABLE transfers(id VARCHAR PRIMARY KEY, event_id VARCHAR NOT NULL, seller_id VARCHAR NOT NULL, buyer_id VARCHAR, chat_id VARCHAR,
	 ticket_file_url TEXT, status VARCHAR NOT NULL, price_agreed NUMERIC NOT NULL, created_at TIMESTAMP NOT NULL DEFAULT now(), updated_at TIMESTAMP NOT NULL DEFAULT now())`,
}

type fullDB struct {
	*sql.DB
	t   *testing.T
	ctx context.Context
}

// openFullSchema arma un esquema aleatorio con todas las migraciones y lo borra al terminar. Opt-in:
//
//	SECURITY_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestSecurity -v
func openFullSchema(t *testing.T) *fullDB {
	t.Helper()
	dsn := os.Getenv("SECURITY_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set SECURITY_TEST_DATABASE_URL to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := "security_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`) })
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
	t.Cleanup(func() { db.Close() })
	full := &fullDB{DB: db, t: t, ctx: ctx}
	var active string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&active); err != nil || active != schema {
		t.Fatalf("refusing writes: expected isolated schema %s, got %s (%v)", schema, active, err)
	}
	for _, stmt := range fullSchemaBase {
		full.exec(stmt)
	}
	log.SetOutput(io.Discard)
	err = migrations.Up(ctx, db)
	log.SetOutput(os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	return full
}

func (d *fullDB) exec(query string, args ...interface{}) {
	d.t.Helper()
	if _, err := d.ExecContext(d.ctx, query, args...); err != nil {
		d.t.Fatalf("%s: %v", query, err)
	}
}

func (d *fullDB) count(query string, args ...interface{}) int {
	d.t.Helper()
	var n int
	if err := d.QueryRowContext(d.ctx, query, args...).Scan(&n); err != nil {
		d.t.Fatalf("%s: %v", query, err)
	}
	return n
}

// user crea una cuenta y devuelve su id.
func (d *fullDB) user(username string) string {
	d.t.Helper()
	id := uuid.NewString()
	d.exec(`INSERT INTO users(id, email, name, username) VALUES ($1::uuid, $2, $3, $3)`, id, username+"@example.com", username)
	return id
}

// follow deja a `from` siguiendo a `to`.
func (d *fullDB) follow(from, to string) {
	d.t.Helper()
	d.exec(`UPDATE users SET following = array_append(following, $2::text) WHERE id = $1::uuid`, from, to)
	d.exec(`UPDATE users SET followers = array_append(followers, $2::text) WHERE id = $1::uuid`, to, from)
}

func (d *fullDB) block(blocker, blocked string) {
	d.t.Helper()
	d.exec(`INSERT INTO user_blocks(blocker_id, blocked_id) VALUES ($1::uuid, $2::uuid)`, blocker, blocked)
}

// party crea una fiesta en curso a la que todas esas personas van.
func (d *fullDB) party(users ...string) string {
	d.t.Helper()
	id := uuid.NewString()
	d.exec(`INSERT INTO events(id, title, location, date) VALUES ($1::uuid, 'Fiesta', 'Montevideo', (NOW() AT TIME ZONE 'America/Montevideo') - INTERVAL '1 hour')`, id)
	for _, u := range users {
		d.exec(`INSERT INTO event_rsvps(user_id, event_id, status) VALUES ($1::uuid, $2::uuid, 'going')`, u, id)
	}
	return id
}
