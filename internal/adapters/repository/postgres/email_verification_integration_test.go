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

// VerifyEmailFromProvider y ResetPassword contra PostgreSQL real, en un esquema aislado. Opt-in:
//
//	EMAIL_VERIFICATION_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestEmailVerificationPostgres -v
func TestEmailVerificationPostgres(t *testing.T) {
	dsn := os.Getenv("EMAIL_VERIFICATION_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set EMAIL_VERIFICATION_TEST_DATABASE_URL to run the PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "email_verif_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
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
	for _, statement := range []string{
		`CREATE TABLE users(id UUID PRIMARY KEY, email TEXT, password_hash TEXT, session_version BIGINT NOT NULL DEFAULT 0,
		 email_verified_at TIMESTAMPTZ, updated_at TIMESTAMPTZ)`,
		`CREATE TABLE push_devices(id UUID PRIMARY KEY DEFAULT gen_random_uuid(), user_id UUID NOT NULL)`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	repo := NewPasswordRecoveryRepository(db)
	state := func(id string) (verified bool, hash string, version int64, devices int) {
		t.Helper()
		if err := db.QueryRowContext(ctx, `SELECT email_verified_at IS NOT NULL, password_hash, session_version,
			(SELECT COUNT(*) FROM push_devices WHERE user_id = users.id) FROM users WHERE id = $1`, id).Scan(&verified, &hash, &version, &devices); err != nil {
			t.Fatal(err)
		}
		return
	}

	// 1. Cuenta con contraseña y email sin verificar (posible pre-registro ajeno): se anula la contraseña.
	preRegistered := uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO users(id,email,password_hash) VALUES ($1,'victima@gmail.com','$2a$10$atacante')`, preRegistered); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO push_devices(user_id) VALUES ($1)`, preRegistered); err != nil {
		t.Fatal(err)
	}
	removed, err := repo.VerifyEmailFromProvider(ctx, preRegistered, "[GOOGLE_AUTH]")
	if err != nil || !removed {
		t.Fatalf("pre-registered account: removed=%v err=%v", removed, err)
	}
	if verified, hash, version, devices := state(preRegistered); !verified || hash != "[GOOGLE_AUTH]" || version != 1 || devices != 0 {
		t.Fatalf("after verify: verified=%v hash=%q version=%d devices=%d", verified, hash, version, devices)
	}
	// Una segunda vez no cambia nada (ya verificada).
	if removed, err := repo.VerifyEmailFromProvider(ctx, preRegistered, "[GOOGLE_AUTH]"); err != nil || removed {
		t.Fatalf("second verify: removed=%v err=%v", removed, err)
	}
	if _, _, version, _ := state(preRegistered); version != 1 {
		t.Fatalf("second verify bumped session_version to %d", version)
	}

	// 2. Contraseña con email ya verificado (por "olvidé mi contraseña"): se respeta.
	verifiedUser := uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO users(id,email,password_hash,email_verified_at) VALUES ($1,'ok@gmail.com','$2a$10$propia',NOW())`, verifiedUser); err != nil {
		t.Fatal(err)
	}
	if removed, err := repo.VerifyEmailFromProvider(ctx, verifiedUser, "[GOOGLE_AUTH]"); err != nil || removed {
		t.Fatalf("verified account: removed=%v err=%v", removed, err)
	}
	if _, hash, version, _ := state(verifiedUser); hash != "$2a$10$propia" || version != 0 {
		t.Fatalf("verified account changed: hash=%q version=%d", hash, version)
	}

	// 3. Cuenta de Google sin contraseña: solo se marca verificada.
	googleUser := uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO users(id,email,password_hash) VALUES ($1,'g@gmail.com','[GOOGLE_AUTH]')`, googleUser); err != nil {
		t.Fatal(err)
	}
	if removed, err := repo.VerifyEmailFromProvider(ctx, googleUser, "[APPLE_AUTH]"); err != nil || removed {
		t.Fatalf("google account: removed=%v err=%v", removed, err)
	}
	if verified, hash, version, _ := state(googleUser); !verified || hash != "[GOOGLE_AUTH]" || version != 0 {
		t.Fatalf("google account: verified=%v hash=%q version=%d", verified, hash, version)
	}

	// 4. Una cuenta que no existe.
	if _, err := repo.VerifyEmailFromProvider(ctx, uuid.NewString(), "[GOOGLE_AUTH]"); err == nil {
		t.Fatal("expected error for a missing account")
	}
}
