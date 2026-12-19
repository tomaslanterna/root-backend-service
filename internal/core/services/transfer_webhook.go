package services

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/google/uuid"
)

// Webhook v2 (B7): la notificación se guarda y se responde 200 enseguida; el procesamiento va aparte. Para procesarla
// se busca la cuenta del vendedor por el user_id de la notificación, se consulta el pago con su token (la fuente de
// verdad, nunca el cuerpo del webhook) y se aplica a la transferencia.

const (
	paymentWorkers      = 2
	paymentQueueSize    = 256
	paymentEventTimeout = 45 * time.Second
	// paymentInlineRetries son los reintentos en memoria (30 s, 2 min, 10 min). Después las retoma RetryPaymentEvents.
	paymentInlineRetries = 3
	// paymentMaxAttempts: después de esto una notificación queda pendiente con su error, para revisarla a mano.
	paymentMaxAttempts = 10
)

var paymentRetryBackoff = []time.Duration{30 * time.Second, 2 * time.Minute, 10 * time.Minute}

type paymentWorker struct {
	once  sync.Once
	queue chan int64
	// enqueue reemplaza la cola en los tests.
	enqueue func(id int64)
}

// errPaymentRetry: falló algo que se puede reintentar (Mercado Pago caído, la base, el estado cambió mientras tanto).
type errPaymentRetry struct {
	err      error
	attempts int
}

func (e *errPaymentRetry) Error() string { return e.err.Error() }
func (e *errPaymentRetry) Unwrap() error { return e.err }

func retryable(err error) error { return &errPaymentRetry{err: err} }

func (s *transferService) enqueuePayment(id int64) {
	if s.payments.enqueue != nil {
		s.payments.enqueue(id)
		return
	}
	s.payments.once.Do(func() {
		s.payments.queue = make(chan int64, paymentQueueSize)
		for i := 0; i < paymentWorkers; i++ {
			go s.runPaymentWorker()
		}
	})
	select {
	case s.payments.queue <- id:
	default:
		// Queda guardada: la retoma RetryPaymentEvents.
		log.Printf("payments: queue full, webhook event %d waits for the retry job", id)
	}
}

func (s *transferService) runPaymentWorker() {
	for id := range s.payments.queue {
		ctx, cancel := context.WithTimeout(context.Background(), paymentEventTimeout)
		err := s.ProcessPaymentEvent(ctx, id)
		cancel()
		var retry *errPaymentRetry
		if errors.As(err, &retry) && retry.attempts <= paymentInlineRetries && retry.attempts > 0 {
			eventID := id
			time.AfterFunc(paymentRetryBackoff[retry.attempts-1], func() { s.enqueuePayment(eventID) })
		}
	}
}

func (s *transferService) paymentsReady() bool {
	c := s.checkout
	return c != nil && c.Payments != nil && c.Accounts != nil && c.Sellers != nil && c.Provider != nil
}

// ReceivePaymentNotification guarda la notificación (una por pago y acción) y la manda a procesar.
func (s *transferService) ReceivePaymentNotification(ctx context.Context, n domain.PaymentNotification) error {
	if !s.paymentsReady() {
		return domain.ErrPaymentsNotConfigured
	}
	if n.Topic != "payment" {
		return nil // merchant_order y otros: el pago llega por su propia notificación
	}
	event, err := s.checkout.Payments.SaveWebhookEvent(ctx, n)
	if err != nil {
		return err
	}
	s.enqueuePayment(event.ID)
	return nil
}

// RetryPaymentEvents manda a procesar las notificaciones pendientes de hace más de un minuto.
func (s *transferService) RetryPaymentEvents(ctx context.Context) (int, error) {
	if !s.paymentsReady() {
		return 0, nil
	}
	events, err := s.checkout.Payments.PendingWebhookEvents(ctx, s.checkout.Now().Add(-time.Minute), paymentMaxAttempts, 100)
	if err != nil {
		return 0, err
	}
	for _, event := range events {
		s.enqueuePayment(event.ID)
	}
	return len(events), nil
}

// ProcessPaymentEvent procesa una notificación guardada. Un error que se puede reintentar deja la notificación
// pendiente (y vuelve como *errPaymentRetry); uno que no, la cierra con el error anotado.
func (s *transferService) ProcessPaymentEvent(ctx context.Context, eventID int64) error {
	if !s.paymentsReady() {
		return domain.ErrPaymentsNotConfigured
	}
	repo := s.checkout.Payments
	event, err := repo.GetWebhookEvent(ctx, eventID)
	if err != nil {
		return err
	}
	if event.ProcessedAt != nil {
		return nil
	}
	processErr := s.processPayment(ctx, event)
	var retry *errPaymentRetry
	isRetry := errors.As(processErr, &retry)
	message := ""
	if processErr != nil {
		message = processErr.Error()
		log.Printf("payments: webhook event %d (payment %s): %v", event.ID, event.ResourceID, processErr)
	}
	if err := repo.FinishWebhookEvent(ctx, event.ID, event.ReceivedAt, message, isRetry); err != nil {
		log.Printf("payments: finishing webhook event %d: %v", event.ID, err)
	}
	if isRetry {
		retry.attempts = event.Attempts + 1
		return retry
	}
	return processErr
}

func (s *transferService) processPayment(ctx context.Context, event *domain.PaymentWebhookEvent) error {
	cfg := s.checkout
	if event.ProviderUserID == "" {
		return errors.New("notification without user_id: cannot tell whose payment it is")
	}
	account, err := cfg.Accounts.GetByProviderUserID(ctx, domain.PaymentProviderMercadoPago, event.ProviderUserID)
	if errors.Is(err, domain.ErrPaymentAccountNotFound) {
		return fmt.Errorf("no seller account for provider user %s", event.ProviderUserID)
	}
	if err != nil {
		return retryable(err)
	}
	token, _, err := cfg.Sellers.SellerAccessToken(ctx, account.UserID)
	if err != nil {
		// También ErrPaymentAccountReconnect: si el vendedor vuelve a conectar la cuenta, el reintento la procesa.
		return retryable(fmt.Errorf("seller token: %w", err))
	}
	payment, err := cfg.Provider.GetPayment(ctx, token, event.ResourceID)
	switch {
	case errors.Is(err, ports.ErrPaymentProviderUnauthorized):
		if reportErr := cfg.Sellers.ReportRejectedToken(ctx, account.UserID); reportErr != nil {
			log.Printf("payments: marking payment account of %s for reconnect: %v", account.UserID, reportErr)
		}
		return retryable(err)
	case errors.Is(err, ports.ErrPaymentProviderUnavailable):
		return retryable(err)
	case err != nil:
		return err // no existe para esa cuenta o el id no sirve
	}

	transfer, err := s.transferRepo.GetTransferByID(ctx, payment.ExternalReference)
	if errors.Is(err, domain.ErrTransferNotFound) {
		return fmt.Errorf("%w: no transfer %q", domain.ErrPaymentMismatch, payment.ExternalReference)
	}
	if err != nil {
		return retryable(err)
	}
	facts := domain.PaymentFacts{
		Status: payment.Status, ExternalReference: payment.ExternalReference, Amount: payment.Amount, Currency: payment.Currency,
		CollectorID: payment.CollectorID, SellerProviderUserID: account.ProviderUserID,
		BuyerID: payment.Metadata[domain.PaymentMetadataBuyerID],
	}
	if transfer.SellerID != account.UserID {
		return fmt.Errorf("%w: transfer %s belongs to another seller", domain.ErrPaymentMismatch, transfer.ID)
	}
	if err := domain.CheckPaymentMatches(transfer, facts); err != nil {
		log.Printf("⚠️ payments: payment %s does not match transfer %s: %v", payment.ID, transfer.ID, err)
		return err
	}

	record := domain.Payment{
		TransferID: transfer.ID, Provider: domain.PaymentProviderMercadoPago, ProviderPaymentID: payment.ID,
		SellerAccountID: &account.ID, ProviderUserID: account.ProviderUserID, Status: payment.Status,
		StatusDetail: payment.StatusDetail, Amount: payment.Amount, Currency: payment.Currency, Raw: payment.Raw,
		ApprovedAt: payment.ApprovedAt, BuyerID: facts.BuyerID,
	}
	if payment.ProviderFee > 0 {
		record.ProviderFee = &payment.ProviderFee
	}
	if payment.MarketplaceFee > 0 {
		record.MarketplaceFee = &payment.MarketplaceFee
	}
	saved, err := cfg.Payments.UpsertPayment(ctx, record)
	if err != nil {
		return retryable(err)
	}
	if facts.BuyerID == "" && transfer.BuyerID != nil {
		facts.BuyerID = *transfer.BuyerID
	}
	if facts.EarlierApprovedPayment, err = cfg.Payments.HasEarlierApprovedPayment(ctx, transfer.ID, payment.ID, facts.BuyerID, saved.ApprovedAt); err != nil {
		return retryable(err)
	}

	action := domain.DecidePaymentAction(transfer, facts)
	if err := s.applyPaymentAction(ctx, action, transfer, facts.BuyerID, token, saved); err != nil {
		return err
	}
	if action == domain.PaymentActionNone && payment.Status == "in_mediation" {
		log.Printf("⚠️ payments: payment %s of transfer %s is in mediation at Mercado Pago", payment.ID, transfer.ID)
	}
	return nil
}

// applyPaymentAction aplica la decisión. Si el UPDATE condicional no cambia nada, el estado cambió entre la lectura y
// el UPDATE: se reintenta y se vuelve a decidir con el estado nuevo.
func (s *transferService) applyPaymentAction(ctx context.Context, action domain.PaymentAction, transfer *domain.Transfer,
	buyerID, token string, payment *domain.Payment) error {
	var changed bool
	var err error
	switch action {
	case domain.PaymentActionNone:
		return nil
	case domain.PaymentActionMarkPaid:
		var eventStart *time.Time
		if event, eventErr := s.transferEvent(ctx, transfer.EventID, transfer.SellerID); eventErr == nil && event != nil {
			eventStart = &event.Date
		}
		due := domain.TransferDeliveryDue(s.checkout.Now(), eventStart)
		if changed, err = s.transferRepo.MarkPaid(ctx, transfer.ID, buyerID, due); err == nil && changed {
			s.postTransferSystemMessage(ctx, transfer, domain.TransferStatusPaid, "[Pago Confirmado]")
			s.notifyPayment(ctx, transfer.SellerID, "transfer.paid", transfer, payment, "Te pagaron tu entrada",
				"Entregásela a quien la compró desde root. Tenés hasta 24 horas, o hasta 6 horas antes del evento.")
			s.notifyPayment(ctx, buyerID, "transfer.paid", transfer, payment, "Pago confirmado",
				"El vendedor ya tiene que entregarte la entrada. Te avisamos cuando la mande.")
		}
	case domain.PaymentActionMarkPending:
		changed, err = s.transferRepo.MarkPaymentPending(ctx, transfer.ID, buyerID)
	case domain.PaymentActionRelease:
		if changed, err = s.transferRepo.ReleasePendingPayment(ctx, transfer.ID, buyerID); err == nil && changed {
			s.notifyPayment(ctx, transfer.SellerID, "transfer.released", transfer, payment, "Tu entrada sigue a la venta",
				"El pago en efectivo no se completó. Ya la puede comprar otra persona.")
		}
	case domain.PaymentActionRefundLate, domain.PaymentActionRefundDuplicate:
		reason := domain.RefundReasonLatePayment
		body := "La entrada ya no estaba reservada para vos cuando se aprobó el pago. Te devolvimos la plata."
		if action == domain.PaymentActionRefundDuplicate {
			reason = domain.RefundReasonDuplicatePayment
			body = "Pagaste dos veces la misma entrada. Te devolvimos el pago repetido."
		}
		if err := s.refundPayment(ctx, token, payment, reason, domain.RefundIdempotencyKey(reason, payment.ProviderPaymentID), nil); err != nil {
			return err
		}
		s.notifyPayment(ctx, buyerID, "transfer.refunded", transfer, payment, "Te devolvimos el pago", body)
		return nil
	case domain.PaymentActionMarkRefunded:
		if changed, err = s.transferRepo.UpdateStatus(ctx, transfer.ID, domain.TransferRefundableStatuses, domain.TransferStatusRefunded, nil); err == nil && changed {
			s.postTransferSystemMessage(ctx, transfer, domain.TransferStatusRefunded, "[Pago devuelto]")
			for _, user := range []string{transfer.SellerID, buyerID} {
				s.notifyPayment(ctx, user, "transfer.refunded", transfer, payment, "Pago devuelto", "El pago de la entrada se devolvió.")
			}
		}
	case domain.PaymentActionMarkChargeback:
		if changed, err = s.transferRepo.UpdateStatus(ctx, transfer.ID, domain.TransferChargebackStatuses, domain.TransferStatusChargeback, nil); err == nil && changed {
			log.Printf("⚠️ payments: chargeback on payment %s of transfer %s", payment.ProviderPaymentID, transfer.ID)
		}
	default:
		return fmt.Errorf("unknown payment action %q", action)
	}
	if err != nil {
		return retryable(err)
	}
	if !changed {
		return retryable(fmt.Errorf("transfer %s changed while applying %s", transfer.ID, action))
	}
	return nil
}

// refundPayment devuelve el pago completo desde la cuenta del vendedor. Es idempotente por clave: si ya se devolvió no
// hace nada, y la misma clave hace que Mercado Pago no lo devuelva dos veces.
func (s *transferService) refundPayment(ctx context.Context, token string, payment *domain.Payment, reason, key string, requestedBy *string) error {
	refund, err := s.checkout.Payments.CreateRefund(ctx, domain.Refund{
		PaymentID: payment.ID, Amount: payment.Amount, Reason: reason, RequestedBy: requestedBy, IdempotencyKey: key,
	})
	if err != nil {
		return retryable(err)
	}
	if refund.Status == domain.RefundStatusApproved {
		return nil
	}
	result, err := s.checkout.Provider.Refund(ctx, token, payment.ProviderPaymentID, 0, refund.IdempotencyKey)
	if err != nil {
		text := err.Error()
		status := domain.RefundStatusPending
		retry := errors.Is(err, ports.ErrPaymentProviderUnavailable) || errors.Is(err, ports.ErrPaymentProviderUnauthorized)
		if !retry {
			status = domain.RefundStatusFailed
			log.Printf("⚠️ payments: refund of payment %s (%s) failed: %v", payment.ProviderPaymentID, reason, err)
		}
		if finishErr := s.checkout.Payments.FinishRefund(ctx, refund.ID, nil, status, &text); finishErr != nil {
			log.Printf("payments: saving refund %s: %v", refund.ID, finishErr)
		}
		if retry {
			return retryable(err)
		}
		return err
	}
	if err := s.checkout.Payments.FinishRefund(ctx, refund.ID, &result.ID, domain.RefundStatusApproved, nil); err != nil {
		log.Printf("payments: saving refund %s (provider refund %s): %v", refund.ID, result.ID, err)
	}
	return nil
}

func (s *transferService) postTransferSystemMessage(ctx context.Context, transfer *domain.Transfer, status domain.TransferStatus, preview string) {
	if transfer.ChatID == nil {
		return
	}
	msg := &domain.Message{
		ID:        uuid.New().String(),
		ChatID:    *transfer.ChatID,
		SenderID:  "00000000-0000-0000-0000-000000000000",
		Content:   string(status),
		Type:      domain.MessageTypeSystem,
		Metadata:  []byte(`{"event_id":"` + transfer.EventID + `","status":"` + string(status) + `"}`),
		Timestamp: time.Now(),
	}
	_ = s.messageRepo.CreateMessage(ctx, msg)
	_ = s.chatRepo.UpdateLastMessage(ctx, *transfer.ChatID, preview)
}

// notifyPayment avisa un cambio por un pago. La clave de deduplicación (que vale para siempre) lleva el pago: la misma
// notificación procesada dos veces avisa una vez, y otro pago de la misma entrada vuelve a avisar.
func (s *transferService) notifyPayment(ctx context.Context, userID, kind string, transfer *domain.Transfer, payment *domain.Payment, title, body string) {
	if s.notifications == nil || userID == "" {
		return
	}
	_ = s.notifications.Publish(ctx, domain.NotificationInput{UserID: userID, Type: kind, Category: domain.NotificationAccount,
		Title: title, Body: body, Data: map[string]string{"transfer_id": transfer.ID},
		DedupeKey: kind + ":" + transfer.ID + ":" + payment.ProviderPaymentID + ":" + userID})
}
