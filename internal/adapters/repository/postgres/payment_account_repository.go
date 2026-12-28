package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// PaymentAccountRepository guarda las cuentas de cobro conectadas (payment_accounts, migración 00015). Los tokens
// llegan ya cifrados: este repositorio nunca ve un token en claro.
type PaymentAccountRepository struct {
	db *sql.DB
}

var _ ports.PaymentAccountRepository = (*PaymentAccountRepository)(nil)

func NewPaymentAccountRepository(db *sql.DB) *PaymentAccountRepository {
	return &PaymentAccountRepository{db: db}
}

const paymentAccountColumns = `id, user_id, provider, provider_user_id, country, access_token_enc, refresh_token_enc, expires_at,
	live_mode, status, created_at, updated_at`

func scanPaymentAccount(row rowScanner) (*domain.PaymentAccount, error) {
	var a domain.PaymentAccount
	if err := row.Scan(&a.ID, &a.UserID, &a.Provider, &a.ProviderUserID, &a.Country, &a.AccessTokenEnc, &a.RefreshTokenEnc,
		&a.ExpiresAt, &a.LiveMode, &a.Status, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return nil, err
	}
	return &a, nil
}

func (r *PaymentAccountRepository) SaveConnected(ctx context.Context, account domain.PaymentAccount) (*domain.PaymentAccount, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Con una venta en curso no se cambia de cuenta: el reembolso solo lo puede hacer la que cobró. Si no, alguien
	// cobraba, conectaba otra cuenta y la plata ya no se podía devolver. Reconectar la misma (token vencido) sí se puede.
	var current string
	err = tx.QueryRowContext(ctx,
		`SELECT provider_user_id FROM payment_accounts WHERE user_id = $1::uuid AND provider = $2 FOR UPDATE`,
		account.UserID, account.Provider).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("reading current payment account: %w", err)
	}
	if err == nil && current != account.ProviderUserID {
		open, err := sellerHasOpenTransfers(ctx, tx, account.UserID)
		if err != nil {
			return nil, fmt.Errorf("checking open transfers: %w", err)
		}
		if open {
			return nil, domain.ErrPaymentAccountHasOpenTransfers
		}
	}

	// Una cuenta de la pasarela que otra persona desconectó se puede volver a conectar a otra cuenta de root. Los pagos
	// viejos conservan provider_user_id (y seller_account_id queda NULL).
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM payment_accounts
		WHERE provider = $1 AND provider_user_id = $2 AND user_id <> $3::uuid AND status = $4`,
		account.Provider, account.ProviderUserID, account.UserID, domain.PaymentAccountRevoked); err != nil {
		return nil, fmt.Errorf("releasing revoked payment account: %w", err)
	}
	row := tx.QueryRowContext(ctx, `
		INSERT INTO payment_accounts (user_id, provider, provider_user_id, country, access_token_enc, refresh_token_enc,
			expires_at, live_mode, status)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (user_id, provider) DO UPDATE SET
			provider_user_id = EXCLUDED.provider_user_id,
			country = EXCLUDED.country,
			access_token_enc = EXCLUDED.access_token_enc,
			refresh_token_enc = EXCLUDED.refresh_token_enc,
			expires_at = EXCLUDED.expires_at,
			live_mode = EXCLUDED.live_mode,
			status = EXCLUDED.status,
			updated_at = NOW()
		RETURNING `+paymentAccountColumns,
		account.UserID, account.Provider, account.ProviderUserID, account.Country, account.AccessTokenEnc,
		account.RefreshTokenEnc, account.ExpiresAt, account.LiveMode, domain.PaymentAccountActive)
	saved, err := scanPaymentAccount(row)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" && pqErr.Constraint == "payment_accounts_provider_user_key" {
			return nil, domain.ErrPaymentAccountInUse
		}
		return nil, fmt.Errorf("saving payment account: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return saved, nil
}

func (r *PaymentAccountRepository) GetByUser(ctx context.Context, userID, provider string) (*domain.PaymentAccount, error) {
	account, err := scanPaymentAccount(r.db.QueryRowContext(ctx,
		`SELECT `+paymentAccountColumns+` FROM payment_accounts WHERE user_id = $1::uuid AND provider = $2`, userID, provider))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrPaymentAccountNotFound
	}
	return account, err
}

func (r *PaymentAccountRepository) UpdateLocked(ctx context.Context, accountID string, fn func(domain.PaymentAccount) (*domain.PaymentAccount, error)) (*domain.PaymentAccount, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	current, err := scanPaymentAccount(tx.QueryRowContext(ctx,
		`SELECT `+paymentAccountColumns+` FROM payment_accounts WHERE id = $1::uuid FOR UPDATE`, accountID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrPaymentAccountNotFound
	}
	if err != nil {
		return nil, err
	}
	next, err := fn(*current)
	if err != nil {
		return nil, err
	}
	if next == nil {
		return current, tx.Commit()
	}
	updated, err := scanPaymentAccount(tx.QueryRowContext(ctx, `
		UPDATE payment_accounts
		SET access_token_enc = $2, refresh_token_enc = $3, expires_at = $4, status = $5, updated_at = NOW()
		WHERE id = $1::uuid
		RETURNING `+paymentAccountColumns,
		accountID, next.AccessTokenEnc, next.RefreshTokenEnc, next.ExpiresAt, next.Status))
	if err != nil {
		return nil, fmt.Errorf("updating payment account: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return updated, nil
}

func (r *PaymentAccountRepository) Revoke(ctx context.Context, accountID string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE payment_accounts
		SET status = $2, access_token_enc = '', refresh_token_enc = NULL, expires_at = NULL, updated_at = NOW()
		WHERE id = $1::uuid`, accountID, domain.PaymentAccountRevoked)
	return err
}

func (r *PaymentAccountRepository) SellerHasOpenTransfers(ctx context.Context, sellerID string) (bool, error) {
	return sellerHasOpenTransfers(ctx, r.db, sellerID)
}

type rowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}

func sellerHasOpenTransfers(ctx context.Context, q rowQuerier, sellerID string) (bool, error) {
	statuses := make([]string, len(domain.OpenTransferStatuses))
	for i, status := range domain.OpenTransferStatuses {
		statuses[i] = string(status)
	}
	var open bool
	err := q.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM transfers WHERE seller_id::text = $1 AND status::text = ANY($2))`,
		sellerID, pq.Array(statuses)).Scan(&open)
	return open, err
}

func (r *PaymentAccountRepository) GetByProviderUserID(ctx context.Context, provider, providerUserID string) (*domain.PaymentAccount, error) {
	account, err := scanPaymentAccount(r.db.QueryRowContext(ctx,
		`SELECT `+paymentAccountColumns+` FROM payment_accounts WHERE provider = $1 AND provider_user_id = $2`, provider, providerUserID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrPaymentAccountNotFound
	}
	return account, err
}

func (r *PaymentAccountRepository) ListExpiring(ctx context.Context, provider string, before time.Time, limit int) ([]domain.PaymentAccount, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+paymentAccountColumns+` FROM payment_accounts
		WHERE provider = $1 AND status = $2 AND refresh_token_enc IS NOT NULL AND expires_at IS NOT NULL AND expires_at < $3
		ORDER BY expires_at
		LIMIT $4`, provider, domain.PaymentAccountActive, before, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var accounts []domain.PaymentAccount
	for rows.Next() {
		a, err := scanPaymentAccount(rows)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, *a)
	}
	return accounts, rows.Err()
}
