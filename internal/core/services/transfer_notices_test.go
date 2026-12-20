package services

import (
	"context"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
)

func TestNoticeEventAndDeadline(t *testing.T) {
	if got := noticeEvent(""); got != "" {
		t.Fatalf("sin nombre: %q", got)
	}
	if got := noticeEvent("  Fiesta  "); got != " para «Fiesta»" {
		t.Fatalf("%q", got)
	}
	if got := noticeEvent(strings.Repeat("á", 80)); !strings.HasSuffix(got, "…»") || len([]rune(got)) > 70 {
		t.Fatalf("largo: %q", got)
	}
	// 19/12/2026 00:30 UTC = viernes 18/12 21:30 en Montevideo.
	if got := noticeDeadline(time.Date(2026, 12, 19, 0, 30, 0, 0, time.UTC)); got != "las 21:30 del viernes 18/12" {
		t.Fatalf("%q", got)
	}
}

func TestNoticesHaveNoStatusCodes(t *testing.T) {
	due := time.Date(2026, 12, 19, 0, 30, 0, 0, time.UTC)
	notices := []transferNotice{
		noticeReserved("X"), noticeReleased("X", releaseExpired), noticeReleased("X", releaseBuyerLeft), noticeReleased("X", releaseCash),
		noticePaidSeller("X", due), noticePaidBuyer("X", due), noticeDeliverReminder("X", due),
		noticeTicketSent("X", true), noticeTicketSent("X", false), noticeCompleted("X", true), noticeCompleted("X", false),
		noticeChargeback("X"), noticeDisputed("X", due), noticeDisputeReply("X"),
		noticeDisputeReleasedSeller("X"), noticeDisputeReleasedBuyer("X"), noticeCancelled("X", true), noticeCancelled("X", false),
	}
	for _, reason := range []string{"", domain.RefundReasonNotDelivered, domain.RefundReasonDispute, domain.RefundReasonLatePayment,
		domain.RefundReasonDuplicatePayment, refundExternal} {
		notices = append(notices, noticeRefundedBuyer("X", reason), noticeRefundedSeller("X", reason))
	}
	for _, n := range notices {
		if n.Title == "" || n.Body == "" || !strings.Contains(n.Body, "«X»") {
			t.Errorf("aviso incompleto: %+v", n)
		}
		for _, code := range []string{"PAID", "TICKET_SENT", "DISPUTED", "REFUNDED", "COMPLETED", "CANCELLED"} {
			if strings.Contains(n.Title+n.Body, code) {
				t.Errorf("aviso con un estado interno: %+v", n)
			}
		}
	}
}

func TestPaidNoticesCarryEventAndDeadline(t *testing.T) {
	f := newWebhookFixture(t, reservedFor("buyer", checkoutNow.Add(10*time.Minute)))
	f.pay("approved", "buyer")
	if err := f.notify(t, f.service()); err != nil {
		t.Fatal(err)
	}
	var seller *domain.NotificationInput
	for i := range f.pub.published {
		if f.pub.published[i].UserID == "seller" && f.pub.published[i].Type == "transfer.paid" {
			seller = &f.pub.published[i]
		}
	}
	if seller == nil || !strings.Contains(seller.Body, "«Fiesta de fin de año»") || !strings.Contains(seller.Body, "antes de las ") {
		t.Fatalf("aviso al vendedor: %+v", seller)
	}
}

func TestRemindPendingDeliveries(t *testing.T) {
	soon := paidTransfer(domain.TransferStatusPaid, "")
	soonDue := checkoutNow.Add(2 * time.Hour)
	soon.DeliveryDueAt, soon.UpdatedAt = &soonDue, checkoutNow.Add(-5*time.Hour)
	justPaid := paidTransfer(domain.TransferStatusPaid, "")
	justPaid.ID = "t2"
	justPaid.DeliveryDueAt, justPaid.UpdatedAt = &soonDue, checkoutNow.Add(-10*time.Minute) // recibió el aviso del pago
	later := paidTransfer(domain.TransferStatusPaid, "")
	later.ID = "t3"
	laterDue := checkoutNow.Add(10 * time.Hour)
	later.DeliveryDueAt, later.UpdatedAt = &laterDue, checkoutNow.Add(-5*time.Hour)
	f := newDeliveryFixture(t, soon, justPaid, later)
	n, err := f.service().RemindPendingDeliveries(context.Background())
	if err != nil || n != 1 {
		t.Fatalf("recordatorios %d, %v", n, err)
	}
	if len(f.pub.published) != 1 || f.pub.published[0].Type != "transfer.deliver_reminder" || f.pub.published[0].UserID != "seller" ||
		f.pub.published[0].Data["transfer_id"] != "t1" || f.pub.published[0].DedupeKey != "transfer.deliver_reminder:t1:seller" {
		t.Fatalf("avisos: %+v", f.pub.published)
	}
}
