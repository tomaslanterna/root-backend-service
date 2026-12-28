package services

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Tests de entrega, confirmación y reembolsos (B8).

type fakeTicketStorage struct {
	uploads map[string]string // clave → tipo
	signed  []string
	err     error
}

func (f *fakeTicketStorage) UploadToS3(_ context.Context, file io.Reader, key, contentType string) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if _, err := io.ReadAll(file); err != nil {
		return "", err
	}
	if f.uploads == nil {
		f.uploads = map[string]string{}
	}
	f.uploads[key] = contentType
	return key, nil
}

func (f *fakeTicketStorage) GenerateViewUrl(_ context.Context, key string, ttl time.Duration) (string, error) {
	f.signed = append(f.signed, key)
	return "https://signed.example.com/" + key + "?ttl=" + ttl.String(), nil
}

type deliveryFixture struct {
	*webhookFixture
	storage *fakeTicketStorage
}

func newDeliveryFixture(t *testing.T, transfers ...*domain.Transfer) *deliveryFixture {
	return &deliveryFixture{webhookFixture: newWebhookFixture(t, transfers...), storage: &fakeTicketStorage{}}
}

func (f *deliveryFixture) service() *transferService {
	s := f.webhookFixture.service()
	return WithTicketStorage(s, f.storage).(*transferService)
}

func paidTransfer(status domain.TransferStatus, method string) *domain.Transfer {
	t := reservedFor("buyer", checkoutNow)
	t.Status, t.ReservedUntil = status, nil
	if method != "" {
		t.DeliveryMethod = &method
	}
	return t
}

var pdfTicket = &domain.TicketUpload{Data: []byte("%PDF-1.4"), ContentType: "application/pdf", Ext: "pdf"}

func TestDeliverTicketWithFile(t *testing.T) {
	f := newDeliveryFixture(t, paidTransfer(domain.TransferStatusPaid, domain.DeliveryMethodFile))
	got, err := f.service().DeliverTicket(context.Background(), "t1", "seller", pdfTicket)
	if err != nil {
		t.Fatalf("DeliverTicket: %v", err)
	}
	stored := f.repo.transfers["t1"]
	if stored.Status != domain.TransferStatusTicketSent || stored.TicketFileURL == nil || !domain.IsTransferTicketKey("t1", *stored.TicketFileURL) {
		t.Fatalf("guardada: %+v", stored)
	}
	if f.storage.uploads[*stored.TicketFileURL] != "application/pdf" {
		t.Fatalf("subida: %v", f.storage.uploads)
	}
	// El evento empieza en 48 h, hora de Montevideo (3 h más en UTC), y termina 7 h después: se completa sola 24 h
	// después del fin.
	wantAuto := checkoutNow.Add(48*time.Hour + 3*time.Hour + domain.EventDefaultDuration + 24*time.Hour)
	if stored.AutoCompleteAt == nil || !stored.AutoCompleteAt.Equal(wantAuto) {
		t.Fatalf("auto_complete_at = %v, se esperaba %v", stored.AutoCompleteAt, wantAuto)
	}
	if got.TicketFileURL == nil || !strings.HasPrefix(*got.TicketFileURL, "https://signed.example.com/transfers/tickets/t1/") {
		t.Fatalf("la respuesta lleva el link firmado: %v", got.TicketFileURL)
	}
	if len(f.messages.messages) != 1 || f.messages.messages[0].Content != "TICKET_SENT" {
		t.Fatalf("mensaje: %+v", f.messages.messages)
	}
	if len(f.pub.published) != 1 || f.pub.published[0].UserID != "buyer" || f.pub.published[0].Type != "transfer.ticket_sent" {
		t.Fatalf("aviso: %+v", f.pub.published)
	}
}

func TestDeliverTicketNominalWithoutFile(t *testing.T) {
	f := newDeliveryFixture(t, paidTransfer(domain.TransferStatusPaid, domain.DeliveryMethodNominal))
	if _, err := f.service().DeliverTicket(context.Background(), "t1", "seller", nil); err != nil {
		t.Fatal(err)
	}
	if got := f.repo.transfers["t1"]; got.Status != domain.TransferStatusTicketSent || got.TicketFileURL != nil || len(f.storage.uploads) != 0 {
		t.Fatalf("nominal: %+v", got)
	}
}

func TestDeliverTicketRules(t *testing.T) {
	cases := []struct {
		name     string
		transfer *domain.Transfer
		seller   string
		ticket   *domain.TicketUpload
		noStore  bool
		want     error
	}{
		{"por archivo sin archivo", paidTransfer(domain.TransferStatusPaid, domain.DeliveryMethodFile), "seller", nil, false, domain.ErrTicketRequired},
		{"no es el vendedor", paidTransfer(domain.TransferStatusPaid, domain.DeliveryMethodFile), "buyer", pdfTicket, false, domain.ErrTransferForbidden},
		{"todavía no está paga", reservedFor("buyer", checkoutNow), "seller", pdfTicket, false, domain.ErrTransferInvalidTransition},
		{"ya enviada", paidTransfer(domain.TransferStatusTicketSent, ""), "seller", pdfTicket, false, domain.ErrTransferInvalidTransition},
		{"sin S3", paidTransfer(domain.TransferStatusPaid, domain.DeliveryMethodFile), "seller", pdfTicket, true, domain.ErrTicketStorageUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeliveryFixture(t, tc.transfer)
			s := f.service()
			if tc.noStore {
				s.tickets = nil
			}
			before := tc.transfer.Status
			if _, err := s.DeliverTicket(context.Background(), "t1", tc.seller, tc.ticket); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, se esperaba %v", err, tc.want)
			}
			if f.repo.transfers["t1"].Status != before || len(f.storage.uploads) != 0 {
				t.Fatal("no cambia nada ni sube archivos")
			}
		})
	}
}

func TestTicketLinkIsOnlyForTheParties(t *testing.T) {
	transfer := paidTransfer(domain.TransferStatusTicketSent, domain.DeliveryMethodFile)
	key := domain.TransferTicketPrefix("t1") + "0f8fad5b-d9cb-469f-a165-70867728950e.pdf"
	transfer.TicketFileURL = &key
	f := newDeliveryFixture(t, transfer)
	s := f.service()
	for _, viewer := range []string{"buyer", "seller"} {
		got, err := s.GetTransfer(context.Background(), "t1", viewer)
		if err != nil || got.TicketFileURL == nil || !strings.HasPrefix(*got.TicketFileURL, "https://signed.example.com/") {
			t.Fatalf("%s: %+v %v", viewer, got, err)
		}
		if *f.repo.transfers["t1"].TicketFileURL != key {
			t.Fatal("la clave guardada no cambia")
		}
	}
	list, err := s.GetTransfers(context.Background(), nil, "stranger")
	if err != nil || len(list) != 1 || list[0].TicketFileURL != nil {
		t.Fatalf("a otros no se les muestra: %+v %v", list, err)
	}
}

func TestConfirmReceived(t *testing.T) {
	f := newDeliveryFixture(t, paidTransfer(domain.TransferStatusTicketSent, ""))
	s := f.service()
	if _, err := s.ConfirmReceived(context.Background(), "t1", "seller"); !errors.Is(err, domain.ErrTransferForbidden) {
		t.Fatalf("el vendedor no confirma: %v", err)
	}
	got, err := s.ConfirmReceived(context.Background(), "t1", "buyer")
	if err != nil || got.Status != domain.TransferStatusCompleted {
		t.Fatalf("confirmar: %+v %v", got, err)
	}
	if len(f.pub.published) != 1 || f.pub.published[0].UserID != "seller" || f.pub.published[0].Type != "transfer.completed" {
		t.Fatalf("aviso al vendedor: %+v", f.pub.published)
	}
	// Otra vez: no falla ni avisa de nuevo.
	if _, err := s.ConfirmReceived(context.Background(), "t1", "buyer"); err != nil || len(f.pub.published) != 1 {
		t.Fatalf("repetida: %v %+v", err, f.pub.published)
	}

	paid := newDeliveryFixture(t, paidTransfer(domain.TransferStatusPaid, ""))
	if _, err := paid.service().ConfirmReceived(context.Background(), "t1", "buyer"); !errors.Is(err, domain.ErrTransferInvalidTransition) {
		t.Fatalf("sin entrada enviada no se confirma: %v", err)
	}
}

// keepPayment guarda el pago con el que se pagó la entrada, como lo deja el webhook.
func (f *deliveryFixture) keepPayment(id string, approvedAt time.Time) {
	account := "acct-1"
	f.payments.payments[id] = &domain.Payment{ID: "pay-" + id, TransferID: "t1", Provider: domain.PaymentProviderMercadoPago,
		ProviderPaymentID: id, SellerAccountID: &account, ProviderUserID: "555", Status: "approved", Amount: 1380,
		Currency: "UYU", ApprovedAt: &approvedAt, BuyerID: "buyer"}
}

func TestRefundTransfer(t *testing.T) {
	f := newDeliveryFixture(t, paidTransfer(domain.TransferStatusTicketSent, ""))
	f.keepPayment("987", checkoutNow)
	s := f.service()
	admin := "admin"
	if err := s.RefundTransfer(context.Background(), "t1", domain.RefundReasonDispute, &admin); err != nil {
		t.Fatalf("RefundTransfer: %v", err)
	}
	key := domain.TransferRefundIdempotencyKey("987")
	if calls := webhookRefunds[f.provider]; len(calls) != 1 || calls[0] != "987|"+key+"|0|seller-token" {
		t.Fatalf("reembolso total con el token del vendedor: %v", calls)
	}
	refund := f.payments.refunds[key]
	if refund == nil || refund.Status != domain.RefundStatusApproved || refund.Reason != domain.RefundReasonDispute ||
		refund.RequestedBy == nil || *refund.RequestedBy != "admin" {
		t.Fatalf("reembolso guardado: %+v", refund)
	}
	if f.repo.transfers["t1"].Status != domain.TransferStatusRefunded {
		t.Fatalf("estado: %s", f.repo.transfers["t1"].Status)
	}
	notified := map[string]bool{}
	for _, n := range f.pub.published {
		notified[n.UserID+":"+n.Type] = true
	}
	if !notified["buyer:transfer.refunded"] || !notified["seller:transfer.refunded"] {
		t.Fatalf("avisos: %+v", f.pub.published)
	}

	// Otra vez (B9 y una disputa a la vez, o un reintento): no pide otro reembolso.
	if err := s.RefundTransfer(context.Background(), "t1", domain.RefundReasonNotDelivered, nil); err != nil {
		t.Fatal(err)
	}
	if len(webhookRefunds[f.provider]) != 1 {
		t.Fatalf("reembolsos: %v", webhookRefunds[f.provider])
	}
}

func TestRefundTransferAfterTheWebhookMarkedItRefunded(t *testing.T) {
	// Mercado Pago avisa "refunded" antes de que se actualice el estado: no se pide el reembolso dos veces y la
	// transferencia queda devuelta.
	f := newDeliveryFixture(t, paidTransfer(domain.TransferStatusPaid, ""))
	f.keepPayment("987", checkoutNow)
	s := f.service()
	s.transferRepo = &refundingTransferRepo{fakeTransferRepo: f.repo}
	if err := s.RefundTransfer(context.Background(), "t1", domain.RefundReasonNotDelivered, nil); err != nil {
		t.Fatal(err)
	}
	if f.repo.transfers["t1"].Status != domain.TransferStatusRefunded || len(f.pub.published) != 0 {
		t.Fatalf("estado %s, avisos %+v", f.repo.transfers["t1"].Status, f.pub.published)
	}
}

// refundingTransferRepo simula que el webhook pasó la transferencia a REFUNDED entre la lectura y el UPDATE.
type refundingTransferRepo struct{ *fakeTransferRepo }

func (r *refundingTransferRepo) UpdateStatus(ctx context.Context, id string, from []domain.TransferStatus, to domain.TransferStatus, url *string) (bool, error) {
	r.transfers[id].Status = domain.TransferStatusRefunded
	return r.fakeTransferRepo.UpdateStatus(ctx, id, from, to, url)
}

func TestRefundTransferRules(t *testing.T) {
	cases := []struct {
		name   string
		status domain.TransferStatus
		setup  func(*deliveryFixture)
		want   error
	}{
		{"ya devuelta", domain.TransferStatusRefunded, func(f *deliveryFixture) { f.keepPayment("987", checkoutNow) }, nil},
		{"todavía reservada", domain.TransferStatusReserved, func(f *deliveryFixture) { f.keepPayment("987", checkoutNow) }, domain.ErrTransferInvalidTransition},
		{"completada", domain.TransferStatusCompleted, func(f *deliveryFixture) { f.keepPayment("987", checkoutNow) }, domain.ErrTransferInvalidTransition},
		{"sin pago", domain.TransferStatusPaid, func(*deliveryFixture) {}, domain.ErrPaymentNotFound},
		{"el vendedor conectó otra cuenta", domain.TransferStatusPaid, func(f *deliveryFixture) {
			f.keepPayment("987", checkoutNow)
			other := "acct-old"
			f.payments.payments["987"].SellerAccountID = &other
		}, domain.ErrRefundAccountChanged},
		{"Mercado Pago caído", domain.TransferStatusPaid, func(f *deliveryFixture) {
			f.keepPayment("987", checkoutNow)
			webhookRefundErrs[f.provider] = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: "refund"}
		}, ports.ErrPaymentProviderUnavailable},
		{"cuenta para volver a conectar", domain.TransferStatusPaid, func(f *deliveryFixture) {
			f.keepPayment("987", checkoutNow)
			f.sellers.err = domain.ErrPaymentAccountReconnect
		}, domain.ErrPaymentAccountReconnect},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newDeliveryFixture(t, paidTransfer(tc.status, ""))
			tc.setup(f)
			err := f.service().RefundTransfer(context.Background(), "t1", domain.RefundReasonNotDelivered, nil)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, se esperaba %v", err, tc.want)
			}
			if tc.want != nil && f.repo.transfers["t1"].Status != tc.status {
				t.Fatal("la transferencia no cambia")
			}
		})
	}
}

func TestRefundTransferUsesThePaymentThatPaidForIt(t *testing.T) {
	// Un pago tardío de otro comprador, ya devuelto, no es el que se devuelve.
	f := newDeliveryFixture(t, paidTransfer(domain.TransferStatusPaid, ""))
	f.keepPayment("900", checkoutNow.Add(-time.Hour))
	f.payments.payments["900"].BuyerID = "other"
	f.payments.refunds["late"] = &domain.Refund{ID: "ref-late", PaymentID: "pay-900", Status: domain.RefundStatusApproved}
	f.keepPayment("987", checkoutNow)
	if err := f.service().RefundTransfer(context.Background(), "t1", domain.RefundReasonNotDelivered, nil); err != nil {
		t.Fatal(err)
	}
	if calls := webhookRefunds[f.provider]; len(calls) != 1 || !strings.HasPrefix(calls[0], "987|") {
		t.Fatalf("reembolsos: %v", calls)
	}
}

func TestLatePaymentOfAnotherBuyerIsNotADuplicate(t *testing.T) {
	// Un pago de otro comprador se aprobó antes que el bueno pero llegó tarde: el bueno no se devuelve como repetido.
	paid := paidTransfer(domain.TransferStatusPaid, "")
	f := newDeliveryFixture(t, paid)
	earlier := checkoutNow.Add(-time.Minute)
	f.payments.payments["111"] = &domain.Payment{ID: "pay-0", TransferID: "t1", ProviderPaymentID: "111", Status: "approved",
		ApprovedAt: &earlier, BuyerID: "other"}
	f.pay("approved", "buyer")
	if err := f.notify(t, f.service()); err != nil {
		t.Fatal(err)
	}
	if len(webhookRefunds[f.provider]) != 0 {
		t.Fatalf("no se devuelve el pago bueno: %v", webhookRefunds[f.provider])
	}
}
