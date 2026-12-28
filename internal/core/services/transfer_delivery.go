package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/google/uuid"
)

// Entrega, confirmación y reembolsos (B8): el vendedor entrega la entrada paga, el comprador confirma que la recibió y
// root devuelve el pago desde la cuenta del vendedor cuando no se entregó o una disputa lo decide (B9, B10).

// TransferTicketStorage guarda la entrada entregada en una carpeta privada y la muestra con una URL firmada
// (s3.S3Service lo cumple).
type TransferTicketStorage interface {
	UploadToS3(ctx context.Context, file io.Reader, key string, contentType string) (string, error)
	GenerateViewUrl(ctx context.Context, key string, expiresIn time.Duration) (string, error)
}

// ticketViewTTL: lo que dura el link firmado a la entrada. La app lo pide de nuevo al abrir la transferencia.
const ticketViewTTL = 15 * time.Minute

// WithTicketStorage prende la entrega con archivo. Sin storage, entregar por archivo responde "no disponible".
func WithTicketStorage(service ports.TransferService, storage TransferTicketStorage) ports.TransferService {
	if s, ok := service.(*transferService); ok && storage != nil {
		s.tickets = storage
	}
	return service
}

// presentTransfer completa proof_verified y reemplaza la clave de la entrada por un link firmado, solo para las partes
// del trato. Los links de las transferencias viejas (cargados a mano) quedan como estaban.
func (s *transferService) presentTransfer(ctx context.Context, t *domain.Transfer, viewerID string) {
	if t == nil {
		return
	}
	// Quien compra ve si el comprobante es el original de la ticketera o una captura sin verificar.
	t.FillProofVerified()
	if t.TicketFileURL == nil {
		return
	}
	if t.SellerID != viewerID && (t.BuyerID == nil || *t.BuyerID != viewerID) {
		t.TicketFileURL = nil
		return
	}
	if !domain.IsTransferTicketKey(t.ID, *t.TicketFileURL) {
		return
	}
	if s.tickets == nil {
		t.TicketFileURL = nil
		return
	}
	url, err := s.tickets.GenerateViewUrl(ctx, *t.TicketFileURL, ticketViewTTL)
	if err != nil {
		log.Printf("transfers: signing ticket of %s: %v", t.ID, err)
		t.TicketFileURL = nil
		return
	}
	t.TicketFileURL = &url
}

// DeliverTicket: el vendedor entrega la entrada paga (POST /v1/transfers/{id}/deliver). Con entrega por archivo
// (delivery_method "file") el archivo es obligatorio; con entrega nominal alcanza con avisar que la transfirió en la
// ticketera (un archivo, si viene, queda como comprobante). Pasa a TICKET_SENT y fija cuándo se completa sola.
func (s *transferService) DeliverTicket(ctx context.Context, transferID, sellerID string, ticket *domain.TicketUpload) (*domain.Transfer, error) {
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckDelivery(transfer, sellerID, ticket != nil); err != nil {
		return nil, err
	}
	var key *string
	if ticket != nil {
		if s.tickets == nil {
			return nil, domain.ErrTicketStorageUnavailable
		}
		k := domain.TransferTicketPrefix(transfer.ID) + uuid.NewString() + "." + ticket.Ext
		if _, err := s.tickets.UploadToS3(ctx, bytes.NewReader(ticket.Data), k, ticket.ContentType); err != nil {
			return nil, fmt.Errorf("uploading ticket: %w", err)
		}
		key = &k
	}

	now := s.now()
	var eventStart, eventEnd *time.Time
	event, eventErr := s.transferEvent(ctx, transfer.EventID, sellerID)
	if eventErr != nil {
		event = nil
	}
	if event != nil {
		startsAt, endsAt := event.StartsAt(), event.EndsAt()
		eventStart, eventEnd = &startsAt, &endsAt
	}
	autoComplete := domain.TransferAutoCompleteAt(now, eventStart, eventEnd)
	changed, err := s.transferRepo.MarkTicketSent(ctx, transfer.ID, sellerID, key, autoComplete)
	if err != nil {
		return nil, err
	}
	if !changed {
		// Se devolvió o cambió mientras tanto (el archivo subido queda sin usar en la carpeta privada).
		return nil, fmt.Errorf("%w: status changed concurrently", domain.ErrTransferInvalidTransition)
	}

	s.postTransferSystemMessage(ctx, transfer, domain.TransferStatusTicketSent, "[Entrada enviada]")
	if transfer.BuyerID != nil {
		title := ""
		if event != nil {
			title = event.Title
		}
		s.notifyTransferUser(ctx, *transfer.BuyerID, "transfer.ticket_sent", transfer.ID, noticeTicketSent(title, key != nil))
	}

	updated, err := s.transferRepo.GetTransferByID(ctx, transfer.ID)
	if err != nil {
		return nil, err
	}
	s.presentTransfer(ctx, updated, sellerID)
	return updated, nil
}

// ConfirmReceived: el comprador confirma que recibió la entrada y entró bien (POST /v1/transfers/{id}/confirm). Pasa a
// COMPLETED: ya no se puede abrir una disputa.
func (s *transferService) ConfirmReceived(ctx context.Context, transferID, buyerID string) (*domain.Transfer, error) {
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return nil, err
	}
	if transfer.BuyerID == nil || *transfer.BuyerID != buyerID {
		return nil, domain.ErrTransferForbidden
	}
	if transfer.Status == domain.TransferStatusCompleted {
		s.presentTransfer(ctx, transfer, buyerID)
		return transfer, nil
	}
	if transfer.Status != domain.TransferStatusTicketSent {
		return nil, fmt.Errorf("%w: %s -> %s", domain.ErrTransferInvalidTransition, transfer.Status, domain.TransferStatusCompleted)
	}
	changed, err := s.transferRepo.UpdateStatus(ctx, transfer.ID, []domain.TransferStatus{domain.TransferStatusTicketSent}, domain.TransferStatusCompleted, nil)
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, fmt.Errorf("%w: status changed concurrently", domain.ErrTransferInvalidTransition)
	}
	s.postTransferSystemMessage(ctx, transfer, domain.TransferStatusCompleted, "[Entrada recibida]")
	s.notifyTransferUser(ctx, transfer.SellerID, "transfer.completed", transfer.ID, noticeCompleted(s.noticeEventTitle(ctx, transfer), true))

	updated, err := s.transferRepo.GetTransferByID(ctx, transfer.ID)
	if err != nil {
		return nil, err
	}
	s.presentTransfer(ctx, updated, buyerID)
	return updated, nil
}

// RefundTransfer devuelve el pago completo al comprador desde la cuenta del vendedor y pasa la transferencia a
// REFUNDED. Lo usan los trabajos programados (no entregó a tiempo, B9) y la resolución de disputas (B10). Es
// idempotente: una transferencia ya devuelta no hace nada, y dos pedidos a la vez piden un solo reembolso.
func (s *transferService) RefundTransfer(ctx context.Context, transferID, reason string, requestedBy *string) error {
	if !s.paymentsReady() {
		return domain.ErrPaymentsNotConfigured
	}
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return err
	}
	switch {
	case transfer.Status == domain.TransferStatusRefunded:
		return nil
	case !statusListed(transfer.Status, domain.TransferRootRefundableStatuses):
		return fmt.Errorf("%w: cannot refund a %s transfer", domain.ErrTransferInvalidTransition, transfer.Status)
	}
	payment, err := s.checkout.Payments.GetKeptPayment(ctx, transfer.ID)
	if err != nil {
		return err
	}
	token, accountID, err := s.checkout.Sellers.SellerAccessToken(ctx, transfer.SellerID)
	if err != nil {
		return fmt.Errorf("seller token: %w", err)
	}
	if payment.SellerAccountID != nil && *payment.SellerAccountID != accountID {
		log.Printf("⚠️ payments: refund of transfer %s needs the account that collected payment %s", transfer.ID, payment.ProviderPaymentID)
		return domain.ErrRefundAccountChanged
	}
	err = s.refundPayment(ctx, token, payment, reason, domain.TransferRefundIdempotencyKey(payment.ProviderPaymentID), requestedBy)
	if errors.Is(err, ports.ErrPaymentProviderUnauthorized) {
		if reportErr := s.checkout.Sellers.ReportRejectedToken(ctx, transfer.SellerID); reportErr != nil {
			log.Printf("payments: marking payment account of %s for reconnect: %v", transfer.SellerID, reportErr)
		}
	}
	if err != nil {
		return err
	}

	// El webhook de Mercado Pago ("refunded") también la pasa a REFUNDED; el que llega primero avisa.
	changed, err := s.transferRepo.UpdateStatus(ctx, transfer.ID, domain.TransferRootRefundableStatuses, domain.TransferStatusRefunded, nil)
	if err != nil {
		return err
	}
	if changed {
		s.postTransferSystemMessage(ctx, transfer, domain.TransferStatusRefunded, "[Pago devuelto]")
		buyer := ""
		if transfer.BuyerID != nil {
			buyer = *transfer.BuyerID
		}
		title := s.noticeEventTitle(ctx, transfer)
		s.notifyPayment(ctx, buyer, "transfer.refunded", transfer, payment, noticeRefundedBuyer(title, reason))
		s.notifyPayment(ctx, transfer.SellerID, "transfer.refunded", transfer, payment, noticeRefundedSeller(title, reason))
	}
	return nil
}

func statusListed(status domain.TransferStatus, list []domain.TransferStatus) bool {
	for _, s := range list {
		if s == status {
			return true
		}
	}
	return false
}

func (s *transferService) now() time.Time {
	if s.checkout != nil && s.checkout.Now != nil {
		return s.checkout.Now()
	}
	return time.Now()
}

// notifyTransferUser avisa un paso del trato que pasa una sola vez (entrega, confirmación).
func (s *transferService) notifyTransferUser(ctx context.Context, userID, kind, transferID string, n transferNotice) {
	if s.notifications == nil || userID == "" {
		return
	}
	_ = s.notifications.Publish(ctx, domain.NotificationInput{UserID: userID, Type: kind, Category: domain.NotificationAccount,
		Title: n.Title, Body: n.Body, Data: map[string]string{"transfer_id": transferID}, DedupeKey: kind + ":" + transferID + ":" + userID})
}
