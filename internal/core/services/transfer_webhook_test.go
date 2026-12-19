package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Tests del webhook v2 (B7): guardar la notificación, consultar el pago con el token del vendedor y aplicarlo a la
// transferencia. La decisión en sí tiene su tabla en domain/transfer_payment_test.go.

type fakePaymentRepo struct {
	events   map[int64]*domain.PaymentWebhookEvent
	nextID   int64
	payments map[string]*domain.Payment
	refunds  map[string]*domain.Refund
	saveErr  error
}

func newFakePaymentRepo() *fakePaymentRepo {
	return &fakePaymentRepo{events: map[int64]*domain.PaymentWebhookEvent{}, payments: map[string]*domain.Payment{}, refunds: map[string]*domain.Refund{}}
}

func (f *fakePaymentRepo) SaveWebhookEvent(_ context.Context, n domain.PaymentNotification) (*domain.PaymentWebhookEvent, error) {
	if f.saveErr != nil {
		return nil, f.saveErr
	}
	for _, e := range f.events {
		if e.Provider == n.Provider && e.Topic == n.Topic && e.ResourceID == n.ResourceID && e.Action == n.Action {
			e.ReceivedAt, e.ProcessedAt, e.Attempts, e.LastError = e.ReceivedAt.Add(time.Second), nil, 0, nil
			copied := *e
			return &copied, nil
		}
	}
	f.nextID++
	e := &domain.PaymentWebhookEvent{ID: f.nextID, Provider: n.Provider, Topic: n.Topic, ResourceID: n.ResourceID, Action: n.Action,
		ProviderUserID: n.ProviderUserID, RequestID: n.RequestID, ReceivedAt: checkoutNow}
	f.events[e.ID] = e
	copied := *e
	return &copied, nil
}

func (f *fakePaymentRepo) GetWebhookEvent(_ context.Context, id int64) (*domain.PaymentWebhookEvent, error) {
	e, ok := f.events[id]
	if !ok {
		return nil, errors.New("not found")
	}
	copied := *e
	return &copied, nil
}

func (f *fakePaymentRepo) FinishWebhookEvent(_ context.Context, id int64, receivedAt time.Time, processErr string, retry bool) error {
	e := f.events[id]
	if e == nil || !e.ReceivedAt.Equal(receivedAt) {
		return nil
	}
	e.Attempts++
	e.LastError = nil
	if processErr != "" {
		e.LastError = &processErr
	}
	if !retry {
		now := checkoutNow
		e.ProcessedAt = &now
	}
	return nil
}

func (f *fakePaymentRepo) PendingWebhookEvents(_ context.Context, before time.Time, maxAttempts, _ int) ([]domain.PaymentWebhookEvent, error) {
	var out []domain.PaymentWebhookEvent
	for _, e := range f.events {
		if e.ProcessedAt == nil && e.ReceivedAt.Before(before) && e.Attempts < maxAttempts {
			out = append(out, *e)
		}
	}
	return out, nil
}

func (f *fakePaymentRepo) UpsertPayment(_ context.Context, p domain.Payment) (*domain.Payment, error) {
	if existing, ok := f.payments[p.ProviderPaymentID]; ok {
		p.ID = existing.ID
	} else {
		p.ID = fmt.Sprintf("pay-%d", len(f.payments)+1)
	}
	f.payments[p.ProviderPaymentID] = &p
	copied := p
	return &copied, nil
}

// refunded imita paymentNotRefunded: un reembolso que no falló.
func (f *fakePaymentRepo) refundedExcept(paymentID, key string) bool {
	for _, r := range f.refunds {
		if r.PaymentID == paymentID && r.Status != domain.RefundStatusFailed && r.IdempotencyKey != key {
			return true
		}
	}
	return false
}

func (f *fakePaymentRepo) refunded(paymentID string) bool {
	for _, r := range f.refunds {
		if r.PaymentID == paymentID && r.Status != domain.RefundStatusFailed {
			return true
		}
	}
	return false
}

func (f *fakePaymentRepo) ListPayments(_ context.Context, transferID string) ([]domain.Payment, error) {
	var out []domain.Payment
	for _, p := range f.payments {
		if p.TransferID == transferID {
			out = append(out, *p)
		}
	}
	return out, nil
}

func (f *fakePaymentRepo) GetKeptPayment(_ context.Context, transferID string) (*domain.Payment, error) {
	var kept *domain.Payment
	for _, p := range f.payments {
		if p.TransferID != transferID || p.Status != "approved" || f.refundedExcept(p.ID, domain.TransferRefundIdempotencyKey(p.ProviderPaymentID)) {
			continue
		}
		if kept == nil || (p.ApprovedAt != nil && (kept.ApprovedAt == nil || p.ApprovedAt.Before(*kept.ApprovedAt))) {
			kept = p
		}
	}
	if kept == nil {
		return nil, domain.ErrPaymentNotFound
	}
	copied := *kept
	return &copied, nil
}

func (f *fakePaymentRepo) HasEarlierApprovedPayment(_ context.Context, transferID, providerPaymentID, buyerID string, approvedAt *time.Time) (bool, error) {
	for _, p := range f.payments {
		if p.TransferID != transferID || p.ProviderPaymentID == providerPaymentID || p.Status != "approved" || f.refunded(p.ID) ||
			(p.BuyerID != "" && p.BuyerID != buyerID) {
			continue
		}
		if approvedAt == nil || (p.ApprovedAt != nil && (p.ApprovedAt.Before(*approvedAt) ||
			(p.ApprovedAt.Equal(*approvedAt) && p.ProviderPaymentID < providerPaymentID))) {
			return true, nil
		}
	}
	return false, nil
}

func (f *fakePaymentRepo) CreateRefund(_ context.Context, r domain.Refund) (*domain.Refund, error) {
	if existing, ok := f.refunds[r.IdempotencyKey]; ok {
		copied := *existing
		return &copied, nil
	}
	r.ID, r.Status = fmt.Sprintf("ref-%d", len(f.refunds)+1), domain.RefundStatusPending
	f.refunds[r.IdempotencyKey] = &r
	copied := r
	return &copied, nil
}

func (f *fakePaymentRepo) FinishRefund(_ context.Context, id string, providerRefundID *string, status string, errText *string) error {
	for _, r := range f.refunds {
		if r.ID == id {
			if providerRefundID != nil {
				r.ProviderRefundID = providerRefundID
			}
			r.Status, r.Error = status, errText
		}
	}
	return nil
}

type fakeSellerAccounts struct{ accounts []domain.PaymentAccount }

func (f *fakeSellerAccounts) GetByUser(_ context.Context, userID, _ string) (*domain.PaymentAccount, error) {
	for _, a := range f.accounts {
		if a.UserID == userID {
			copied := a
			return &copied, nil
		}
	}
	return nil, domain.ErrPaymentAccountNotFound
}

func (f *fakeSellerAccounts) GetByProviderUserID(_ context.Context, _, providerUserID string) (*domain.PaymentAccount, error) {
	for _, a := range f.accounts {
		if a.ProviderUserID == providerUserID {
			copied := a
			return &copied, nil
		}
	}
	return nil, domain.ErrPaymentAccountNotFound
}

// El proveedor falso de checkout también responde pagos y reembolsos.
var (
	webhookPayments    = map[*checkoutProvider]*ports.ProviderPayment{}
	webhookPaymentErrs = map[*checkoutProvider]error{}
	webhookRefunds     = map[*checkoutProvider][]string{}
	webhookRefundErrs  = map[*checkoutProvider]error{}
	webhookSearch      = map[*checkoutProvider]map[string][]ports.ProviderPaymentSummary{}
	webhookSearchErrs  = map[*checkoutProvider]error{}
)

func (p *checkoutProvider) SearchPayments(_ context.Context, token, externalReference string) ([]ports.ProviderPaymentSummary, error) {
	if token != "seller-token" {
		return nil, fmt.Errorf("token inesperado %q", token)
	}
	if err := webhookSearchErrs[p]; err != nil {
		return nil, err
	}
	return webhookSearch[p][externalReference], nil
}

func (p *checkoutProvider) GetPayment(_ context.Context, token, id string) (*ports.ProviderPayment, error) {
	if token != "seller-token" {
		return nil, fmt.Errorf("token inesperado %q", token)
	}
	if err := webhookPaymentErrs[p]; err != nil {
		return nil, err
	}
	payment := webhookPayments[p]
	if payment == nil || payment.ID != id {
		return nil, &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderNotFound, Op: "get_payment"}
	}
	copied := *payment
	return &copied, nil
}

func (p *checkoutProvider) Refund(_ context.Context, token, paymentID string, amount float64, key string) (*ports.ProviderRefund, error) {
	webhookRefunds[p] = append(webhookRefunds[p], paymentID+"|"+key+"|"+fmt.Sprint(amount)+"|"+token)
	if err := webhookRefundErrs[p]; err != nil {
		return nil, err
	}
	return &ports.ProviderRefund{ID: "mp-ref-1", Status: "approved"}, nil
}

type webhookFixture struct {
	*checkoutFixture
	payments *fakePaymentRepo
	queued   []int64
}

func newWebhookFixture(t *testing.T, transfers ...*domain.Transfer) *webhookFixture {
	f := &webhookFixture{checkoutFixture: newCheckoutFixture(transfers...), payments: newFakePaymentRepo()}
	f.config.Payments = f.payments
	f.config.Accounts = &fakeSellerAccounts{accounts: []domain.PaymentAccount{{ID: "acct-1", UserID: "seller", ProviderUserID: "555"}}}
	t.Cleanup(func() {
		delete(webhookPayments, f.provider)
		delete(webhookPaymentErrs, f.provider)
		delete(webhookRefunds, f.provider)
		delete(webhookRefundErrs, f.provider)
		delete(webhookSearch, f.provider)
		delete(webhookSearchErrs, f.provider)
	})
	return f
}

func (f *webhookFixture) service() *transferService {
	s := f.checkoutFixture.service()
	s.payments.enqueue = func(id int64) { f.queued = append(f.queued, id) }
	return s
}

func (f *webhookFixture) pay(status, buyer string) *ports.ProviderPayment {
	payment := &ports.ProviderPayment{ID: "987", Status: status, ExternalReference: "t1", Amount: 1380, Currency: "UYU",
		CollectorID: "555", ProviderFee: 100.88, MarketplaceFee: 79.12, Raw: json.RawMessage(`{"id":987}`), ApprovedAt: &checkoutNow}
	if buyer != "" {
		payment.Metadata = map[string]string{domain.PaymentMetadataBuyerID: buyer}
	}
	webhookPayments[f.provider] = payment
	return payment
}

// notify guarda una notificación de ese pago y la procesa como lo haría la cola.
func (f *webhookFixture) notify(t *testing.T, s *transferService) error {
	t.Helper()
	n := domain.PaymentNotification{Provider: domain.PaymentProviderMercadoPago, Topic: "payment", ResourceID: "987",
		Action: "payment.updated", ProviderUserID: "555"}
	if err := s.ReceivePaymentNotification(context.Background(), n); err != nil {
		t.Fatalf("ReceivePaymentNotification: %v", err)
	}
	return s.ProcessPaymentEvent(context.Background(), f.queued[len(f.queued)-1])
}

func (f *webhookFixture) event() *domain.PaymentWebhookEvent {
	for _, e := range f.payments.events {
		return e
	}
	return nil
}

func TestReceivePaymentNotificationSavesOnlyPayments(t *testing.T) {
	f := newWebhookFixture(t)
	s := f.service()
	if err := s.ReceivePaymentNotification(context.Background(), domain.PaymentNotification{Provider: "mercadopago", Topic: "merchant_order", ResourceID: "1"}); err != nil {
		t.Fatal(err)
	}
	if len(f.payments.events) != 0 || len(f.queued) != 0 {
		t.Fatal("merchant_order no se guarda")
	}
	n := domain.PaymentNotification{Provider: "mercadopago", Topic: "payment", ResourceID: "987", Action: "payment.updated", ProviderUserID: "555"}
	for i := 0; i < 2; i++ {
		if err := s.ReceivePaymentNotification(context.Background(), n); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.payments.events) != 1 || len(f.queued) != 2 || f.queued[0] != f.queued[1] {
		t.Fatalf("la misma notificación es una sola fila: eventos=%d cola=%v", len(f.payments.events), f.queued)
	}
	f.payments.saveErr = errors.New("db down")
	if err := s.ReceivePaymentNotification(context.Background(), n); err == nil {
		t.Fatal("si no se puede guardar, el webhook tiene que responder error")
	}
}

func TestApprovedPaymentMarksTransferPaid(t *testing.T) {
	f := newWebhookFixture(t, reservedFor("buyer", checkoutNow.Add(5*time.Minute)))
	f.pay("approved", "buyer")
	s := f.service()
	if err := f.notify(t, s); err != nil {
		t.Fatalf("ProcessPaymentEvent: %v", err)
	}
	got := f.repo.transfers["t1"]
	wantDue := checkoutNow.Add(domain.DefaultTransferDeliveryWindow)
	if got.Status != domain.TransferStatusPaid || got.DeliveryDueAt == nil || !got.DeliveryDueAt.Equal(wantDue) || got.ReservedUntil != nil {
		t.Fatalf("transferencia: %+v", got)
	}
	payment := f.payments.payments["987"]
	if payment == nil || payment.TransferID != "t1" || payment.Status != "approved" || *payment.SellerAccountID != "acct-1" ||
		payment.ProviderUserID != "555" || *payment.ProviderFee != 100.88 || *payment.MarketplaceFee != 79.12 {
		t.Fatalf("pago guardado: %+v", payment)
	}
	if e := f.event(); e.ProcessedAt == nil || e.LastError != nil {
		t.Fatalf("notificación: %+v", e)
	}
	if len(f.messages.messages) != 1 || f.messages.messages[0].Content != "PAID" {
		t.Fatalf("mensaje de sistema: %+v", f.messages.messages)
	}
	notified := map[string]bool{}
	for _, n := range f.pub.published {
		notified[n.UserID+":"+n.Type] = true
	}
	if !notified["seller:transfer.paid"] || !notified["buyer:transfer.paid"] {
		t.Fatalf("avisos: %+v", f.pub.published)
	}

	// La misma notificación otra vez no hace nada.
	if err := f.notify(t, s); err != nil {
		t.Fatalf("repetida: %v", err)
	}
	if len(f.messages.messages) != 1 || len(webhookRefunds[f.provider]) != 0 {
		t.Fatal("repetir la notificación no repite nada")
	}
}

func TestLatePaymentIsRefundedFromTheSellerAccount(t *testing.T) {
	f := newWebhookFixture(t, reservedFor("other", checkoutNow.Add(5*time.Minute)))
	f.pay("approved", "buyer")
	s := f.service()
	if err := f.notify(t, s); err != nil {
		t.Fatalf("ProcessPaymentEvent: %v", err)
	}
	if f.repo.transfers["t1"].Status != domain.TransferStatusReserved || *f.repo.transfers["t1"].BuyerID != "other" {
		t.Fatal("la reserva de otro no se toca")
	}
	key := domain.RefundIdempotencyKey(domain.RefundReasonLatePayment, "987")
	if calls := webhookRefunds[f.provider]; len(calls) != 1 || calls[0] != "987|"+key+"|0|seller-token" {
		t.Fatalf("reembolso total con el token del vendedor: %v", calls)
	}
	refund := f.payments.refunds[key]
	if refund == nil || refund.Status != domain.RefundStatusApproved || *refund.ProviderRefundID != "mp-ref-1" || refund.Amount != 1380 {
		t.Fatalf("reembolso guardado: %+v", refund)
	}
	if len(f.pub.published) != 1 || f.pub.published[0].UserID != "buyer" || f.pub.published[0].Type != "transfer.refunded" {
		t.Fatalf("aviso a quien pagó tarde: %+v", f.pub.published)
	}

	// Otra notificación del mismo pago aprobado no lo devuelve dos veces.
	if err := f.notify(t, s); err != nil {
		t.Fatal(err)
	}
	if len(webhookRefunds[f.provider]) != 1 {
		t.Fatalf("reembolsos: %v", webhookRefunds[f.provider])
	}
}

func TestDuplicatePaymentIsRefunded(t *testing.T) {
	earlier, later := checkoutNow.Add(-time.Minute), checkoutNow.Add(time.Minute)
	for name, tc := range map[string]struct {
		otherApprovedAt time.Time
		refunded        bool
	}{
		"el otro se aprobó antes: este es el repetido": {earlier, true},
		"el otro se aprobó después: este se queda":     {later, false},
	} {
		t.Run(name, func(t *testing.T) {
			paid := reservedFor("buyer", checkoutNow)
			paid.Status = domain.TransferStatusPaid
			f := newWebhookFixture(t, paid)
			approvedAt := tc.otherApprovedAt
			f.payments.payments["111"] = &domain.Payment{ID: "pay-0", TransferID: "t1", ProviderPaymentID: "111", Status: "approved", ApprovedAt: &approvedAt}
			f.pay("approved", "buyer")
			if err := f.notify(t, f.service()); err != nil {
				t.Fatal(err)
			}
			refund := f.payments.refunds[domain.RefundIdempotencyKey(domain.RefundReasonDuplicatePayment, "987")]
			if (refund != nil) != tc.refunded || len(webhookRefunds[f.provider]) != map[bool]int{true: 1, false: 0}[tc.refunded] {
				t.Fatalf("reembolsos: %+v", f.payments.refunds)
			}
			if f.repo.transfers["t1"].Status != domain.TransferStatusPaid {
				t.Fatal("la transferencia sigue paga")
			}
		})
	}
}

func TestCashPaymentPendingThenRejected(t *testing.T) {
	f := newWebhookFixture(t, reservedFor("buyer", checkoutNow.Add(5*time.Minute)))
	s := f.service()
	f.pay("pending", "buyer")
	if err := f.notify(t, s); err != nil {
		t.Fatal(err)
	}
	if got := f.repo.transfers["t1"]; got.Status != domain.TransferStatusPaymentPending || got.ReservedUntil != nil {
		t.Fatalf("pendiente: %+v", got)
	}
	f.pay("rejected", "buyer")
	if err := f.notify(t, s); err != nil {
		t.Fatal(err)
	}
	if got := f.repo.transfers["t1"]; got.Status != domain.TransferStatusAvailable || got.BuyerID != nil {
		t.Fatalf("vuelve a la venta: %+v", got)
	}
}

func TestRejectedCardKeepsTheReservation(t *testing.T) {
	f := newWebhookFixture(t, reservedFor("buyer", checkoutNow.Add(5*time.Minute)))
	f.pay("rejected", "buyer")
	if err := f.notify(t, f.service()); err != nil {
		t.Fatal(err)
	}
	if f.repo.transfers["t1"].Status != domain.TransferStatusReserved || f.payments.payments["987"].Status != "rejected" {
		t.Fatal("puede reintentar con otra tarjeta mientras dura la reserva")
	}
}

func TestRefundedAndChargedBackPayments(t *testing.T) {
	for status, want := range map[string]domain.TransferStatus{
		"refunded":     domain.TransferStatusRefunded,
		"charged_back": domain.TransferStatusChargeback,
	} {
		t.Run(status, func(t *testing.T) {
			paid := reservedFor("buyer", checkoutNow)
			paid.Status = domain.TransferStatusTicketSent
			f := newWebhookFixture(t, paid)
			f.pay(status, "buyer")
			if err := f.notify(t, f.service()); err != nil {
				t.Fatal(err)
			}
			if got := f.repo.transfers["t1"].Status; got != want {
				t.Fatalf("estado = %s, se esperaba %s", got, want)
			}
		})
	}
}

func TestPaymentThatDoesNotMatchIsNotApplied(t *testing.T) {
	cases := map[string]func(*ports.ProviderPayment){
		"otro monto":      func(p *ports.ProviderPayment) { p.Amount = 1200 },
		"otra moneda":     func(p *ports.ProviderPayment) { p.Currency = "USD" },
		"otra cuenta":     func(p *ports.ProviderPayment) { p.CollectorID = "999" },
		"otra referencia": func(p *ports.ProviderPayment) { p.ExternalReference = "t-desconocida" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := newWebhookFixture(t, reservedFor("buyer", checkoutNow.Add(5*time.Minute)))
			mutate(f.pay("approved", "buyer"))
			err := f.notify(t, f.service())
			if !errors.Is(err, domain.ErrPaymentMismatch) {
				t.Fatalf("se esperaba ErrPaymentMismatch, vino %v", err)
			}
			if f.repo.transfers["t1"].Status != domain.TransferStatusReserved || len(f.payments.payments) != 0 {
				t.Fatal("no se toca la transferencia ni se guarda el pago")
			}
			if e := f.event(); e.ProcessedAt == nil || e.LastError == nil {
				t.Fatalf("queda cerrada con el error para revisarla: %+v", e)
			}
		})
	}
}

func TestPaymentOfAnotherSellersTransferIsNotApplied(t *testing.T) {
	transfer := reservedFor("buyer", checkoutNow.Add(5*time.Minute))
	transfer.SellerID = "someone-else"
	f := newWebhookFixture(t, transfer)
	f.pay("approved", "buyer")
	if err := f.notify(t, f.service()); !errors.Is(err, domain.ErrPaymentMismatch) {
		t.Fatalf("se esperaba ErrPaymentMismatch, vino %v", err)
	}
}

func TestPaymentProcessingErrors(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(*webhookFixture)
		retry   bool
		checkFn func(*testing.T, *webhookFixture)
	}{
		{"cuenta desconocida", func(f *webhookFixture) { f.config.Accounts = &fakeSellerAccounts{} }, false, nil},
		{"Mercado Pago caído", func(f *webhookFixture) {
			webhookPaymentErrs[f.provider] = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: "get_payment"}
		}, true, nil},
		{"token rechazado", func(f *webhookFixture) {
			webhookPaymentErrs[f.provider] = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnauthorized, Op: "get_payment"}
		}, true, func(t *testing.T, f *webhookFixture) {
			if len(f.sellers.rejected) != 1 {
				t.Fatal("la cuenta queda para volver a conectar")
			}
		}},
		{"cuenta para volver a conectar", func(f *webhookFixture) { f.sellers.err = domain.ErrPaymentAccountReconnect }, true, nil},
		{"pago que no existe", func(f *webhookFixture) { webhookPayments[f.provider].ID = "otro" }, false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newWebhookFixture(t, reservedFor("buyer", checkoutNow.Add(5*time.Minute)))
			f.pay("approved", "buyer")
			tc.setup(f)
			err := f.notify(t, f.service())
			var retry *errPaymentRetry
			if err == nil || errors.As(err, &retry) != tc.retry {
				t.Fatalf("error = %v, reintentable = %v", err, tc.retry)
			}
			e := f.event()
			if (e.ProcessedAt == nil) != tc.retry || e.Attempts != 1 || e.LastError == nil {
				t.Fatalf("notificación: %+v", e)
			}
			if tc.retry && retry.attempts != 1 {
				t.Fatalf("intentos = %d", retry.attempts)
			}
			if f.repo.transfers["t1"].Status != domain.TransferStatusReserved {
				t.Fatal("la transferencia no cambia")
			}
			if tc.checkFn != nil {
				tc.checkFn(t, f)
			}
		})
	}
}

func TestNotificationWithoutUserIDIsClosed(t *testing.T) {
	f := newWebhookFixture(t, reservedFor("buyer", checkoutNow.Add(5*time.Minute)))
	s := f.service()
	if err := s.ReceivePaymentNotification(context.Background(), domain.PaymentNotification{Provider: "mercadopago", Topic: "payment", ResourceID: "987"}); err != nil {
		t.Fatal(err)
	}
	if err := s.ProcessPaymentEvent(context.Background(), f.queued[0]); err == nil || !strings.Contains(err.Error(), "user_id") {
		t.Fatalf("error = %v", err)
	}
	if e := f.event(); e.ProcessedAt == nil {
		t.Fatal("no se puede procesar nunca: queda cerrada con el error")
	}
}

func TestLateRefundFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		retry  bool
		status string
	}{
		"Mercado Pago caído": {&ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: "refund"}, true, domain.RefundStatusPending},
		"rechazado":          {&ports.PaymentProviderError{Kind: ports.ErrPaymentProviderRejected, Op: "refund"}, false, domain.RefundStatusFailed},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWebhookFixture(t, reservedFor("other", checkoutNow.Add(5*time.Minute)))
			f.pay("approved", "buyer")
			webhookRefundErrs[f.provider] = tc.err
			err := f.notify(t, f.service())
			var retry *errPaymentRetry
			if err == nil || errors.As(err, &retry) != tc.retry {
				t.Fatalf("error = %v", err)
			}
			refund := f.payments.refunds[domain.RefundIdempotencyKey(domain.RefundReasonLatePayment, "987")]
			if refund == nil || refund.Status != tc.status || refund.Error == nil {
				t.Fatalf("reembolso: %+v", refund)
			}
			if len(f.pub.published) != 0 {
				t.Fatal("no se avisa un reembolso que no salió")
			}
		})
	}
}

func TestPaymentAppliedAfterStateChangedIsRetried(t *testing.T) {
	f := newWebhookFixture(t, reservedFor("buyer", checkoutNow.Add(5*time.Minute)))
	f.pay("approved", "buyer")
	s := f.service()
	// Entre la lectura y el UPDATE la reserva se liberó: el UPDATE no cambia nada.
	s.transferRepo = &releasingTransferRepo{fakeTransferRepo: f.repo}
	err := f.notify(t, s)
	var retry *errPaymentRetry
	if !errors.As(err, &retry) {
		t.Fatalf("se reintenta con el estado nuevo: %v", err)
	}
	// El reintento ve la entrada liberada: el pago llegó tarde y se devuelve.
	s.transferRepo = f.repo
	if err := s.ProcessPaymentEvent(context.Background(), f.queued[0]); err != nil {
		t.Fatal(err)
	}
	if len(webhookRefunds[f.provider]) != 1 {
		t.Fatalf("reembolsos: %v", webhookRefunds[f.provider])
	}
}

type releasingTransferRepo struct{ *fakeTransferRepo }

func (r *releasingTransferRepo) MarkPaid(ctx context.Context, id, buyerID string, due time.Time) (bool, error) {
	t := r.transfers[id]
	t.Status, t.BuyerID = domain.TransferStatusAvailable, nil
	return r.fakeTransferRepo.MarkPaid(ctx, id, buyerID, due)
}

func TestRetryPaymentEventsQueuesPendingOnes(t *testing.T) {
	f := newWebhookFixture(t)
	f.payments.events[1] = &domain.PaymentWebhookEvent{ID: 1, ReceivedAt: checkoutNow.Add(-time.Hour)}
	f.payments.events[2] = &domain.PaymentWebhookEvent{ID: 2, ReceivedAt: checkoutNow.Add(-time.Hour), ProcessedAt: &checkoutNow}
	f.payments.events[3] = &domain.PaymentWebhookEvent{ID: 3, ReceivedAt: checkoutNow}
	f.payments.events[4] = &domain.PaymentWebhookEvent{ID: 4, ReceivedAt: checkoutNow.Add(-time.Hour), Attempts: paymentMaxAttempts}
	n, err := f.service().RetryPaymentEvents(context.Background())
	if err != nil || n != 1 || len(f.queued) != 1 || f.queued[0] != 1 {
		t.Fatalf("n=%d err=%v cola=%v", n, err, f.queued)
	}
}
