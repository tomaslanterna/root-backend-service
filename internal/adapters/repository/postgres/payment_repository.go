package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// PaymentRepository guarda las notificaciones del webhook de Mercado Pago, los pagos confirmados y los reembolsos
// (payment_webhook_events, payments y refunds, migración 00015).
type PaymentRepository struct {
	db *sql.DB
}

var _ ports.PaymentRepository = (*PaymentRepository)(nil)

func NewPaymentRepository(db *sql.DB) *PaymentRepository {
	return &PaymentRepository{db: db}
}

// ErrWebhookEventNotFound: no hay una notificación con ese id.
var ErrWebhookEventNotFound = errors.New("payment webhook event not found")

const webhookEventColumns = `id, provider, topic, resource_id, action, COALESCE(provider_user_id, ''), COALESCE(request_id, ''),
	received_at, processed_at, attempts, last_error`

func scanWebhookEvent(row rowScanner) (*domain.PaymentWebhookEvent, error) {
	var e domain.PaymentWebhookEvent
	if err := row.Scan(&e.ID, &e.Provider, &e.Topic, &e.ResourceID, &e.Action, &e.ProviderUserID, &e.RequestID,
		&e.ReceivedAt, &e.ProcessedAt, &e.Attempts, &e.LastError); err != nil {
		return nil, err
	}
	return &e, nil
}

// SaveWebhookEvent: una fila por pago y acción. Si llega otra igual, la fila vuelve a quedar pendiente con la hora
// nueva (y los intentos en 0): así una actualización posterior del mismo pago ("payment.updated" otra vez) también se
// procesa, y varias juntas se procesan una sola vez.
func (r *PaymentRepository) SaveWebhookEvent(ctx context.Context, n domain.PaymentNotification) (*domain.PaymentWebhookEvent, error) {
	event, err := scanWebhookEvent(r.db.QueryRowContext(ctx, `
		INSERT INTO payment_webhook_events (provider, topic, resource_id, action, provider_user_id, request_id)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), NULLIF($6, ''))
		ON CONFLICT (provider, topic, resource_id, action) DO UPDATE SET
			provider_user_id = COALESCE(EXCLUDED.provider_user_id, payment_webhook_events.provider_user_id),
			request_id = COALESCE(EXCLUDED.request_id, payment_webhook_events.request_id),
			received_at = clock_timestamp(),
			processed_at = NULL,
			attempts = 0,
			last_error = NULL
		RETURNING `+webhookEventColumns,
		n.Provider, n.Topic, n.ResourceID, n.Action, n.ProviderUserID, n.RequestID))
	if err != nil {
		return nil, fmt.Errorf("saving payment webhook event: %w", err)
	}
	return event, nil
}

func (r *PaymentRepository) GetWebhookEvent(ctx context.Context, id int64) (*domain.PaymentWebhookEvent, error) {
	event, err := scanWebhookEvent(r.db.QueryRowContext(ctx, `SELECT `+webhookEventColumns+` FROM payment_webhook_events WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrWebhookEventNotFound
	}
	return event, err
}

// FinishWebhookEvent compara received_at: si mientras se procesaba llegó otra notificación igual, la fila queda
// pendiente para procesarla de nuevo.
func (r *PaymentRepository) FinishWebhookEvent(ctx context.Context, id int64, receivedAt time.Time, processErr string, retry bool) error {
	var lastError *string
	if processErr != "" {
		lastError = &processErr
	}
	_, err := r.db.ExecContext(ctx, `
		UPDATE payment_webhook_events
		SET attempts = attempts + 1,
			last_error = $1,
			processed_at = CASE WHEN $2 THEN NULL ELSE clock_timestamp() END
		WHERE id = $3 AND received_at = $4`,
		lastError, retry, id, receivedAt)
	return err
}

func (r *PaymentRepository) PendingWebhookEvents(ctx context.Context, before time.Time, maxAttempts, limit int) ([]domain.PaymentWebhookEvent, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+webhookEventColumns+`
		FROM payment_webhook_events
		WHERE processed_at IS NULL AND received_at < $1 AND attempts < $2
		ORDER BY received_at
		LIMIT $3`, before, maxAttempts, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []domain.PaymentWebhookEvent
	for rows.Next() {
		event, err := scanWebhookEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, *event)
	}
	return events, rows.Err()
}

const paymentColumns = `id, transfer_id, provider, provider_payment_id, seller_account_id, provider_user_id, status,
	COALESCE(status_detail, ''), amount, currency, provider_fee, marketplace_fee, raw, approved_at,
	COALESCE(raw->'metadata'->>'buyer_id', '')`

// paymentNotRefunded: el pago no tiene un reembolso pedido o hecho (uno fallido no cuenta).
const paymentNotRefunded = `NOT EXISTS (SELECT 1 FROM refunds WHERE refunds.payment_id = payments.id AND refunds.status <> 'failed')`

func scanPayment(row rowScanner) (*domain.Payment, error) {
	var p domain.Payment
	var raw []byte
	if err := row.Scan(&p.ID, &p.TransferID, &p.Provider, &p.ProviderPaymentID, &p.SellerAccountID, &p.ProviderUserID, &p.Status,
		&p.StatusDetail, &p.Amount, &p.Currency, &p.ProviderFee, &p.MarketplaceFee, &raw, &p.ApprovedAt, &p.BuyerID); err != nil {
		return nil, err
	}
	p.Raw = raw
	return &p, nil
}

// UpsertPayment: el mismo pago se consulta varias veces (cada notificación); se guarda el último estado. La
// transferencia y la cuenta no cambian después de la primera vez.
func (r *PaymentRepository) UpsertPayment(ctx context.Context, p domain.Payment) (*domain.Payment, error) {
	var raw interface{}
	if len(p.Raw) > 0 {
		raw = []byte(p.Raw)
	}
	saved, err := scanPayment(r.db.QueryRowContext(ctx, `
		INSERT INTO payments (transfer_id, provider, provider_payment_id, seller_account_id, provider_user_id, status,
			status_detail, amount, currency, provider_fee, marketplace_fee, raw, approved_at)
		VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), $8, $9, $10, $11, $12::jsonb, $13)
		ON CONFLICT (provider, provider_payment_id) DO UPDATE SET
			status = EXCLUDED.status,
			status_detail = EXCLUDED.status_detail,
			amount = EXCLUDED.amount,
			provider_fee = COALESCE(EXCLUDED.provider_fee, payments.provider_fee),
			marketplace_fee = COALESCE(EXCLUDED.marketplace_fee, payments.marketplace_fee),
			raw = COALESCE(EXCLUDED.raw, payments.raw),
			approved_at = COALESCE(EXCLUDED.approved_at, payments.approved_at),
			updated_at = NOW()
		RETURNING `+paymentColumns,
		p.TransferID, p.Provider, p.ProviderPaymentID, p.SellerAccountID, p.ProviderUserID, p.Status, p.StatusDetail,
		p.Amount, p.Currency, p.ProviderFee, p.MarketplaceFee, raw, p.ApprovedAt))
	if err != nil {
		return nil, fmt.Errorf("saving payment: %w", err)
	}
	return saved, nil
}

func (r *PaymentRepository) HasEarlierApprovedPayment(ctx context.Context, transferID, providerPaymentID, buyerID string, approvedAt *time.Time) (bool, error) {
	var exists bool
	err := r.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM payments
			WHERE transfer_id = $1 AND provider_payment_id <> $2 AND status = 'approved'
				AND ($3::timestamptz IS NULL OR approved_at < $3 OR (approved_at = $3 AND provider_payment_id < $2))
				AND COALESCE(raw->'metadata'->>'buyer_id', '') IN ($4, '')
				AND `+paymentNotRefunded+`)`,
		transferID, providerPaymentID, approvedAt, buyerID).Scan(&exists)
	return exists, err
}

func (r *PaymentRepository) ListPayments(ctx context.Context, transferID string) ([]domain.Payment, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+paymentColumns+` FROM payments WHERE transfer_id = $1 ORDER BY created_at`, transferID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var payments []domain.Payment
	for rows.Next() {
		p, err := scanPayment(rows)
		if err != nil {
			return nil, err
		}
		payments = append(payments, *p)
	}
	return payments, rows.Err()
}

func (r *PaymentRepository) GetKeptPayment(ctx context.Context, transferID string) (*domain.Payment, error) {
	payment, err := scanPayment(r.db.QueryRowContext(ctx, `
		SELECT `+paymentColumns+` FROM payments
		WHERE transfer_id = $1 AND status = 'approved' AND NOT EXISTS (
			SELECT 1 FROM refunds
			WHERE refunds.payment_id = payments.id AND refunds.status <> 'failed'
				AND refunds.idempotency_key <> 'refund:transfer:' || payments.provider_payment_id)
		ORDER BY approved_at NULLS LAST, provider_payment_id
		LIMIT 1`, transferID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrPaymentNotFound
	}
	return payment, err
}

const refundColumns = `id, payment_id, provider_refund_id, amount, reason, requested_by, idempotency_key, status, error`

func scanRefund(row rowScanner) (*domain.Refund, error) {
	var r domain.Refund
	if err := row.Scan(&r.ID, &r.PaymentID, &r.ProviderRefundID, &r.Amount, &r.Reason, &r.RequestedBy, &r.IdempotencyKey,
		&r.Status, &r.Error); err != nil {
		return nil, err
	}
	return &r, nil
}

func (r *PaymentRepository) CreateRefund(ctx context.Context, refund domain.Refund) (*domain.Refund, error) {
	if _, err := r.db.ExecContext(ctx, `
		INSERT INTO refunds (payment_id, amount, reason, requested_by, idempotency_key, status)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (idempotency_key) DO NOTHING`,
		refund.PaymentID, refund.Amount, refund.Reason, refund.RequestedBy, refund.IdempotencyKey, domain.RefundStatusPending); err != nil {
		return nil, fmt.Errorf("saving refund: %w", err)
	}
	return scanRefund(r.db.QueryRowContext(ctx, `SELECT `+refundColumns+` FROM refunds WHERE idempotency_key = $1`, refund.IdempotencyKey))
}

func (r *PaymentRepository) FinishRefund(ctx context.Context, id string, providerRefundID *string, status string, errText *string) error {
	_, err := r.db.ExecContext(ctx, `
		UPDATE refunds
		SET provider_refund_id = COALESCE($1, provider_refund_id), status = $2, error = $3, updated_at = NOW()
		WHERE id = $4`, providerRefundID, status, errText, id)
	return err
}
