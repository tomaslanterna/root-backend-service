package services

import (
	"context"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

func publishedTypes(pub *fakeTransferPublisher) map[string]int {
	got := map[string]int{}
	for _, n := range pub.published {
		got[n.UserID+":"+n.Type]++
	}
	return got
}

func TestReleaseExpiredReservations(t *testing.T) {
	expired := reservedFor("buyer", checkoutNow.Add(-5*time.Minute))
	recent := reservedFor("buyer2", checkoutNow.Add(-time.Minute)) // dentro del margen: puede estar por confirmarse
	recent.ID = "t2"
	f := newWebhookFixture(t, expired, recent)
	n, err := f.service().ReleaseExpiredReservations(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("liberadas %d, %v", n, err)
	}
	if got := f.repo.transfers["t1"]; got.Status != domain.TransferStatusAvailable || got.BuyerID != nil || got.ReservedUntil != nil {
		t.Fatalf("t1: %+v", got)
	}
	if f.repo.transfers["t2"].Status != domain.TransferStatusReserved {
		t.Fatal("una reserva recién vencida espera el margen")
	}
	if got := publishedTypes(f.pub); got["seller:transfer.released"] != 1 || len(f.pub.published) != 1 {
		t.Fatalf("avisos: %+v", f.pub.published)
	}
}

func TestRefundOverdueDeliveries(t *testing.T) {
	overdue := paidTransfer(domain.TransferStatusPaid, "")
	past := checkoutNow.Add(-time.Minute)
	overdue.DeliveryDueAt = &past
	onTime := paidTransfer(domain.TransferStatusPaid, "")
	onTime.ID = "t2"
	future := checkoutNow.Add(time.Hour)
	onTime.DeliveryDueAt = &future
	f := newDeliveryFixture(t, overdue, onTime)
	f.keepPayment("987", checkoutNow.Add(-24*time.Hour))
	s := f.service()

	n, err := s.RefundOverdueDeliveries(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("devueltas %d, %v", n, err)
	}
	if f.repo.transfers["t1"].Status != domain.TransferStatusRefunded || f.repo.transfers["t2"].Status != domain.TransferStatusPaid {
		t.Fatalf("estados: %s %s", f.repo.transfers["t1"].Status, f.repo.transfers["t2"].Status)
	}
	refund := f.payments.refunds[domain.TransferRefundIdempotencyKey("987")]
	if refund == nil || refund.Reason != domain.RefundReasonNotDelivered || refund.RequestedBy != nil {
		t.Fatalf("reembolso: %+v", refund)
	}
	// La próxima vuelta no hace nada.
	if n, err := s.RefundOverdueDeliveries(context.Background()); err != nil || n != 0 || len(webhookRefunds[f.provider]) != 1 {
		t.Fatalf("segunda vuelta: %d %v %v", n, err, webhookRefunds[f.provider])
	}
}

func TestRefundOverdueDeliveriesKeepsGoingAfterAFailure(t *testing.T) {
	withoutPayment := paidTransfer(domain.TransferStatusPaid, "")
	past := checkoutNow.Add(-time.Minute)
	withoutPayment.DeliveryDueAt = &past
	f := newDeliveryFixture(t, withoutPayment)
	n, err := f.service().RefundOverdueDeliveries(context.Background())
	if err != nil || n != 0 || f.repo.transfers["t1"].Status != domain.TransferStatusPaid {
		t.Fatalf("sin pago guardado queda para revisar: %d %v %s", n, err, f.repo.transfers["t1"].Status)
	}
}

func TestCompleteDueTransfers(t *testing.T) {
	due := paidTransfer(domain.TransferStatusTicketSent, "")
	past := checkoutNow.Add(-time.Minute)
	due.AutoCompleteAt = &past
	disputed := paidTransfer(domain.TransferStatusDisputed, "")
	disputed.ID = "t2"
	disputed.AutoCompleteAt = &past
	f := newDeliveryFixture(t, due, disputed)
	n, err := f.service().CompleteDueTransfers(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("completadas %d, %v", n, err)
	}
	if f.repo.transfers["t1"].Status != domain.TransferStatusCompleted || f.repo.transfers["t2"].Status != domain.TransferStatusDisputed {
		t.Fatalf("estados: %s %s", f.repo.transfers["t1"].Status, f.repo.transfers["t2"].Status)
	}
	if got := publishedTypes(f.pub); got["seller:transfer.completed"] != 1 {
		t.Fatalf("avisos: %+v", f.pub.published)
	}
}

func TestReconcilePaymentsQueuesMissingAndChanged(t *testing.T) {
	f := newDeliveryFixture(t, paidTransfer(domain.TransferStatusPaid, ""))
	f.keepPayment("987", checkoutNow) // guardado como approved
	webhookSearch[f.provider] = map[string][]ports.ProviderPaymentSummary{"t1": {
		{ID: "987", Status: "refunded", ExternalReference: "t1"}, // cambió
		{ID: "988", Status: "approved", ExternalReference: "t1"}, // nunca llegó el webhook
	}}
	s := f.service()
	n, err := s.ReconcilePayments(context.Background())
	if err != nil || n != 2 {
		t.Fatalf("diferencias %d, %v", n, err)
	}
	if len(f.queued) != 2 {
		t.Fatalf("se mandan a procesar: %v", f.queued)
	}
	for _, e := range f.payments.events {
		if e.ProviderUserID != "555" || e.Topic != "payment" {
			t.Fatalf("evento: %+v", e)
		}
	}
}

func TestReconcilePaymentsWithoutDifferences(t *testing.T) {
	f := newDeliveryFixture(t, paidTransfer(domain.TransferStatusPaid, ""))
	f.keepPayment("987", checkoutNow)
	webhookSearch[f.provider] = map[string][]ports.ProviderPaymentSummary{"t1": {{ID: "987", Status: "approved", ExternalReference: "t1"}}}
	n, err := f.service().ReconcilePayments(context.Background())
	if err != nil || n != 0 || len(f.queued) != 0 {
		t.Fatalf("%d %v %v", n, err, f.queued)
	}
}

func TestReconcilePaymentsReportsPaymentsMercadoPagoDoesNotList(t *testing.T) {
	f := newDeliveryFixture(t, paidTransfer(domain.TransferStatusPaid, ""))
	f.keepPayment("987", checkoutNow)
	n, err := f.service().ReconcilePayments(context.Background())
	if err != nil || n != 1 || len(f.queued) != 0 {
		t.Fatalf("%d %v %v", n, err, f.queued)
	}
}

func TestReconcilePaymentsSkipsSellersWithoutAccount(t *testing.T) {
	f := newDeliveryFixture(t, paidTransfer(domain.TransferStatusPaid, ""))
	f.sellers.err = domain.ErrPaymentAccountReconnect
	webhookSearch[f.provider] = map[string][]ports.ProviderPaymentSummary{"t1": {{ID: "988", Status: "approved", ExternalReference: "t1"}}}
	if n, err := f.service().ReconcilePayments(context.Background()); err != nil || n != 0 {
		t.Fatalf("%d %v", n, err)
	}
}
