package domain

import (
	"errors"
	"testing"
	"time"
)

func TestTransferDeliveryDue(t *testing.T) {
	paid := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { v := paid.Add(d); return &v }
	cases := []struct {
		name  string
		event *time.Time
		want  time.Time
	}{
		{"sin evento: 24 h", nil, paid.Add(24 * time.Hour)},
		{"evento lejos: 24 h", at(72 * time.Hour), paid.Add(24 * time.Hour)},
		{"evento mañana: 6 h antes", at(20 * time.Hour), paid.Add(14 * time.Hour)},
		{"evento en 3 h: al menos 1 h", at(3 * time.Hour), paid.Add(time.Hour)},
	}
	for _, tc := range cases {
		if got := TransferDeliveryDue(paid, tc.event); !got.Equal(tc.want) {
			t.Fatalf("%s: %v, se esperaba %v", tc.name, got, tc.want)
		}
	}
}

func paymentFactsFor(status string) PaymentFacts {
	return PaymentFacts{Status: status, ExternalReference: "t1", Amount: 1380, Currency: "UYU", CollectorID: "555",
		SellerProviderUserID: "555", BuyerID: "buyer"}
}

func TestCheckPaymentMatches(t *testing.T) {
	transfer := payableTransfer(TransferStatusReserved)
	if err := CheckPaymentMatches(transfer, paymentFactsFor("approved")); err != nil {
		t.Fatalf("pago correcto: %v", err)
	}
	noCollector := paymentFactsFor("approved")
	noCollector.CollectorID = ""
	if err := CheckPaymentMatches(transfer, noCollector); err != nil {
		t.Fatalf("sin collector en la respuesta: %v", err)
	}
	legacy := payableTransfer(TransferStatusReserved)
	legacy.ServiceFee = nil
	cases := map[string]func(*PaymentFacts, **Transfer){
		"otra referencia":      func(p *PaymentFacts, _ **Transfer) { p.ExternalReference = "t2" },
		"otra cuenta":          func(p *PaymentFacts, _ **Transfer) { p.CollectorID = "999" },
		"otra moneda":          func(p *PaymentFacts, _ **Transfer) { p.Currency = "USD" },
		"otro monto":           func(p *PaymentFacts, _ **Transfer) { p.Amount = 1200 },
		"sin transferencia":    func(_ *PaymentFacts, t **Transfer) { *t = nil },
		"sin montos del split": func(_ *PaymentFacts, t **Transfer) { *t = legacy },
	}
	for name, mutate := range cases {
		facts, target := paymentFactsFor("approved"), transfer
		mutate(&facts, &target)
		if err := CheckPaymentMatches(target, facts); !errors.Is(err, ErrPaymentMismatch) {
			t.Fatalf("%s: se esperaba ErrPaymentMismatch, vino %v", name, err)
		}
	}
}

func TestDecidePaymentAction(t *testing.T) {
	later := time.Date(2026, 12, 18, 22, 15, 0, 0, time.UTC)
	mine := func(status TransferStatus) *Transfer { return withBuyer(payableTransfer(status), "buyer", &later) }
	other := func(status TransferStatus) *Transfer { return withBuyer(payableTransfer(status), "other", &later) }
	cases := []struct {
		name     string
		transfer *Transfer
		status   string
		mutate   func(*PaymentFacts)
		want     PaymentAction
	}{
		{"aprobado, reservada para mí", mine(TransferStatusReserved), "approved", nil, PaymentActionMarkPaid},
		{"aprobado, efectivo pendiente mío", mine(TransferStatusPaymentPending), "approved", nil, PaymentActionMarkPaid},
		{"aprobado otra vez (ya paga)", mine(TransferStatusPaid), "approved", nil, PaymentActionNone},
		{"aprobado, ya entregada", mine(TransferStatusTicketSent), "approved", nil, PaymentActionNone},
		{"aprobado dos veces", mine(TransferStatusPaid), "approved", func(p *PaymentFacts) { p.EarlierApprovedPayment = true }, PaymentActionRefundDuplicate},
		{"aprobado, reservada para otro", other(TransferStatusReserved), "approved", nil, PaymentActionRefundLate},
		{"aprobado, pagada por otro", other(TransferStatusPaid), "approved", nil, PaymentActionRefundLate},
		{"aprobado, liberada", payableTransfer(TransferStatusAvailable), "approved", nil, PaymentActionRefundLate},
		{"aprobado, cancelada", mine(TransferStatusCancelled), "approved", nil, PaymentActionRefundLate},
		{"aprobado sin metadata: el comprador de la reserva", mine(TransferStatusReserved), "approved", func(p *PaymentFacts) { p.BuyerID = "" }, PaymentActionMarkPaid},
		{"pendiente, reservada para mí", mine(TransferStatusReserved), "pending", nil, PaymentActionMarkPending},
		{"en proceso, reservada para mí", mine(TransferStatusReserved), "in_process", nil, PaymentActionMarkPending},
		{"pendiente, ya pendiente", mine(TransferStatusPaymentPending), "pending", nil, PaymentActionNone},
		{"pendiente, de otro", other(TransferStatusReserved), "pending", nil, PaymentActionNone},
		{"rechazado, efectivo pendiente", mine(TransferStatusPaymentPending), "rejected", nil, PaymentActionRelease},
		{"cancelado, efectivo pendiente", mine(TransferStatusPaymentPending), "cancelled", nil, PaymentActionRelease},
		{"rechazado con reserva: puede reintentar", mine(TransferStatusReserved), "rejected", nil, PaymentActionNone},
		{"devuelto, paga", mine(TransferStatusPaid), "refunded", nil, PaymentActionMarkRefunded},
		{"devuelto, en disputa", mine(TransferStatusDisputed), "refunded", nil, PaymentActionMarkRefunded},
		{"devuelto, ya devuelta", mine(TransferStatusRefunded), "refunded", nil, PaymentActionNone},
		{"devuelto el pago doble", mine(TransferStatusPaid), "refunded", func(p *PaymentFacts) { p.EarlierApprovedPayment = true }, PaymentActionNone},
		{"devuelto el que llegó tarde", other(TransferStatusPaid), "refunded", nil, PaymentActionNone},
		{"contracargo, completada", mine(TransferStatusCompleted), "charged_back", nil, PaymentActionMarkChargeback},
		{"contracargo, ya devuelta", mine(TransferStatusRefunded), "charged_back", nil, PaymentActionMarkChargeback},
		{"contracargo de otro", other(TransferStatusPaid), "charged_back", nil, PaymentActionNone},
		{"en mediación", mine(TransferStatusPaid), "in_mediation", nil, PaymentActionNone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts := paymentFactsFor(tc.status)
			if tc.mutate != nil {
				tc.mutate(&facts)
			}
			if got := DecidePaymentAction(tc.transfer, facts); got != tc.want {
				t.Fatalf("DecidePaymentAction = %q, se esperaba %q", got, tc.want)
			}
		})
	}
}

func TestRefundIdempotencyKey(t *testing.T) {
	if RefundIdempotencyKey(RefundReasonLatePayment, "123") == RefundIdempotencyKey(RefundReasonDuplicatePayment, "123") {
		t.Fatal("motivos distintos, claves distintas")
	}
	if RefundIdempotencyKey(RefundReasonLatePayment, "123") != RefundIdempotencyKey(RefundReasonLatePayment, "123") {
		t.Fatal("el mismo reembolso, la misma clave")
	}
}
