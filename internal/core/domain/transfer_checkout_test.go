package domain

import (
	"errors"
	"testing"
	"time"
)

func TestSplitTransferCheckout(t *testing.T) {
	cases := []struct {
		name                          string
		price, fee, percent           float64
		total, providerFee, marketFee float64
	}{
		// El ejemplo del análisis: entrada de 40, cargo del 15 % (6), Mercado Pago a 21 días (6,09 %).
		{"ejemplo del análisis", 40, 6, 6.09, 46, 2.81, 3.19},
		{"tarifa por defecto", 40, 6, DefaultTransferProviderFeePercent, 46, 3.37, 2.63},
		{"pesos", 1200, 180, DefaultTransferProviderFeePercent, 1380, 100.88, 79.12},
		{"sin comisión estimada", 1000, 150, 0, 1150, 0, 150},
		{"la comisión supera al cargo: root no cobra", 1000, 10, DefaultTransferProviderFeePercent, 1010, 73.84, 0},
		{"sin cargo", 1000, 0, DefaultTransferProviderFeePercent, 1000, 73.1, 0},
		{"comisión exacta no sube un centésimo", 100, 0, 2.8, 100, 2.8, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SplitTransferCheckout(tc.price, tc.fee, tc.percent)
			if got.Total != tc.total || got.ProviderFee != tc.providerFee || got.MarketplaceFee != tc.marketFee {
				t.Fatalf("SplitTransferCheckout(%v, %v, %v) = %+v", tc.price, tc.fee, tc.percent, got)
			}
			if got.MarketplaceFee >= got.Total {
				t.Fatalf("la comisión de root tiene que ser menor que el total: %+v", got)
			}
			// El vendedor recibe al menos su precio (salvo que la comisión supere al cargo).
			if got.MarketplaceFee > 0 && RoundMoney(got.Total-got.ProviderFee-got.MarketplaceFee) != RoundMoney(tc.price) {
				t.Fatalf("el vendedor no recibe su precio: %+v", got)
			}
		})
	}
}

func payableTransfer(status TransferStatus) *Transfer {
	currency, fee := TransferCurrencyUYU, 180.0
	return &Transfer{ID: "t1", EventID: "e1", SellerID: "seller", Status: status, PriceAgreed: 1200, Currency: &currency, ServiceFee: &fee}
}

func withBuyer(t *Transfer, buyer string, until *time.Time) *Transfer {
	t.BuyerID = &buyer
	t.ReservedUntil = until
	return t
}

func TestCheckReserve(t *testing.T) {
	now := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
	later, earlier := now.Add(10*time.Minute), now.Add(-time.Minute)
	legacy := payableTransfer(TransferStatusAvailable)
	legacy.Currency, legacy.ServiceFee = nil, nil

	cases := []struct {
		name     string
		transfer *Transfer
		buyer    string
		mine     bool
		code     string
	}{
		{"disponible", payableTransfer(TransferStatusAvailable), "buyer", false, ""},
		{"no existe", nil, "buyer", false, CheckoutErrNotFound},
		{"la propia", payableTransfer(TransferStatusAvailable), "seller", false, CheckoutErrOwnTransfer},
		{"ya reservada por mí", withBuyer(payableTransfer(TransferStatusReserved), "buyer", &later), "buyer", true, ""},
		{"reservada por otro", withBuyer(payableTransfer(TransferStatusReserved), "other", &later), "buyer", false, CheckoutErrNotAvailable},
		{"reserva de otro vencida", withBuyer(payableTransfer(TransferStatusReserved), "other", &earlier), "buyer", false, ""},
		{"mi reserva vencida", withBuyer(payableTransfer(TransferStatusReserved), "buyer", &earlier), "buyer", false, ""},
		{"pago en efectivo pendiente", withBuyer(payableTransfer(TransferStatusPaymentPending), "other", nil), "buyer", false, CheckoutErrNotAvailable},
		{"pagada", withBuyer(payableTransfer(TransferStatusPaid), "other", nil), "buyer", false, CheckoutErrNotAvailable},
		{"cancelada", payableTransfer(TransferStatusCancelled), "buyer", false, CheckoutErrNotAvailable},
		{"en negociación (flujo viejo)", withBuyer(payableTransfer(TransferStatusNegotiating), "other", nil), "buyer", false, CheckoutErrNotAvailable},
		{"publicada antes del split", legacy, "buyer", false, CheckoutErrNotPayable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mine, err := CheckReserve(tc.transfer, tc.buyer, now)
			if mine != tc.mine || CheckoutErrorCode(err) != tc.code || (tc.code == "") != (err == nil) {
				t.Fatalf("CheckReserve = (%v, %v), se esperaba (%v, %q)", mine, err, tc.mine, tc.code)
			}
		})
	}
}

func TestCheckReserveEvent(t *testing.T) {
	now := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
	if err := CheckReserveEvent(&Event{Date: now.Add(-2 * time.Hour)}, now); err != nil {
		t.Fatalf("evento futuro: %v", err)
	}
	if err := CheckReserveEvent(nil, now); err != nil {
		t.Fatalf("sin evento no se frena: %v", err)
	}
	if code := CheckoutErrorCode(CheckReserveEvent(&Event{Date: now.Add(-3 * time.Hour)}, now)); code != CheckoutErrEventStarted {
		t.Fatalf("evento que ya empezó: %q", code)
	}
}

func TestCheckPay(t *testing.T) {
	now := time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)
	later, earlier := now.Add(10*time.Minute), now.Add(-time.Second)
	legacy := withBuyer(payableTransfer(TransferStatusReserved), "buyer", &later)
	legacy.ServiceFee = nil

	cases := []struct {
		name     string
		transfer *Transfer
		buyer    string
		code     string
	}{
		{"reservada por mí", withBuyer(payableTransfer(TransferStatusReserved), "buyer", &later), "buyer", ""},
		{"no existe", nil, "buyer", CheckoutErrNotFound},
		{"reservada por otro", withBuyer(payableTransfer(TransferStatusReserved), "other", &later), "buyer", CheckoutErrNotBuyer},
		{"el vendedor no paga", withBuyer(payableTransfer(TransferStatusReserved), "buyer", &later), "seller", CheckoutErrNotBuyer},
		{"mi reserva venció", withBuyer(payableTransfer(TransferStatusReserved), "buyer", &earlier), "buyer", CheckoutErrReservationExpired},
		{"reserva sin vencimiento", withBuyer(payableTransfer(TransferStatusReserved), "buyer", nil), "buyer", CheckoutErrReservationExpired},
		{"sin reservar", payableTransfer(TransferStatusAvailable), "buyer", CheckoutErrReservationExpired},
		{"la propia sin reservar", payableTransfer(TransferStatusAvailable), "seller", CheckoutErrOwnTransfer},
		{"pago pendiente", withBuyer(payableTransfer(TransferStatusPaymentPending), "buyer", nil), "buyer", CheckoutErrPaymentPending},
		{"pago pendiente de otro", withBuyer(payableTransfer(TransferStatusPaymentPending), "other", nil), "buyer", CheckoutErrNotBuyer},
		{"pagada", withBuyer(payableTransfer(TransferStatusPaid), "buyer", nil), "buyer", CheckoutErrAlreadyPaid},
		{"entregada", withBuyer(payableTransfer(TransferStatusTicketSent), "buyer", nil), "buyer", CheckoutErrAlreadyPaid},
		{"cancelada", withBuyer(payableTransfer(TransferStatusCancelled), "buyer", nil), "buyer", CheckoutErrNotAvailable},
		{"en negociación (flujo viejo)", withBuyer(payableTransfer(TransferStatusNegotiating), "buyer", nil), "buyer", CheckoutErrNotAvailable},
		{"publicada antes del split", legacy, "buyer", CheckoutErrNotPayable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckPay(tc.transfer, tc.buyer, now)
			if CheckoutErrorCode(err) != tc.code || (tc.code == "") != (err == nil) {
				t.Fatalf("CheckPay = %v, se esperaba %q", err, tc.code)
			}
		})
	}
}

func TestCheckoutErrorsKeepGenericKinds(t *testing.T) {
	cases := map[error]error{
		ErrCheckoutNotFound:                ErrTransferNotFound,
		ErrCheckoutOwn:                     ErrTransferInvalidInput,
		ErrCheckoutNotBuyer:                ErrTransferForbidden,
		ErrCheckoutExpired:                 ErrTransferInvalidTransition,
		CheckoutSellerUnavailableError():   ErrTransferInvalidTransition,
		CheckoutPaymentsUnavailableError(): ErrPaymentsNotConfigured,
	}
	for err, kind := range cases {
		if !errors.Is(err, kind) {
			t.Fatalf("%v debería ser %v", err, kind)
		}
	}
	if CheckoutErrorCode(errors.New("otro")) != "" {
		t.Fatal("un error cualquiera no tiene código")
	}
}

func TestTransferCheckoutIdempotencyKeyIsPerReservation(t *testing.T) {
	first := time.Date(2026, 12, 18, 22, 15, 0, 0, time.UTC)
	second := first.Add(20 * time.Minute)
	a := TransferCheckoutIdempotencyKey(withBuyer(payableTransfer(TransferStatusReserved), "buyer", &first))
	b := TransferCheckoutIdempotencyKey(withBuyer(payableTransfer(TransferStatusReserved), "buyer", &first))
	c := TransferCheckoutIdempotencyKey(withBuyer(payableTransfer(TransferStatusReserved), "buyer", &second))
	if a != b {
		t.Fatalf("la misma reserva tiene que dar la misma clave: %q %q", a, b)
	}
	if a == c {
		t.Fatalf("otra reserva tiene que dar otra clave: %q", a)
	}
}
