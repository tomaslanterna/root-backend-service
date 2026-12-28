package postgres

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/lib/pq"
)

type transferRepository struct {
	db *sql.DB
}

func NewTransferRepository(db *sql.DB) ports.TransferRepository {
	return &transferRepository{db: db}
}

// CreatePublished guarda la transferencia si el vendedor no llegó al tope de transferencias sin cerrar en el evento y,
// si trae proof_order_key, si quedan entradas de esa compra en esa tanda (sumando todas las cuentas). Los locks de la
// transacción (por vendedor y evento, y después por compra) hacen que dos publicaciones a la vez se cuenten una
// después de la otra. Siempre se toman en ese orden, así no hay deadlock. El tope por comprobante vuelve como
// *domain.TransferPublishError (proof_quantity_used); el tope por evento, como false.
func (r *transferRepository) CreatePublished(ctx context.Context, t *domain.Transfer, maxOpen int) (bool, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('transfer_publish:' || $1 || ':' || $2, 0))`,
		t.SellerID, t.EventID); err != nil {
		return false, err
	}
	if maxOpen > 0 {
		closed := make([]string, len(domain.ClosedTransferStatuses))
		for i, status := range domain.ClosedTransferStatuses {
			closed[i] = string(status)
		}
		var open int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM transfers
			WHERE seller_id = $1 AND event_id = $2 AND status <> ALL($3::text[])`,
			t.SellerID, t.EventID, pq.Array(closed)).Scan(&open); err != nil {
			return false, err
		}
		if open >= maxOpen {
			return false, nil
		}
	}
	if t.ProofOrderKey != nil && *t.ProofOrderKey != "" && t.TicketTierName != nil {
		if err := checkProofQuantityTx(ctx, tx, t); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO transfers (id, event_id, seller_id, status, price_agreed, created_at, updated_at,
			currency, face_value, ticket_tier_name, service_fee, delivery_method, ticketera, proof_file_key, seller_account_id,
			proof_order_key, proof_quantity)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
		t.ID, t.EventID, t.SellerID, t.Status, t.PriceAgreed, t.CreatedAt, t.UpdatedAt,
		t.Currency, t.FaceValue, t.TicketTierName, t.ServiceFee, t.DeliveryMethod, t.Ticketera, t.ProofFileKey, t.SellerAccountID,
		t.ProofOrderKey, t.ProofQuantity,
	); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// checkProofQuantityTx toma el lock de la compra y cuenta las transferencias de esa compra y tanda (sin mayúsculas,
// como CheckPublishEvent). Qué estados liberan el lugar y el mensaje los decide domain.CheckProofQuantity.
func checkProofQuantityTx(ctx context.Context, tx *sql.Tx, t *domain.Transfer) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('transfer_proof:' || $1, 0))`, *t.ProofOrderKey); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT seller_id::text, status FROM transfers
		WHERE proof_order_key = $1 AND lower(ticket_tier_name) = lower($2)`,
		*t.ProofOrderKey, *t.TicketTierName)
	if err != nil {
		return err
	}
	defer rows.Close()
	var uses []domain.ProofOrderUse
	for rows.Next() {
		var use domain.ProofOrderUse
		if err := rows.Scan(&use.SellerID, &use.Status); err != nil {
			return err
		}
		uses = append(uses, use)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	quantity := 1
	if t.ProofQuantity != nil {
		quantity = *t.ProofQuantity
	}
	return domain.CheckProofQuantity(uses, t.SellerID, quantity)
}

func (r *transferRepository) GetTransferByID(ctx context.Context, id string) (*domain.Transfer, error) {
	query := `SELECT ` + transferColumns + ` FROM transfers WHERE id = $1`
	t, err := scanTransfer(r.db.QueryRowContext(ctx, query, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.ErrTransferNotFound
		}
		return nil, err
	}
	return &t, nil
}

// transferColumns son las columnas que lee scanTransfer, en ese orden. Las del cobro con split (migración 00015)
// vienen NULL en las transferencias viejas.
const transferColumns = `id, event_id, seller_id, buyer_id, chat_id, ticket_file_url, status, price_agreed, created_at, updated_at,
	currency, face_value, ticket_tier_name, service_fee, marketplace_fee, delivery_method, ticketera, proof_file_key,
	reserved_until, delivery_due_at, auto_complete_at, seller_account_id`

type rowScanner interface {
	Scan(dest ...interface{}) error
}

func scanTransfer(row rowScanner) (domain.Transfer, error) {
	var t domain.Transfer
	err := row.Scan(transferScanDest(&t)...)
	t.FillProofVerified()
	return t, err
}

// transferScanDest: los destinos de Scan en el orden de transferColumns.
func transferScanDest(t *domain.Transfer) []interface{} {
	return []interface{}{
		&t.ID, &t.EventID, &t.SellerID, &t.BuyerID, &t.ChatID,
		&t.TicketFileURL, &t.Status, &t.PriceAgreed, &t.CreatedAt, &t.UpdatedAt,
		&t.Currency, &t.FaceValue, &t.TicketTierName, &t.ServiceFee, &t.MarketplaceFee, &t.DeliveryMethod, &t.Ticketera,
		&t.ProofFileKey, &t.ReservedUntil, &t.DeliveryDueAt, &t.AutoCompleteAt, &t.SellerAccountID,
	}
}

// UpdateStatus cambia el estado solo si la transferencia sigue en uno de los estados `from` (UPDATE condicional:
// dos pedidos o dos webhooks a la vez no pueden pisarse). Devuelve false si no cambió ninguna fila.
func (r *transferRepository) UpdateStatus(ctx context.Context, transferID string, from []domain.TransferStatus, status domain.TransferStatus, ticketURL *string) (bool, error) {
	allowed := make([]string, len(from))
	for i, st := range from {
		allowed[i] = string(st)
	}
	query := `
		UPDATE transfers
		SET status = $1, ticket_file_url = COALESCE($2, ticket_file_url), updated_at = NOW()
		WHERE id = $3 AND status::text = ANY($4::text[])
	`
	res, err := r.db.ExecContext(ctx, query, status, ticketURL, transferID, pq.Array(allowed))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// transferSellerActiveSQL: una cuenta suspendida no puede entrar a entregar la entrada, así que mientras dure la
// suspensión lo que publicó no se ve ni se reserva. Lo que ya está pago sigue su curso (si no entrega, se devuelve).
const transferSellerActiveSQL = `NOT EXISTS (SELECT 1 FROM users su WHERE su.id::text = seller_id::text AND su.suspended_at IS NOT NULL)`

// Reserve es un UPDATE condicional: entre dos compradores a la vez solo uno cambia la fila. En el SET, buyer_id y
// chat_id son los valores de antes: el mismo comprador que vuelve a reservar conserva su chat.
func (r *transferRepository) Reserve(ctx context.Context, transferID, buyerID, chatID string, until, now time.Time) (*domain.Transfer, error) {
	query := `
		UPDATE transfers
		SET status = $1,
			chat_id = CASE WHEN buyer_id::text = $2 AND chat_id IS NOT NULL THEN chat_id ELSE $3 END,
			buyer_id = $2, reserved_until = $4, updated_at = NOW()
		WHERE id = $5 AND seller_id::text <> $2 AND ` + transferSellerActiveSQL + `
			AND (status = $6 OR (status = $1 AND (reserved_until IS NULL OR reserved_until <= $7)))
		RETURNING ` + transferColumns
	t, err := scanTransfer(r.db.QueryRowContext(ctx, query, domain.TransferStatusReserved, buyerID, chatID, until, transferID,
		domain.TransferStatusAvailable, now))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// ReleaseReservation saca al comprador y su chat: la transferencia vuelve a estar a la venta para cualquiera.
func (r *transferRepository) ReleaseReservation(ctx context.Context, transferID, buyerID string) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE transfers
		SET status = $1, buyer_id = NULL, chat_id = NULL, reserved_until = NULL, updated_at = NOW()
		WHERE id = $2 AND status = $3 AND buyer_id::text = $4`,
		domain.TransferStatusAvailable, transferID, domain.TransferStatusReserved, buyerID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

func (r *transferRepository) SetMarketplaceFee(ctx context.Context, transferID string, fee float64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE transfers SET marketplace_fee = $1, updated_at = NOW() WHERE id = $2`, fee, transferID)
	return err
}

// MarkPaid: el pago se aprobó para la reserva de buyerID. Desde PAYMENT_PENDING también (efectivo aprobado después).
func (r *transferRepository) MarkPaid(ctx context.Context, transferID, buyerID string, deliveryDueAt time.Time) (bool, error) {
	return r.execChanged(ctx, `
		UPDATE transfers
		SET status = $1, reserved_until = NULL, delivery_due_at = $2, updated_at = NOW()
		WHERE id = $3 AND buyer_id::text = $4 AND status = ANY($5::text[])`,
		domain.TransferStatusPaid, deliveryDueAt, transferID, buyerID,
		pq.Array([]string{string(domain.TransferStatusReserved), string(domain.TransferStatusPaymentPending)}))
}

// MarkTicketSent: el vendedor entregó la entrada paga. Sin archivo (entrega nominal) queda el link viejo en NULL.
func (r *transferRepository) MarkTicketSent(ctx context.Context, transferID, sellerID string, ticketKey *string, autoCompleteAt time.Time) (bool, error) {
	return r.execChanged(ctx, `
		UPDATE transfers
		SET status = $1, ticket_file_url = $2, auto_complete_at = $3, updated_at = NOW()
		WHERE id = $4 AND seller_id::text = $5 AND status = $6`,
		domain.TransferStatusTicketSent, ticketKey, autoCompleteAt, transferID, sellerID, domain.TransferStatusPaid)
}

func (r *transferRepository) queryTransfers(ctx context.Context, query string, args ...interface{}) ([]domain.Transfer, error) {
	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var transfers []domain.Transfer
	for rows.Next() {
		t, err := scanTransfer(rows)
		if err != nil {
			return nil, err
		}
		transfers = append(transfers, t)
	}
	return transfers, rows.Err()
}

// ReleaseExpiredReservations: la reserva venció y nadie pagó. Una reserva vencida ya se podía volver a reservar; esto la
// muestra a la venta en la lista y le avisa al vendedor.
func (r *transferRepository) ReleaseExpiredReservations(ctx context.Context, before time.Time, limit int) ([]domain.Transfer, error) {
	return r.queryTransfers(ctx, `
		UPDATE transfers
		SET status = CASE WHEN EXISTS (SELECT 1 FROM users u WHERE u.id::text = seller_id::text AND u.deleted_at IS NOT NULL) THEN $5 ELSE $1 END,
			buyer_id = NULL, chat_id = NULL, reserved_until = NULL, updated_at = NOW()
		WHERE id IN (
			SELECT id FROM transfers
			WHERE status = $2 AND reserved_until IS NOT NULL AND reserved_until < $3
			ORDER BY reserved_until
			LIMIT $4
			FOR UPDATE SKIP LOCKED)
		AND status = $2 AND reserved_until < $3
		RETURNING `+transferColumns,
		domain.TransferStatusAvailable, domain.TransferStatusReserved, before, limit, domain.TransferStatusCancelled)
}

func (r *transferRepository) ListOverdueDeliveries(ctx context.Context, now time.Time, limit int) ([]string, error) {
	rows, err := r.db.QueryContext(ctx, `
		SELECT id FROM transfers
		WHERE status = $1 AND delivery_due_at IS NOT NULL AND delivery_due_at < $2
		ORDER BY delivery_due_at
		LIMIT $3`, domain.TransferStatusPaid, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *transferRepository) ListDeliveriesDueSoon(ctx context.Context, now, before, paidBefore time.Time, limit int) ([]domain.Transfer, error) {
	return r.queryTransfers(ctx, `
		SELECT `+transferColumns+` FROM transfers
		WHERE status = $1 AND delivery_due_at > $2 AND delivery_due_at <= $3 AND updated_at < $4
		ORDER BY delivery_due_at
		LIMIT $5`, domain.TransferStatusPaid, now, before, paidBefore, limit)
}

func (r *transferRepository) CompleteDue(ctx context.Context, now time.Time, limit int) ([]domain.Transfer, error) {
	return r.queryTransfers(ctx, `
		UPDATE transfers
		SET status = $1, updated_at = NOW()
		WHERE id IN (
			SELECT id FROM transfers
			WHERE status = $2 AND auto_complete_at IS NOT NULL AND auto_complete_at < $3
			ORDER BY auto_complete_at
			LIMIT $4
			FOR UPDATE SKIP LOCKED)
		AND status = $2
		RETURNING `+transferColumns,
		domain.TransferStatusCompleted, domain.TransferStatusTicketSent, now, limit)
}

func (r *transferRepository) ListReconcileCandidates(ctx context.Context, since time.Time, limit int) ([]domain.Transfer, error) {
	return r.queryTransfers(ctx, `
		SELECT `+transferColumns+` FROM transfers
		WHERE service_fee IS NOT NULL AND (updated_at >= $1 OR status = $3)
		ORDER BY (status = $3) DESC, updated_at DESC
		LIMIT $2`, since, limit, domain.TransferStatusPaymentPending)
}

// MarkPaymentPending: pago en efectivo iniciado. Ya no vence con la reserva: espera a que Mercado Pago lo apruebe o
// lo rechace.
func (r *transferRepository) MarkPaymentPending(ctx context.Context, transferID, buyerID string) (bool, error) {
	return r.execChanged(ctx, `
		UPDATE transfers SET status = $1, reserved_until = NULL, updated_at = NOW()
		WHERE id = $2 AND buyer_id::text = $3 AND status = $4`,
		domain.TransferStatusPaymentPending, transferID, buyerID, domain.TransferStatusReserved)
}

func (r *transferRepository) ReleasePendingPayment(ctx context.Context, transferID, buyerID string) (bool, error) {
	return r.execChanged(ctx, `
		UPDATE transfers
		SET status = $1, buyer_id = NULL, chat_id = NULL, reserved_until = NULL, updated_at = NOW()
		WHERE id = $2 AND buyer_id::text = $3 AND status = $4`,
		domain.TransferStatusAvailable, transferID, buyerID, domain.TransferStatusPaymentPending)
}

func (r *transferRepository) execChanged(ctx context.Context, query string, args ...interface{}) (bool, error) {
	res, err := r.db.ExecContext(ctx, query, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// GetTransfers lista las transferencias disponibles más las de quien consulta (como vendedor o comprador).
// Las de otras personas que ya están en trato no se muestran: tienen el chat, el comprador y el link a la entrada.
func (r *transferRepository) GetTransfers(ctx context.Context, status *string, viewerID string) ([]domain.Transfer, error) {
	query := `
		SELECT ` + transferColumns + `
		FROM transfers
		WHERE ((status::text = 'AVAILABLE' AND ` + transferSellerActiveSQL + `) OR seller_id::text = $1 OR buyer_id::text = $1)
	`
	args := []interface{}{viewerID}
	if status != nil {
		query += ` AND status = $2`
		args = append(args, *status)
	}
	// Las propias primero: con más de 50 publicadas, a quien pagó le desaparecía su entrada de la lista.
	query += ` ORDER BY (seller_id::text = $1 OR COALESCE(buyer_id::text = $1, FALSE)) DESC, created_at DESC LIMIT 50`

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	transfers := make([]domain.Transfer, 0)
	for rows.Next() {
		t, err := scanTransfer(rows)
		if err != nil {
			return nil, err
		}
		transfers = append(transfers, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return transfers, nil
}
