package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
)

type statusTransferRepo struct {
	transfers map[string]*domain.Transfer
	updates   int
}

func (f *statusTransferRepo) CreatePublished(_ context.Context, t *domain.Transfer, _ int) (bool, error) {
	f.transfers[t.ID] = t
	return true, nil
}

func (f *statusTransferRepo) GetTransferByID(_ context.Context, id string) (*domain.Transfer, error) {
	t, ok := f.transfers[id]
	if !ok {
		return nil, domain.ErrTransferNotFound
	}
	cp := *t
	return &cp, nil
}

func (f *statusTransferRepo) UpdateStatus(_ context.Context, id string, from []domain.TransferStatus, status domain.TransferStatus, ticketURL *string) (bool, error) {
	t := f.transfers[id]
	for _, st := range from {
		if t.Status == st {
			t.Status = status
			if ticketURL != nil {
				t.TicketFileURL = ticketURL
			}
			f.updates++
			return true, nil
		}
	}
	return false, nil
}

func (f *statusTransferRepo) Reserve(context.Context, string, string, string, time.Time, time.Time) (*domain.Transfer, error) {
	return nil, nil
}

func (f *statusTransferRepo) ReleaseReservation(context.Context, string, string) (bool, error) { return false, nil }

func (f *statusTransferRepo) SetMarketplaceFee(context.Context, string, float64) error { return nil }

func (f *statusTransferRepo) MarkPaid(context.Context, string, string, time.Time) (bool, error) { return false, nil }

func (f *statusTransferRepo) ReleaseExpiredReservations(context.Context, time.Time, int) ([]domain.Transfer, error) {
	return nil, nil
}

func (f *statusTransferRepo) ListOverdueDeliveries(context.Context, time.Time, int) ([]string, error) { return nil, nil }

func (f *statusTransferRepo) ListDeliveriesDueSoon(context.Context, time.Time, time.Time, time.Time, int) ([]domain.Transfer, error) {
	return nil, nil
}

func (f *statusTransferRepo) CompleteDue(context.Context, time.Time, int) ([]domain.Transfer, error) { return nil, nil }

func (f *statusTransferRepo) ListReconcileCandidates(context.Context, time.Time, int) ([]domain.Transfer, error) {
	return nil, nil
}

func (f *statusTransferRepo) MarkTicketSent(_ context.Context, id, _ string, key *string, _ time.Time) (bool, error) {
	return f.UpdateStatus(context.Background(), id, []domain.TransferStatus{domain.TransferStatusPaid}, domain.TransferStatusTicketSent, key)
}

func (f *statusTransferRepo) MarkPaymentPending(context.Context, string, string) (bool, error) { return false, nil }

func (f *statusTransferRepo) ReleasePendingPayment(context.Context, string, string) (bool, error) { return false, nil }

func (f *statusTransferRepo) GetTransfers(context.Context, *string, string) ([]domain.Transfer, error) {
	out := make([]domain.Transfer, 0, len(f.transfers))
	for _, t := range f.transfers {
		out = append(out, *t)
	}
	return out, nil
}

func transferStrPtr(s string) *string { return &s }

func newStatusTransferFixture(status domain.TransferStatus) (*statusTransferRepo, *transferService) {
	repo := &statusTransferRepo{transfers: map[string]*domain.Transfer{
		"t1": {ID: "t1", EventID: "e1", SellerID: "seller", BuyerID: transferStrPtr("buyer"), Status: status},
	}}
	return repo, &transferService{transferRepo: repo}
}

func TestUpdateTransferStatusBuyerCannotMarkPaid(t *testing.T) {
	repo, svc := newStatusTransferFixture(domain.TransferStatusNegotiating)
	err := svc.UpdateTransferStatus(context.Background(), "t1", "buyer", domain.TransferStatusPaid, nil)
	if !errors.Is(err, domain.ErrTransferInvalidTransition) {
		t.Fatalf("expected invalid transition, got %v", err)
	}
	if repo.transfers["t1"].Status != domain.TransferStatusNegotiating || repo.updates != 0 {
		t.Fatalf("status changed: %s", repo.transfers["t1"].Status)
	}
}

// Marcar la entrada como enviada por PATCH es la entrega nominal: un link cargado a mano ya no se guarda (la entrada se
// sube con POST /deliver).
func TestUpdateTransferStatusSellerSendsTicket(t *testing.T) {
	repo, svc := newStatusTransferFixture(domain.TransferStatusPaid)
	if err := svc.UpdateTransferStatus(context.Background(), "t1", "seller", domain.TransferStatusTicketSent, transferStrPtr("https://x/t.pdf")); err != nil {
		t.Fatal(err)
	}
	got := repo.transfers["t1"]
	if got.Status != domain.TransferStatusTicketSent || got.TicketFileURL != nil {
		t.Fatalf("unexpected transfer: %+v", got)
	}
}

func TestUpdateTransferStatusBuyerCannotOverwriteTicket(t *testing.T) {
	repo, svc := newStatusTransferFixture(domain.TransferStatusTicketSent)
	repo.transfers["t1"].TicketFileURL = transferStrPtr("https://real")
	if err := svc.UpdateTransferStatus(context.Background(), "t1", "buyer", domain.TransferStatusCompleted, transferStrPtr("https://fake")); err != nil {
		t.Fatal(err)
	}
	if *repo.transfers["t1"].TicketFileURL != "https://real" {
		t.Fatalf("buyer overwrote ticket url")
	}
}

func TestUpdateTransferStatusStranger(t *testing.T) {
	_, svc := newStatusTransferFixture(domain.TransferStatusNegotiating)
	err := svc.UpdateTransferStatus(context.Background(), "t1", "someone", domain.TransferStatusCancelled, nil)
	if !errors.Is(err, domain.ErrTransferForbidden) {
		t.Fatalf("expected forbidden, got %v", err)
	}
}

func TestGetTransfersHidesTicketFromOthers(t *testing.T) {
	repo, svc := newStatusTransferFixture(domain.TransferStatusAvailable)
	repo.transfers["t1"].BuyerID = nil
	repo.transfers["t1"].TicketFileURL = transferStrPtr("https://ticket")
	list, err := svc.GetTransfers(context.Background(), nil, "someone")
	if err != nil {
		t.Fatal(err)
	}
	if list[0].TicketFileURL != nil {
		t.Fatalf("ticket url leaked")
	}
	list, _ = svc.GetTransfers(context.Background(), nil, "seller")
	if list[0].TicketFileURL == nil {
		t.Fatalf("seller should see own ticket url")
	}
}
