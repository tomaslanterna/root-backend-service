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

// Opt-in: crea un esquema aleatorio y lo borra al terminar.
//
//	USERS_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestUserBioPostgres
func TestUserBioPostgres(t *testing.T) {
	dsn := os.Getenv("USERS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set USERS_TEST_DATABASE_URL to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "user_bio_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	migration, err := os.ReadFile("migrations/sql/00021_bio_del_perfil.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, _, _ := strings.Cut(string(migration), "-- +goose Down")
	id := uuid.NewString()
	for _, statement := range []string{
		`CREATE TABLE users(id UUID PRIMARY KEY, email TEXT, password_hash TEXT, name TEXT, username TEXT UNIQUE, role TEXT,
		 avatar_url TEXT, dob VARCHAR(255), document_id TEXT, followers TEXT[] DEFAULT '{}', following TEXT[] DEFAULT '{}',
		 is_kyc_verified BOOLEAN DEFAULT FALSE, country VARCHAR(2), is_private BOOLEAN, accepted_terms_at TIMESTAMPTZ,
		 terms_version TEXT, favorite_genres TEXT[], session_version BIGINT NOT NULL DEFAULT 0, deleted_at TIMESTAMPTZ,
		 suspended_at TIMESTAMPTZ, created_at TIMESTAMPTZ DEFAULT now(), updated_at TIMESTAMPTZ DEFAULT now())`,
		up,
		`CREATE TABLE posts(author_id UUID, header_image_url TEXT, hidden_at TIMESTAMPTZ)`,
		`CREATE TABLE kyc_sessions(user_id UUID, doc_front_url TEXT, doc_back_url TEXT, face_url TEXT)`,
		`CREATE TABLE deleted_accounts(user_id UUID PRIMARY KEY, snapshot JSONB, deleted_at TIMESTAMPTZ DEFAULT now(), purge_after TIMESTAMPTZ, purged_at TIMESTAMPTZ)`,
		`CREATE TABLE follow_requests(requester_id UUID, target_id UUID)`,
		`CREATE TABLE user_blocks(blocker_id UUID, blocked_id UUID)`,
		`CREATE TABLE push_devices(user_id UUID)`,
		`CREATE TABLE notifications(user_id UUID)`,
		`CREATE TABLE crew_join_requests(user_id UUID, status TEXT)`,
		`CREATE TABLE squads(id UUID PRIMARY KEY, type TEXT, chat_room_id UUID)`,
		`CREATE TABLE squad_members(squad_id UUID, user_id UUID, role TEXT, joined_at TIMESTAMP)`,
		`CREATE TABLE transfers(id TEXT, seller_id TEXT, buyer_id TEXT, chat_id TEXT, status TEXT, reserved_until TIMESTAMPTZ, updated_at TIMESTAMP)`,
		`CREATE TABLE payment_accounts(user_id UUID, status TEXT, access_token_enc TEXT, refresh_token_enc TEXT, expires_at TIMESTAMPTZ, updated_at TIMESTAMPTZ)`,
		`CREATE TABLE after_attendees(user_id UUID, status TEXT, updated_at TIMESTAMPTZ)`,
		`CREATE TABLE event_rrpps(user_id UUID)`,
		`CREATE TABLE community_managers(user_id UUID)`,
		`CREATE TABLE apple_identities(user_id UUID)`,
		`INSERT INTO users(id, email, password_hash, name, username, role) VALUES ('` + id + `', 'ana@example.com', 'x', 'Ana', 'ana', 'USER')`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	users := NewUserRepository(db)
	user, err := users.GetUserByID(ctx, id)
	if err != nil || user.Bio != nil {
		t.Fatalf("sin bio: %+v, %v", user, err)
	}
	bio := strings.Repeat("ñ", 149) + "\n"
	user.Bio = &bio
	if err := users.UpdateUser(ctx, user); err != nil {
		t.Fatal(err)
	}
	byName, err := users.GetUserByUsername(ctx, "ana")
	if err != nil || byName.Bio == nil || *byName.Bio != bio {
		t.Fatalf("por usuario: %+v, %v", byName, err)
	}
	byEmail, err := users.GetUserByEmail(ctx, "ana@example.com")
	if err != nil || byEmail.Bio == nil || *byEmail.Bio != bio {
		t.Fatalf("por email: %+v, %v", byEmail, err)
	}
	found, err := users.SearchUsers(ctx, "ana", uuid.NewString())
	if err != nil || len(found) != 1 || found[0].Username != "ana" {
		t.Fatalf("buscador: %+v, %v", found, err)
	}
	long := strings.Repeat("a", 151)
	user.Bio = &long
	if err := users.UpdateUser(ctx, user); err == nil {
		t.Fatal("la base tiene que rechazar una bio de más de 150 caracteres")
	}

	if err := NewModerationRepository(db).DeleteAccount(ctx, id, time.Hour); err != nil {
		t.Fatal(err)
	}
	var left sql.NullString
	var kept string
	if err := db.QueryRowContext(ctx, `SELECT u.bio, d.snapshot->>'bio' FROM users u JOIN deleted_accounts d ON d.user_id = u.id`).Scan(&left, &kept); err != nil {
		t.Fatal(err)
	}
	if left.Valid || kept != bio {
		t.Fatalf("cuenta borrada: bio = %v, copia = %q", left, kept)
	}
}
