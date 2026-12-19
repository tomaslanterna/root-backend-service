package services

import (
	"context"
	"errors"
	"log"
	"time"

	"root-backend-service/internal/core/domain"
)

// Trabajos programados de transferencias (B9). Cada uno es idempotente y toma de a tandas: si el servidor se reinicia a
// la mitad, la próxima vuelta sigue donde quedó. Los corre cmd/api/transfer_jobs.go.

const (
	// reservationReleaseGrace: una reserva se libera un rato después de vencer, para que un pago aprobado justo al final
	// alcance a confirmarse (si llega más tarde, el webhook lo devuelve).
	reservationReleaseGrace = 2 * time.Minute
	transferJobBatch        = 100
	// reconcileWindow: la conciliación diaria revisa las transferencias que cambiaron en los últimos 3 días (se superpone
	// con las corridas anteriores por si alguna falló).
	reconcileWindow = 3 * 24 * time.Hour
	reconcileBatch  = 200
)

// ReleaseExpiredReservations vuelve a poner a la venta las reservas vencidas y le avisa al vendedor (cada minuto).
func (s *transferService) ReleaseExpiredReservations(ctx context.Context) (int, error) {
	released, err := s.transferRepo.ReleaseExpiredReservations(ctx, s.now().Add(-reservationReleaseGrace), transferJobBatch)
	if err != nil {
		return 0, err
	}
	for i, t := range released {
		if s.notifications == nil {
			break
		}
		n := noticeReleased(s.noticeEventTitle(ctx, &released[i]), releaseExpired)
		_ = s.notifications.Publish(ctx, domain.NotificationInput{UserID: t.SellerID, Type: "transfer.released", Category: domain.NotificationAccount,
			Title: n.Title, Body: n.Body,
			Data: map[string]string{"transfer_id": t.ID}, DedupeKey: "transfer.released:" + t.ID + ":expired:" + t.UpdatedAt.UTC().Format(time.RFC3339)})
	}
	return len(released), nil
}

// RefundOverdueDeliveries devuelve el pago de las entradas pagas que el vendedor no entregó a tiempo (cada 5 min).
// Una que no se puede devolver (sin pago guardado, el vendedor cambió de cuenta) queda en el log para revisarla a mano
// y se vuelve a intentar en la próxima vuelta.
func (s *transferService) RefundOverdueDeliveries(ctx context.Context) (int, error) {
	if !s.paymentsReady() {
		return 0, nil
	}
	ids, err := s.transferRepo.ListOverdueDeliveries(ctx, s.now(), transferJobBatch)
	if err != nil {
		return 0, err
	}
	refunded := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			return refunded, ctx.Err()
		}
		err := s.RefundTransfer(ctx, id, domain.RefundReasonNotDelivered, nil)
		switch {
		case err == nil:
			refunded++
		case errors.Is(err, domain.ErrTransferInvalidTransition):
			// Se entregó o cambió mientras tanto.
		case errors.Is(err, domain.ErrPaymentNotFound), errors.Is(err, domain.ErrRefundAccountChanged):
			log.Printf("⚠️ transfers: overdue transfer %s cannot be refunded automatically: %v", id, err)
		default:
			log.Printf("transfers: refunding overdue transfer %s: %v", id, err)
		}
	}
	return refunded, nil
}

const (
	// deliveryReminderBefore: el vendedor recibe un recordatorio cuando le quedan menos de 3 h para entregar…
	deliveryReminderBefore = 3 * time.Hour
	// deliveryReminderAfterPaid: …si pagaron hace más de 1 h (si no, acaba de recibir el aviso del pago con la hora).
	deliveryReminderAfterPaid = time.Hour
)

// RemindPendingDeliveries le recuerda al vendedor que entregue antes de que se devuelva el pago (cada 5 min). Un solo
// aviso por venta (la clave de deduplicación es de la transferencia).
func (s *transferService) RemindPendingDeliveries(ctx context.Context) (int, error) {
	if s.notifications == nil {
		return 0, nil
	}
	now := s.now()
	due, err := s.transferRepo.ListDeliveriesDueSoon(ctx, now, now.Add(deliveryReminderBefore), now.Add(-deliveryReminderAfterPaid), transferJobBatch)
	if err != nil {
		return 0, err
	}
	for i := range due {
		t := &due[i]
		s.notifyTransferUser(ctx, t.SellerID, "transfer.deliver_reminder", t.ID, noticeDeliverReminder(s.noticeEventTitle(ctx, t), *t.DeliveryDueAt))
	}
	return len(due), nil
}

// CompleteDueTransfers completa las entradas enviadas sin queja pasado auto_complete_at (cada 15 min). Las disputadas no
// se tocan: las resuelve un ADMIN (B10).
func (s *transferService) CompleteDueTransfers(ctx context.Context) (int, error) {
	completed, err := s.transferRepo.CompleteDue(ctx, s.now(), transferJobBatch)
	if err != nil {
		return 0, err
	}
	for i := range completed {
		t := &completed[i]
		s.postTransferSystemMessage(ctx, t, domain.TransferStatusCompleted, "[Venta completada]")
		s.notifyTransferUser(ctx, t.SellerID, "transfer.completed", t.ID, noticeCompleted(s.noticeEventTitle(ctx, t), false))
	}
	return len(completed), nil
}

// ReconcilePayments compara, una vez por día, los pagos de Mercado Pago de cada transferencia que cambió hace poco con
// los guardados. Un pago que falta o con otro estado se manda a procesar como si hubiera llegado su notificación (así se
// recupera un webhook perdido) y queda en el log. Devuelve cuántas diferencias encontró.
func (s *transferService) ReconcilePayments(ctx context.Context) (int, error) {
	if !s.paymentsReady() {
		return 0, nil
	}
	transfers, err := s.transferRepo.ListReconcileCandidates(ctx, s.now().Add(-reconcileWindow), reconcileBatch)
	if err != nil {
		return 0, err
	}
	type seller struct {
		token, providerUserID string
		err                   error
	}
	sellers := map[string]*seller{}
	differences := 0
	for _, t := range transfers {
		if ctx.Err() != nil {
			return differences, ctx.Err()
		}
		sel, ok := sellers[t.SellerID]
		if !ok {
			sel = &seller{}
			sel.token, _, sel.err = s.checkout.Sellers.SellerAccessToken(ctx, t.SellerID)
			if sel.err == nil {
				account, err := s.checkout.Accounts.GetByUser(ctx, t.SellerID, domain.PaymentProviderMercadoPago)
				if err != nil {
					sel.err = err
				} else {
					sel.providerUserID = account.ProviderUserID
				}
			}
			if sel.err != nil {
				log.Printf("transfers: reconcile: seller %s skipped: %v", t.SellerID, sel.err)
			}
			sellers[t.SellerID] = sel
		}
		if sel.err != nil {
			continue
		}
		remote, err := s.checkout.Provider.SearchPayments(ctx, sel.token, t.ID)
		if err != nil {
			log.Printf("transfers: reconcile: searching payments of %s: %v", t.ID, err)
			continue
		}
		local, err := s.checkout.Payments.ListPayments(ctx, t.ID)
		if err != nil {
			return differences, err
		}
		saved := make(map[string]string, len(local))
		for _, p := range local {
			saved[p.ProviderPaymentID] = p.Status
		}
		for _, p := range remote {
			status, known := saved[p.ID]
			if known && status == p.Status {
				continue
			}
			differences++
			log.Printf("⚠️ transfers: reconcile: payment %s of transfer %s is %q at Mercado Pago and %q here", p.ID, t.ID, p.Status, status)
			if err := s.ReceivePaymentNotification(ctx, domain.PaymentNotification{Provider: domain.PaymentProviderMercadoPago,
				Topic: "payment", ResourceID: p.ID, Action: "reconcile", ProviderUserID: sel.providerUserID}); err != nil {
				log.Printf("transfers: reconcile: queueing payment %s: %v", p.ID, err)
			}
		}
		remoteIDs := make(map[string]bool, len(remote))
		for _, p := range remote {
			remoteIDs[p.ID] = true
		}
		for _, p := range local {
			if !remoteIDs[p.ProviderPaymentID] && p.ProviderUserID == sel.providerUserID {
				differences++
				log.Printf("⚠️ transfers: reconcile: payment %s of transfer %s is saved here but Mercado Pago does not list it", p.ProviderPaymentID, t.ID)
			}
		}
	}
	return differences, nil
}
