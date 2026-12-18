package postgres

import (
	"context"
	"database/sql"
	"errors"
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

func (r *transferRepository) CreateTransfer(ctx context.Context, transfer *domain.Transfer) error {
	query := `
		INSERT INTO transfers (id, event_id, seller_id, buyer_id, chat_id, ticket_file_url, status, price_agreed, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
	`
	_, err := r.db.ExecContext(ctx, query,
		transfer.ID, transfer.EventID, transfer.SellerID, transfer.BuyerID,
		transfer.ChatID, transfer.TicketFileURL, transfer.Status, transfer.PriceAgreed,
		transfer.CreatedAt, transfer.UpdatedAt,
	)
	return err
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
	err := row.Scan(
		&t.ID, &t.EventID, &t.SellerID, &t.BuyerID, &t.ChatID,
		&t.TicketFileURL, &t.Status, &t.PriceAgreed, &t.CreatedAt, &t.UpdatedAt,
		&t.Currency, &t.FaceValue, &t.TicketTierName, &t.ServiceFee, &t.MarketplaceFee, &t.DeliveryMethod, &t.Ticketera,
		&t.ProofFileKey, &t.ReservedUntil, &t.DeliveryDueAt, &t.AutoCompleteAt, &t.SellerAccountID,
	)
	return t, err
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

func (r *transferRepository) UpdateStartDeal(ctx context.Context, transferID, buyerID, chatID string) error {
	query := `
		UPDATE transfers
		SET status = $1, buyer_id = $2, chat_id = $3, updated_at = NOW()
		WHERE id = $4 AND status = $5 AND buyer_id IS NULL
	`
	res, err := r.db.ExecContext(ctx, query, domain.TransferStatusNegotiating, buyerID, chatID, transferID, domain.TransferStatusAvailable)
	if err != nil {
		return err
	}
	rowsAffected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if rowsAffected == 0 {
		return errors.New("conflict: transfer not available")
	}
	return nil
}

// GetTransfers lista las transferencias disponibles más las de quien consulta (como vendedor o comprador).
// Las de otras personas que ya están en trato no se muestran: tienen el chat, el comprador y el link a la entrada.
func (r *transferRepository) GetTransfers(ctx context.Context, status *string, viewerID string) ([]domain.Transfer, error) {
	query := `
		SELECT ` + transferColumns + `
		FROM transfers
		WHERE (status::text = 'AVAILABLE' OR seller_id::text = $1 OR buyer_id::text = $1)
	`
	args := []interface{}{viewerID}
	if status != nil {
		query += ` AND status = $2`
		args = append(args, *status)
	}
	query += ` ORDER BY created_at DESC LIMIT 50`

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
