package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/lib/pq"
)

// TransferDisputeRepository guarda las disputas de transferencias (tabla transfer_disputes, migración 00015).
type TransferDisputeRepository struct {
	db *sql.DB
}

var _ ports.TransferDisputeRepository = (*TransferDisputeRepository)(nil)

func NewTransferDisputeRepository(db *sql.DB) *TransferDisputeRepository {
	return &TransferDisputeRepository{db: db}
}

const disputeColumns = `d.id, d.transfer_id, d.opened_by, d.reason, d.buyer_evidence, d.seller_reply, d.seller_evidence,
	d.seller_reply_due_at, d.resolution, d.resolution_note, d.resolved_by, d.resolved_at, d.created_at`

func scanDispute(row rowScanner, extra ...interface{}) (*domain.TransferDispute, error) {
	var d domain.TransferDispute
	var buyerEvidence, sellerEvidence pq.StringArray
	dest := []interface{}{&d.ID, &d.TransferID, &d.OpenedBy, &d.Reason, &buyerEvidence, &d.SellerReply, &sellerEvidence,
		&d.SellerReplyDueAt, &d.Resolution, &d.ResolutionNote, &d.ResolvedBy, &d.ResolvedAt, &d.CreatedAt}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return nil, err
	}
	d.BuyerEvidence, d.SellerEvidence = []string(buyerEvidence), []string(sellerEvidence)
	if d.BuyerEvidence == nil {
		d.BuyerEvidence = []string{}
	}
	if d.SellerEvidence == nil {
		d.SellerEvidence = []string{}
	}
	return &d, nil
}

func (r *TransferDisputeRepository) OpenDispute(ctx context.Context, d domain.TransferDispute, now time.Time) (*domain.TransferDispute, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		UPDATE transfers SET status = $1, updated_at = NOW()
		WHERE id = $2 AND buyer_id::text = $3 AND status = $4 AND (auto_complete_at IS NULL OR auto_complete_at > $5)`,
		domain.TransferStatusDisputed, d.TransferID, d.OpenedBy, domain.TransferStatusTicketSent, now)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		return nil, fmt.Errorf("%w: transfer is not open to disputes", domain.ErrTransferInvalidTransition)
	}
	if d.BuyerEvidence == nil {
		d.BuyerEvidence = []string{}
	}
	saved, err := scanDispute(tx.QueryRowContext(ctx, `
		INSERT INTO transfer_disputes AS d (transfer_id, opened_by, reason, buyer_evidence, seller_reply_due_at)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING `+disputeColumns,
		d.TransferID, d.OpenedBy, d.Reason, pq.Array(d.BuyerEvidence), d.SellerReplyDueAt))
	if err != nil {
		return nil, fmt.Errorf("saving dispute: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return saved, nil
}

func (r *TransferDisputeRepository) GetLatestDispute(ctx context.Context, transferID string) (*domain.TransferDispute, error) {
	d, err := scanDispute(r.db.QueryRowContext(ctx, `
		SELECT `+disputeColumns+` FROM transfer_disputes d
		WHERE d.transfer_id = $1
		ORDER BY d.created_at DESC
		LIMIT 1`, transferID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, domain.ErrDisputeNotFound
	}
	return d, err
}

func (r *TransferDisputeRepository) ReplyDispute(ctx context.Context, disputeID, reply string, evidence []string, now time.Time) (bool, error) {
	if evidence == nil {
		evidence = []string{}
	}
	res, err := r.db.ExecContext(ctx, `
		UPDATE transfer_disputes
		SET seller_reply = $2, seller_evidence = $3
		WHERE id = $1 AND resolved_at IS NULL AND seller_reply IS NULL
			AND (seller_reply_due_at IS NULL OR seller_reply_due_at > $4)`,
		disputeID, reply, pq.Array(evidence), now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (r *TransferDisputeRepository) ResolveDispute(ctx context.Context, disputeID, resolution, note, resolvedBy string, now time.Time) (bool, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE transfer_disputes
		SET resolution = $2, resolution_note = $3, resolved_by = $4, resolved_at = $5
		WHERE id = $1 AND resolved_at IS NULL`,
		disputeID, resolution, note, resolvedBy, now)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// prefixedTransferColumns: las columnas de transfers con el alias t (transfer_disputes también tiene id y created_at).
var prefixedTransferColumns = func() string {
	cols := strings.Split(transferColumns, ",")
	for i, c := range cols {
		cols[i] = "t." + strings.TrimSpace(c)
	}
	return strings.Join(cols, ", ")
}()

func (r *TransferDisputeRepository) ListDisputeCases(ctx context.Context, open bool, limit int) ([]domain.TransferDisputeCase, error) {
	filter, order := "d.resolved_at IS NULL", "d.created_at ASC"
	if !open {
		filter, order = "d.resolved_at IS NOT NULL", "d.resolved_at DESC"
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT `+disputeColumns+`, `+prefixedTransferColumns+`
		FROM transfer_disputes d
		JOIN transfers t ON t.id = d.transfer_id
		WHERE `+filter+`
		ORDER BY `+order+`
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cases []domain.TransferDisputeCase
	for rows.Next() {
		var t domain.Transfer
		d, err := scanDispute(rows, transferScanDest(&t)...)
		if err != nil {
			return nil, err
		}
		t.FillProofVerified()
		cases = append(cases, domain.TransferDisputeCase{Dispute: *d, Transfer: t})
	}
	return cases, rows.Err()
}
