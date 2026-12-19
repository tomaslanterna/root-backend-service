package postgres

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"root-backend-service/internal/core/domain"
)

// Reservar, liberar y guardar la comisión del checkout. Opt-in, en un esquema aleatorio (ver openPaymentsTestSchema):
//
//	PAYMENTS_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestTransferReservePostgres -v
func TestTransferReservePostgresIntegration(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := openPaymentsTestSchema(t, ctx)
	repo := NewTransferRepository(db)

	seller := uuid.NewString()
	publish := func() *domain.Transfer {
		now := time.Now().UTC().Truncate(time.Second)
		currency, face, tier, fee := "UYU", 1500.0, "General", 180.0
		transfer := &domain.Transfer{ID: uuid.NewString(), EventID: uuid.NewString(), SellerID: seller, Status: domain.TransferStatusAvailable,
			PriceAgreed: 1200, CreatedAt: now, UpdatedAt: now, Currency: &currency, FaceValue: &face, TicketTierName: &tier, ServiceFee: &fee}
		if ok, err := repo.CreatePublished(ctx, transfer, 0); err != nil || !ok {
			t.Fatalf("publicar: ok=%v err=%v", ok, err)
		}
		return transfer
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	until := now.Add(15 * time.Minute)

	transfer := publish()
	if got, err := repo.Reserve(ctx, transfer.ID, seller, "chat-x", until, now); err != nil || got != nil {
		t.Fatalf("el vendedor no reserva la propia: %+v %v", got, err)
	}
	reserved, err := repo.Reserve(ctx, transfer.ID, "buyer-1", "chat-1", until, now)
	if err != nil || reserved == nil {
		t.Fatalf("reservar: %+v %v", reserved, err)
	}
	if reserved.Status != domain.TransferStatusReserved || *reserved.BuyerID != "buyer-1" || *reserved.ChatID != "chat-1" ||
		reserved.ReservedUntil == nil || !reserved.ReservedUntil.Equal(until) || *reserved.ServiceFee != 180 {
		t.Fatalf("reserva distinta: %+v", reserved)
	}
	// Vigente: nadie más la reserva.
	if got, err := repo.Reserve(ctx, transfer.ID, "buyer-2", "chat-2", until, now.Add(time.Minute)); err != nil || got != nil {
		t.Fatalf("reserva vigente pisada: %+v %v", got, err)
	}
	// El mismo comprador, con la reserva vencida, la renueva y conserva su chat.
	later := now.Add(20 * time.Minute)
	again, err := repo.Reserve(ctx, transfer.ID, "buyer-1", "chat-nuevo", later.Add(15*time.Minute), later)
	if err != nil || again == nil || *again.ChatID != "chat-1" || !again.ReservedUntil.Equal(later.Add(15*time.Minute)) {
		t.Fatalf("renovar la propia: %+v %v", again, err)
	}
	// Otro comprador, con la reserva vencida, se la queda con su propio chat.
	muchLater := later.Add(20 * time.Minute)
	taken, err := repo.Reserve(ctx, transfer.ID, "buyer-2", "chat-2", muchLater.Add(15*time.Minute), muchLater)
	if err != nil || taken == nil || *taken.BuyerID != "buyer-2" || *taken.ChatID != "chat-2" {
		t.Fatalf("tomar una reserva vencida: %+v %v", taken, err)
	}

	// Liberar: solo quien la tiene reservada.
	if released, err := repo.ReleaseReservation(ctx, transfer.ID, "buyer-1"); err != nil || released {
		t.Fatalf("otro comprador no la libera: %v %v", released, err)
	}
	if released, err := repo.ReleaseReservation(ctx, transfer.ID, "buyer-2"); err != nil || !released {
		t.Fatalf("liberar: %v %v", released, err)
	}
	free, err := repo.GetTransferByID(ctx, transfer.ID)
	if err != nil || free.Status != domain.TransferStatusAvailable || free.BuyerID != nil || free.ChatID != nil || free.ReservedUntil != nil {
		t.Fatalf("liberada distinta: %+v %v", free, err)
	}

	if err := repo.SetMarketplaceFee(ctx, transfer.ID, 79.12); err != nil {
		t.Fatal(err)
	}
	if saved, err := repo.GetTransferByID(ctx, transfer.ID); err != nil || saved.MarketplaceFee == nil || *saved.MarketplaceFee != 79.12 {
		t.Fatalf("comisión guardada: %+v %v", saved, err)
	}

	// Muchos compradores a la vez: la reserva es de uno solo.
	contested := publish()
	var wg sync.WaitGroup
	winners := make(chan string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(buyer string) {
			defer wg.Done()
			got, err := repo.Reserve(ctx, contested.ID, buyer, "chat-"+buyer, until, now)
			if err != nil {
				t.Errorf("reservar a la vez: %v", err)
				return
			}
			if got != nil {
				winners <- buyer
			}
		}(uuid.NewString())
	}
	wg.Wait()
	close(winners)
	var won []string
	for buyer := range winners {
		won = append(won, buyer)
	}
	if len(won) != 1 {
		t.Fatalf("reservaron %d a la vez: %v", len(won), won)
	}
	final, err := repo.GetTransferByID(ctx, contested.ID)
	if err != nil || *final.BuyerID != won[0] || *final.ChatID != "chat-"+won[0] {
		t.Fatalf("la reserva quedó con otro: %+v %v", final, err)
	}
}
