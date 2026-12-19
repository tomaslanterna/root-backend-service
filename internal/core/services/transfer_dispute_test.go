package services

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// fakeDisputeRepo imita transfer_disputes y, como OpenDispute, cambia la transferencia en el mismo paso.
type fakeDisputeRepo struct {
	transfers *fakeTransferRepo
	disputes  []*domain.TransferDispute
}

func (f *fakeDisputeRepo) OpenDispute(_ context.Context, d domain.TransferDispute, now time.Time) (*domain.TransferDispute, error) {
	t := f.transfers.transfers[d.TransferID]
	if t == nil || t.BuyerID == nil || *t.BuyerID != d.OpenedBy || t.Status != domain.TransferStatusTicketSent ||
		(t.AutoCompleteAt != nil && !t.AutoCompleteAt.After(now)) {
		return nil, domain.ErrTransferInvalidTransition
	}
	t.Status = domain.TransferStatusDisputed
	d.ID, d.CreatedAt = "d"+string(rune('1'+len(f.disputes))), now
	if d.SellerEvidence == nil {
		d.SellerEvidence = []string{}
	}
	saved := d
	f.disputes = append(f.disputes, &saved)
	copied := saved
	return &copied, nil
}

func (f *fakeDisputeRepo) GetLatestDispute(_ context.Context, transferID string) (*domain.TransferDispute, error) {
	for i := len(f.disputes) - 1; i >= 0; i-- {
		if f.disputes[i].TransferID == transferID {
			copied := *f.disputes[i]
			return &copied, nil
		}
	}
	return nil, domain.ErrDisputeNotFound
}

func (f *fakeDisputeRepo) find(id string) *domain.TransferDispute {
	for _, d := range f.disputes {
		if d.ID == id {
			return d
		}
	}
	return nil
}

func (f *fakeDisputeRepo) ReplyDispute(_ context.Context, id, reply string, evidence []string, now time.Time) (bool, error) {
	d := f.find(id)
	if d == nil || d.ResolvedAt != nil || d.SellerReply != nil || (d.SellerReplyDueAt != nil && !d.SellerReplyDueAt.After(now)) {
		return false, nil
	}
	d.SellerReply, d.SellerEvidence = &reply, evidence
	return true, nil
}

func (f *fakeDisputeRepo) ResolveDispute(_ context.Context, id, resolution, note, by string, now time.Time) (bool, error) {
	d := f.find(id)
	if d == nil || d.ResolvedAt != nil {
		return false, nil
	}
	d.Resolution, d.ResolutionNote, d.ResolvedBy, d.ResolvedAt = &resolution, &note, &by, &now
	return true, nil
}

func (f *fakeDisputeRepo) ListDisputeCases(_ context.Context, open bool, _ int) ([]domain.TransferDisputeCase, error) {
	var out []domain.TransferDisputeCase
	for _, d := range f.disputes {
		if d.Open() == open {
			out = append(out, domain.TransferDisputeCase{Dispute: *d, Transfer: *f.transfers.transfers[d.TransferID]})
		}
	}
	return out, nil
}

type disputeFixture struct {
	*deliveryFixture
	disputes *fakeDisputeRepo
	support  []domain.TransferDispute
}

func (f *disputeFixture) SendTransferDisputeNotification(_ context.Context, d domain.TransferDispute) error {
	f.support = append(f.support, d)
	return nil
}

func newDisputeFixture(t *testing.T, transfer *domain.Transfer) *disputeFixture {
	f := &disputeFixture{deliveryFixture: newDeliveryFixture(t, transfer)}
	f.disputes = &fakeDisputeRepo{transfers: f.repo}
	return f
}

func (f *disputeFixture) service() *transferService {
	return WithDisputes(f.deliveryFixture.service(), TransferDisputes{Repo: f.disputes, Notifier: f}).(*transferService)
}

func sentTransfer() *domain.Transfer {
	t := paidTransfer(domain.TransferStatusTicketSent, domain.DeliveryMethodFile)
	until := checkoutNow.Add(24 * time.Hour)
	t.AutoCompleteAt = &until
	return t
}

var evidence = []domain.TicketUpload{{Data: []byte("%PDF-1.4"), ContentType: "application/pdf", Ext: "pdf"}}

func TestOpenDispute(t *testing.T) {
	f := newDisputeFixture(t, sentTransfer())
	s := f.service()
	d, err := s.OpenDispute(context.Background(), "t1", "buyer", "  La entrada no pasó en la puerta  ", evidence)
	if err != nil {
		t.Fatalf("OpenDispute: %v", err)
	}
	if f.repo.transfers["t1"].Status != domain.TransferStatusDisputed {
		t.Fatalf("estado: %s", f.repo.transfers["t1"].Status)
	}
	saved := f.disputes.disputes[0]
	if saved.Reason != "La entrada no pasó en la puerta" || saved.SellerReplyDueAt == nil ||
		!saved.SellerReplyDueAt.Equal(checkoutNow.Add(48*time.Hour)) || len(saved.BuyerEvidence) != 1 ||
		!domain.IsTransferDisputeEvidenceKey("t1", saved.BuyerEvidence[0]) {
		t.Fatalf("disputa guardada: %+v", saved)
	}
	if len(d.BuyerEvidence) != 1 || !strings.HasPrefix(d.BuyerEvidence[0], "https://signed.example.com/transfers/disputes/t1/") {
		t.Fatalf("la evidencia se muestra firmada: %v", d.BuyerEvidence)
	}
	if got := publishedTypes(f.pub); got["seller:transfer.disputed"] != 1 {
		t.Fatalf("avisos: %+v", f.pub.published)
	}
	if len(f.support) != 1 || f.support[0].ID != saved.ID {
		t.Fatalf("aviso al soporte: %+v", f.support)
	}
	// Ya disputada: no se abre otra.
	if _, err := s.OpenDispute(context.Background(), "t1", "buyer", "Otra vez lo mismo, no anda", nil); !errors.Is(err, domain.ErrTransferInvalidTransition) {
		t.Fatalf("dos veces: %v", err)
	}
}

func TestOpenDisputeRules(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(*domain.Transfer)
		buyer  string
		reason string
		files  int
		want   error
	}{
		{"otro usuario", nil, "seller", "La entrada no pasó en la puerta", 0, domain.ErrTransferForbidden},
		{"todavía paga", func(t *domain.Transfer) { t.Status = domain.TransferStatusPaid }, "buyer", "La entrada no pasó en la puerta", 0, domain.ErrTransferInvalidTransition},
		{"completada", func(t *domain.Transfer) { t.Status = domain.TransferStatusCompleted }, "buyer", "La entrada no pasó en la puerta", 0, domain.ErrTransferInvalidTransition},
		{"venció el plazo", func(t *domain.Transfer) { past := checkoutNow.Add(-time.Minute); t.AutoCompleteAt = &past }, "buyer", "La entrada no pasó en la puerta", 0, domain.ErrDisputeWindowClosed},
		{"motivo corto", nil, "buyer", "mal", 0, domain.ErrDisputeInvalidText},
		{"motivo largo", nil, "buyer", strings.Repeat("a", 2001), 0, domain.ErrDisputeInvalidText},
		{"muchos archivos", nil, "buyer", "La entrada no pasó en la puerta", 6, domain.ErrDisputeTooManyFiles},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr := sentTransfer()
			if c.setup != nil {
				c.setup(tr)
			}
			f := newDisputeFixture(t, tr)
			files := make([]domain.TicketUpload, c.files)
			for i := range files {
				files[i] = evidence[0]
			}
			if _, err := f.service().OpenDispute(context.Background(), "t1", c.buyer, c.reason, files); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			if len(f.disputes.disputes) != 0 || len(f.storage.uploads) != 0 {
				t.Fatal("no se guarda ni se sube nada")
			}
		})
	}
}

func TestOpenDisputeWithoutStorageOrRepo(t *testing.T) {
	f := newDisputeFixture(t, sentTransfer())
	s := f.service()
	s.tickets = nil
	if _, err := s.OpenDispute(context.Background(), "t1", "buyer", "La entrada no pasó en la puerta", evidence); !errors.Is(err, domain.ErrTicketStorageUnavailable) {
		t.Fatalf("sin storage: %v", err)
	}
	if _, err := f.deliveryFixture.service().OpenDispute(context.Background(), "t1", "buyer", "La entrada no pasó en la puerta", nil); !errors.Is(err, ErrDisputesUnavailable) {
		t.Fatalf("sin repo: %v", err)
	}
}

func openedDispute(t *testing.T) (*disputeFixture, *transferService) {
	t.Helper()
	f := newDisputeFixture(t, sentTransfer())
	s := f.service()
	if _, err := s.OpenDispute(context.Background(), "t1", "buyer", "La entrada no pasó en la puerta", nil); err != nil {
		t.Fatal(err)
	}
	f.pub.published = nil
	return f, s
}

func TestReplyDispute(t *testing.T) {
	f, s := openedDispute(t)
	if _, err := s.ReplyDispute(context.Background(), "t1", "buyer", "No soy el vendedor", nil); !errors.Is(err, domain.ErrTransferForbidden) {
		t.Fatalf("el comprador no responde: %v", err)
	}
	d, err := s.ReplyDispute(context.Background(), "t1", "seller", "Se la transferí, acá está la captura", evidence)
	if err != nil {
		t.Fatalf("ReplyDispute: %v", err)
	}
	if d.SellerReply == nil || *d.SellerReply != "Se la transferí, acá está la captura" || len(d.SellerEvidence) != 1 ||
		!strings.HasPrefix(d.SellerEvidence[0], "https://signed.example.com/") {
		t.Fatalf("respuesta: %+v", d)
	}
	if got := publishedTypes(f.pub); got["buyer:transfer.dispute_reply"] != 1 {
		t.Fatalf("avisos: %+v", f.pub.published)
	}
	if _, err := s.ReplyDispute(context.Background(), "t1", "seller", "Otra respuesta", nil); !errors.Is(err, domain.ErrDisputeAlreadyReplied) {
		t.Fatalf("una sola vez: %v", err)
	}
}

func TestReplyDisputeAfterDeadline(t *testing.T) {
	_, s := openedDispute(t)
	s.checkout.Now = func() time.Time { return checkoutNow.Add(49 * time.Hour) }
	if _, err := s.ReplyDispute(context.Background(), "t1", "seller", "Tarde", nil); !errors.Is(err, domain.ErrDisputeReplyClosed) {
		t.Fatalf("vencido: %v", err)
	}
}

func TestGetDisputeOnlyForParties(t *testing.T) {
	_, s := openedDispute(t)
	for _, viewer := range []string{"buyer", "seller"} {
		if d, err := s.GetDispute(context.Background(), "t1", viewer); err != nil || d.ID == "" {
			t.Fatalf("%s: %v", viewer, err)
		}
	}
	if _, err := s.GetDispute(context.Background(), "t1", "otro"); !errors.Is(err, domain.ErrTransferForbidden) {
		t.Fatalf("otro: %v", err)
	}
}

func TestResolveDisputeRefund(t *testing.T) {
	f, s := openedDispute(t)
	f.keepPayment("987", checkoutNow.Add(-time.Hour))
	d, err := s.ResolveDispute(context.Background(), "t1", "admin", domain.DisputeResolutionRefund, "La entrada era de otra fecha")
	if err != nil {
		t.Fatalf("ResolveDispute: %v", err)
	}
	if f.repo.transfers["t1"].Status != domain.TransferStatusRefunded {
		t.Fatalf("estado: %s", f.repo.transfers["t1"].Status)
	}
	refund := f.payments.refunds[domain.TransferRefundIdempotencyKey("987")]
	if refund == nil || refund.Reason != domain.RefundReasonDispute || refund.RequestedBy == nil || *refund.RequestedBy != "admin" {
		t.Fatalf("reembolso: %+v", refund)
	}
	if d.Resolution == nil || *d.Resolution != "refund" || d.ResolvedBy == nil || *d.ResolvedBy != "admin" ||
		d.ResolutionNote == nil || *d.ResolutionNote != "La entrada era de otra fecha" {
		t.Fatalf("decisión: %+v", d)
	}
	if _, err := s.ResolveDispute(context.Background(), "t1", "admin2", domain.DisputeResolutionRelease, "Otra"); !errors.Is(err, domain.ErrDisputeAlreadyResolved) {
		t.Fatalf("dos veces: %v", err)
	}
}

func TestResolveDisputeRefundFailureKeepsItOpen(t *testing.T) {
	f, s := openedDispute(t)
	f.keepPayment("987", checkoutNow.Add(-time.Hour))
	webhookRefundErrs[f.provider] = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: "refund"}
	if _, err := s.ResolveDispute(context.Background(), "t1", "admin", domain.DisputeResolutionRefund, "Corresponde"); !errors.Is(err, ports.ErrPaymentProviderUnavailable) {
		t.Fatalf("Mercado Pago caído: %v", err)
	}
	if !f.disputes.disputes[0].Open() || f.repo.transfers["t1"].Status != domain.TransferStatusDisputed {
		t.Fatal("queda abierta para reintentar")
	}
	delete(webhookRefundErrs, f.provider)
	if _, err := s.ResolveDispute(context.Background(), "t1", "admin", domain.DisputeResolutionRefund, "Corresponde"); err != nil {
		t.Fatalf("reintento: %v", err)
	}
}

func TestResolveDisputeRelease(t *testing.T) {
	f, s := openedDispute(t)
	d, err := s.ResolveDispute(context.Background(), "t1", "admin", domain.DisputeResolutionRelease, "El vendedor mostró la transferencia en la ticketera")
	if err != nil {
		t.Fatalf("ResolveDispute: %v", err)
	}
	if f.repo.transfers["t1"].Status != domain.TransferStatusCompleted || d.Resolution == nil || *d.Resolution != "release" {
		t.Fatalf("estado %s, decisión %+v", f.repo.transfers["t1"].Status, d)
	}
	if len(webhookRefunds[f.provider]) != 0 {
		t.Fatal("liberar no devuelve nada")
	}
	if got := publishedTypes(f.pub); got["seller:transfer.dispute_resolved"] != 1 || got["buyer:transfer.dispute_resolved"] != 1 {
		t.Fatalf("avisos: %+v", f.pub.published)
	}
}

func TestResolveDisputeValidates(t *testing.T) {
	_, s := openedDispute(t)
	if _, err := s.ResolveDispute(context.Background(), "t1", "admin", "maybe", "nota"); !errors.Is(err, domain.ErrDisputeInvalidResolution) {
		t.Fatalf("resolución: %v", err)
	}
	if _, err := s.ResolveDispute(context.Background(), "t1", "admin", domain.DisputeResolutionRelease, "   "); !errors.Is(err, domain.ErrDisputeInvalidText) {
		t.Fatalf("sin motivo: %v", err)
	}
}

func TestListDisputesSignsEvidenceAndTicket(t *testing.T) {
	f := newDisputeFixture(t, sentTransfer())
	ticket := domain.TransferTicketPrefix("t1") + "0b7f2c0e-6d1f-4c4a-9d5e-2f1d7c3a9b10.pdf"
	f.repo.transfers["t1"].TicketFileURL = &ticket
	s := f.service()
	if _, err := s.OpenDispute(context.Background(), "t1", "buyer", "La entrada no pasó en la puerta", evidence); err != nil {
		t.Fatal(err)
	}
	cases, err := s.ListDisputes(context.Background(), true)
	if err != nil || len(cases) != 1 {
		t.Fatalf("%d %v", len(cases), err)
	}
	c := cases[0]
	if len(c.Dispute.BuyerEvidence) != 1 || !strings.HasPrefix(c.Dispute.BuyerEvidence[0], "https://signed.example.com/") ||
		c.Transfer.TicketFileURL == nil || !strings.HasPrefix(*c.Transfer.TicketFileURL, "https://signed.example.com/") {
		t.Fatalf("caso: %+v", c)
	}
	if resolved, err := s.ListDisputes(context.Background(), false); err != nil || len(resolved) != 0 || resolved == nil {
		t.Fatalf("resueltas: %v %v", resolved, err)
	}
}

func TestLegacyStatusPatchOpensDispute(t *testing.T) {
	f := newDisputeFixture(t, sentTransfer())
	if err := f.service().UpdateTransferStatus(context.Background(), "t1", "buyer", domain.TransferStatusDisputed, nil); err != nil {
		t.Fatalf("PATCH DISPUTED: %v", err)
	}
	if len(f.disputes.disputes) != 1 || f.repo.transfers["t1"].Status != domain.TransferStatusDisputed {
		t.Fatalf("disputas %d, estado %s", len(f.disputes.disputes), f.repo.transfers["t1"].Status)
	}
}
