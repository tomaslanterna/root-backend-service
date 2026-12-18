package postgres

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"root-backend-service/internal/core/domain"
)

// Publicar con tope por vendedor y evento. Opt-in, en un esquema aleatorio (ver openPaymentsTestSchema):
//
//	PAYMENTS_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestTransferPublishPostgres -v
func TestTransferPublishPostgresIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := openPaymentsTestSchema(t, ctx)
	seller := uuid.NewString()
	if _, err := db.ExecContext(ctx, `INSERT INTO users (id) VALUES ($1)`, seller); err != nil {
		t.Fatal(err)
	}
	account, err := NewPaymentAccountRepository(db).SaveConnected(ctx, domain.PaymentAccount{
		UserID: seller, Provider: domain.PaymentProviderMercadoPago, ProviderUserID: "777", Country: "UY", AccessTokenEnc: "sb1.1.access",
	})
	if err != nil {
		t.Fatal(err)
	}

	repo := NewTransferRepository(db)
	eventID, otherEvent := uuid.NewString(), uuid.NewString()
	newTransfer := func(event string) *domain.Transfer {
		now := time.Now().UTC().Truncate(time.Second)
		currency, face, tier, fee := "UYU", 1500.0, "General", 180.0
		delivery, ticketera, proof := "file", "redtickets", "transfers/proofs/"+seller+"/"+uuid.NewString()+".pdf"
		return &domain.Transfer{ID: uuid.NewString(), EventID: event, SellerID: seller, Status: domain.TransferStatusAvailable,
			PriceAgreed: 1200, CreatedAt: now, UpdatedAt: now, Currency: &currency, FaceValue: &face, TicketTierName: &tier,
			ServiceFee: &fee, DeliveryMethod: &delivery, Ticketera: &ticketera, ProofFileKey: &proof, SellerAccountID: &account.ID}
	}

	first := newTransfer(eventID)
	if ok, err := repo.CreatePublished(ctx, first, 2); err != nil || !ok {
		t.Fatalf("primera: ok=%v err=%v", ok, err)
	}
	saved, err := repo.GetTransferByID(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if saved.Status != domain.TransferStatusAvailable || saved.PriceAgreed != 1200 || *saved.Currency != "UYU" || *saved.FaceValue != 1500 ||
		*saved.TicketTierName != "General" || *saved.ServiceFee != 180 || *saved.DeliveryMethod != "file" || *saved.Ticketera != "redtickets" ||
		*saved.ProofFileKey != *first.ProofFileKey || *saved.SellerAccountID != account.ID || saved.BuyerID != nil || saved.MarketplaceFee != nil {
		t.Fatalf("guardada distinta: %+v", saved)
	}

	if ok, err := repo.CreatePublished(ctx, newTransfer(eventID), 2); err != nil || !ok {
		t.Fatalf("segunda: ok=%v err=%v", ok, err)
	}
	if ok, err := repo.CreatePublished(ctx, newTransfer(eventID), 2); err != nil || ok {
		t.Fatalf("tercera tenía que chocar con el tope: ok=%v err=%v", ok, err)
	}
	// Otro evento tiene su propio tope.
	if ok, err := repo.CreatePublished(ctx, newTransfer(otherEvent), 2); err != nil || !ok {
		t.Fatalf("otro evento: ok=%v err=%v", ok, err)
	}
	// Una cancelada no cuenta.
	if changed, err := repo.UpdateStatus(ctx, first.ID, []domain.TransferStatus{domain.TransferStatusAvailable}, domain.TransferStatusCancelled, nil); err != nil || !changed {
		t.Fatalf("cancelar: changed=%v err=%v", changed, err)
	}
	if ok, err := repo.CreatePublished(ctx, newTransfer(eventID), 2); err != nil || !ok {
		t.Fatalf("después de cancelar: ok=%v err=%v", ok, err)
	}

	// Muchas a la vez en un evento nuevo: entran exactamente las del tope.
	concurrentEvent := uuid.NewString()
	var wg sync.WaitGroup
	results := make(chan bool, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := repo.CreatePublished(ctx, newTransfer(concurrentEvent), 2)
			if err != nil {
				t.Errorf("concurrente: %v", err)
			}
			results <- ok
		}()
	}
	wg.Wait()
	close(results)
	created := 0
	for ok := range results {
		if ok {
			created++
		}
	}
	var stored int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM transfers WHERE event_id = $1`, concurrentEvent).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if created != 2 || stored != 2 {
		t.Fatalf("a la vez: creadas=%d guardadas=%d, se esperaban 2", created, stored)
	}
}
