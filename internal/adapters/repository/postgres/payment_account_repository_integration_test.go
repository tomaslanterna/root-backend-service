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

// Cuentas de Mercado Pago de los vendedores. Opt-in, en un esquema aleatorio que se borra al terminar:
//
//	PAYMENTS_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestPaymentAccountPostgres -v
func TestPaymentAccountPostgresIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := openPaymentsTestSchema(t, ctx)
	seller, other := uuid.NewString(), uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id) VALUES ($1), ($2)`, seller, other); err != nil {
		t.Fatal(err)
	}

	repo := NewPaymentAccountRepository(db)
	expires := time.Now().Add(180 * 24 * time.Hour).UTC().Truncate(time.Second)
	refresh := "sb1.1.refresh"
	account := domain.PaymentAccount{UserID: seller, Provider: domain.PaymentProviderMercadoPago, ProviderUserID: "555",
		Country: "UY", AccessTokenEnc: "sb1.1.access", RefreshTokenEnc: &refresh, ExpiresAt: &expires, LiveMode: true}

	if _, err := repo.GetByUser(ctx, seller, domain.PaymentProviderMercadoPago); !errors.Is(err, domain.ErrPaymentAccountNotFound) {
		t.Fatalf("sin cuenta: %v", err)
	}
	saved, err := repo.SaveConnected(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	if saved.ID == "" || saved.Status != domain.PaymentAccountActive || saved.ProviderUserID != "555" || !saved.ExpiresAt.Equal(expires) {
		t.Fatalf("guardada: %+v", saved)
	}

	// Reconectar la misma persona reemplaza la fila (mismo id).
	account.AccessTokenEnc = "sb1.1.access2"
	again, err := repo.SaveConnected(ctx, account)
	if err != nil || again.ID != saved.ID || again.AccessTokenEnc != "sb1.1.access2" {
		t.Fatalf("reconectar: %+v, %v", again, err)
	}

	// La misma cuenta de Mercado Pago no se conecta a otra persona.
	stolen := account
	stolen.UserID = other
	if _, err := repo.SaveConnected(ctx, stolen); !errors.Is(err, domain.ErrPaymentAccountInUse) {
		t.Fatalf("cuenta de otra persona: %v", err)
	}

	// Renovación bajo bloqueo.
	newExpiry := expires.Add(24 * time.Hour)
	updated, err := repo.UpdateLocked(ctx, saved.ID, func(current domain.PaymentAccount) (*domain.PaymentAccount, error) {
		current.AccessTokenEnc = "sb1.1.access3"
		current.ExpiresAt = &newExpiry
		return &current, nil
	})
	if err != nil || updated.AccessTokenEnc != "sb1.1.access3" || !updated.ExpiresAt.Equal(newExpiry) {
		t.Fatalf("renovar: %+v, %v", updated, err)
	}
	unchanged, err := repo.UpdateLocked(ctx, saved.ID, func(domain.PaymentAccount) (*domain.PaymentAccount, error) { return nil, nil })
	if err != nil || unchanged.AccessTokenEnc != "sb1.1.access3" {
		t.Fatalf("sin cambios: %+v, %v", unchanged, err)
	}

	// Ventas en curso.
	if open, err := repo.SellerHasOpenTransfers(ctx, seller); err != nil || open {
		t.Fatalf("sin ventas: %v %v", open, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO transfers (id, event_id, seller_id, status, price_agreed) VALUES
		('t-done', 'e', $1, 'COMPLETED', 10), ('t-paid', 'e', $1, 'PAID', 10)`, seller); err != nil {
		t.Fatal(err)
	}
	if open, err := repo.SellerHasOpenTransfers(ctx, seller); err != nil || !open {
		t.Fatalf("con una pagada: %v %v", open, err)
	}

	// Desconectar borra los tokens; después la cuenta se puede conectar a otra persona.
	if err := repo.Revoke(ctx, saved.ID); err != nil {
		t.Fatal(err)
	}
	revoked, err := repo.GetByUser(ctx, seller, domain.PaymentProviderMercadoPago)
	if err != nil || revoked.Status != domain.PaymentAccountRevoked || revoked.AccessTokenEnc != "" || revoked.RefreshTokenEnc != nil {
		t.Fatalf("desconectada: %+v, %v", revoked, err)
	}
	moved, err := repo.SaveConnected(ctx, stolen)
	if err != nil || moved.UserID != other {
		t.Fatalf("reconectar en otra persona después de desconectar: %+v, %v", moved, err)
	}
	if _, err := repo.GetByUser(ctx, seller, domain.PaymentProviderMercadoPago); !errors.Is(err, domain.ErrPaymentAccountNotFound) {
		t.Fatalf("la fila revocada vieja se libera: %v", err)
	}
}

// openPaymentsTestSchema abre PAYMENTS_TEST_DATABASE_URL en un esquema aleatorio (se borra al terminar el test) con
// users, la tabla transfers vieja y las migraciones 00015 y 00016. Sin la variable, el test se saltea.
func openPaymentsTestSchema(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("PAYMENTS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PAYMENTS_TEST_DATABASE_URL to run the PostgreSQL integration")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := "payments_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`) })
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
	var active string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&active); err != nil || active != schema {
		t.Fatalf("refusing writes: expected isolated schema %s, got %s (%v)", schema, active, err)
	}

	stmts := []string{
		`CREATE TABLE users (id UUID PRIMARY KEY, deleted_at TIMESTAMPTZ, suspended_at TIMESTAMPTZ)`,
		`CREATE TABLE transfers (id VARCHAR PRIMARY KEY, event_id VARCHAR NOT NULL, seller_id VARCHAR NOT NULL, buyer_id VARCHAR,
			chat_id VARCHAR, ticket_file_url TEXT, status VARCHAR NOT NULL, price_agreed NUMERIC NOT NULL,
			created_at TIMESTAMP NOT NULL DEFAULT now(), updated_at TIMESTAMP NOT NULL DEFAULT now())`,
	}
	for _, file := range []string{"00015_transferencias_mercado_pago.sql", "00016_tope_por_comprobante.sql"} {
		migration, err := os.ReadFile("migrations/sql/" + file)
		if err != nil {
			t.Fatal(err)
		}
		stmts = append(stmts, strings.SplitN(strings.SplitN(string(migration), "-- +goose Up", 2)[1], "-- +goose Down", 2)[0])
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return db
}
