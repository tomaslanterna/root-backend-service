package services

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
)

// Tests de PublishTransfer (B5): el servicio junta la cuenta de Mercado Pago, el evento y el tope por evento. Las
// reglas en sí tienen sus tablas en domain/transfer_publish_test.go.

var publishNow = time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)

const publishProofKey = "transfers/proofs/seller-1/0b5c1a3e-7f0e-4a51-9d0c-3f5b2a1c9e77.pdf"

type fakePublishEvents struct {
	event  *domain.Event
	err    error
	viewer string
}

func (f *fakePublishEvents) GetEventByID(_ context.Context, id, viewer string) (*domain.Event, error) {
	f.viewer = viewer
	if f.err != nil {
		return nil, f.err
	}
	if f.event == nil || f.event.ID != id {
		return nil, sql.ErrNoRows
	}
	copied := *f.event
	return &copied, nil
}

type fakePublishAccounts struct {
	account *domain.PaymentAccount
	err     error
}

func (f *fakePublishAccounts) GetByUser(_ context.Context, userID, provider string) (*domain.PaymentAccount, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.account == nil || f.account.UserID != userID || provider != domain.PaymentProviderMercadoPago {
		return nil, domain.ErrPaymentAccountNotFound
	}
	copied := *f.account
	return &copied, nil
}

type publishFixture struct {
	repo     *fakeTransferRepo
	events   *fakePublishEvents
	accounts *fakePublishAccounts
	rules    domain.TransferPublishRules
}

func newPublishFixture() *publishFixture {
	tierPrice := 1500.0
	return &publishFixture{
		repo: newFakeTransferRepo(),
		events: &fakePublishEvents{event: &domain.Event{
			ID:          transferEventID,
			Date:        publishNow.Add(72 * time.Hour),
			TicketTiers: []domain.TicketTier{{Name: "General", Price: &tierPrice, Currency: "UYU"}},
		}},
		accounts: &fakePublishAccounts{account: &domain.PaymentAccount{
			ID: "acct-1", UserID: "seller-1", Provider: domain.PaymentProviderMercadoPago, Country: "UY", Status: domain.PaymentAccountActive,
		}},
		rules: domain.TransferPublishRules{ServiceFeePercent: 15, MaxOpenPerEvent: 3},
	}
}

func (f *publishFixture) service() *transferService {
	return NewTransferServiceWithPublishing(TransferPublishing{
		Events: f.events, Accounts: f.accounts, Rules: f.rules, Now: func() time.Time { return publishNow },
	}, f.repo, &fakeTransferChatRepo{}, &fakeTransferMessageRepo{}).(*transferService)
}

func publishInput() domain.PublishTransferInput {
	return domain.PublishTransferInput{
		EventID: transferEventID, TicketTierName: "general", Price: 1200,
		Ticketera: "RedTickets", DeliveryMethod: "file", ProofFileKey: publishProofKey,
	}
}

func TestPublishTransferSavesEverything(t *testing.T) {
	f := newPublishFixture()
	transfer, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput())
	if err != nil {
		t.Fatalf("PublishTransfer: %v", err)
	}
	if len(f.repo.created) != 1 || f.repo.created[0] != transfer || f.repo.maxOpen != 3 {
		t.Fatalf("guardadas = %d, tope = %d", len(f.repo.created), f.repo.maxOpen)
	}
	if transfer.ID == "" || transfer.Status != domain.TransferStatusAvailable || transfer.SellerID != "seller-1" ||
		transfer.EventID != transferEventID || transfer.PriceAgreed != 1200 || transfer.BuyerID != nil || !transfer.CreatedAt.Equal(publishNow) {
		t.Fatalf("transferencia inesperada: %+v", transfer)
	}
	if *transfer.Currency != "UYU" || *transfer.FaceValue != 1500 || *transfer.TicketTierName != "General" || *transfer.ServiceFee != 180 ||
		*transfer.DeliveryMethod != "file" || *transfer.Ticketera != "redtickets" || *transfer.ProofFileKey != publishProofKey ||
		*transfer.SellerAccountID != "acct-1" {
		t.Fatalf("datos del cobro inesperados: %+v", transfer)
	}
	if f.events.viewer != "seller-1" {
		t.Fatalf("el evento se leyó como %q", f.events.viewer)
	}
}

func TestPublishTransferRejections(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*publishFixture, *domain.PublishTransferInput)
		code   string
	}{
		{name: "sin cuenta de Mercado Pago", mutate: func(f *publishFixture, _ *domain.PublishTransferInput) { f.accounts.account = nil }, code: domain.PublishErrPaymentAccount},
		{name: "cuenta vencida", mutate: func(f *publishFixture, _ *domain.PublishTransferInput) {
			f.accounts.account.Status = domain.PaymentAccountExpired
		}, code: domain.PublishErrPaymentReconnect},
		{name: "evento que no existe", mutate: func(_ *publishFixture, in *domain.PublishTransferInput) {
			in.EventID = "bbbbbbbb-0000-0000-0000-000000000002"
		}, code: domain.PublishErrEventNotFound},
		{name: "más caro que la tanda", mutate: func(_ *publishFixture, in *domain.PublishTransferInput) { in.Price = 2000 }, code: domain.PublishErrPriceAboveFaceValue},
		{name: "tope por evento", mutate: func(f *publishFixture, _ *domain.PublishTransferInput) { f.repo.full = true }, code: domain.PublishErrLimitReached},
		{name: "comprobante ajeno", mutate: func(_ *publishFixture, in *domain.PublishTransferInput) {
			in.ProofFileKey = "transfers/proofs/otro/0b5c1a3e-7f0e-4a51-9d0c-3f5b2a1c9e77.pdf"
		}, code: domain.PublishErrProofRequired},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPublishFixture()
			in := publishInput()
			tc.mutate(f, &in)
			_, err := f.service().PublishTransfer(context.Background(), "seller-1", in)
			if got := domain.PublishErrorCode(err); got != tc.code {
				t.Fatalf("código = %q, se esperaba %q (err %v)", got, tc.code, err)
			}
			if tc.code != domain.PublishErrLimitReached && len(f.repo.created) != 0 {
				t.Fatal("no tenía que guardar nada")
			}
		})
	}
}

func TestPublishTransferInternalErrorsAreNotRuleRejections(t *testing.T) {
	for name, mutate := range map[string]func(*publishFixture){
		"cuenta":      func(f *publishFixture) { f.accounts.err = errors.New("db down") },
		"evento":      func(f *publishFixture) { f.events.err = errors.New("db down") },
		"repositorio": func(f *publishFixture) { f.repo.createErr = errors.New("db down") },
	} {
		f := newPublishFixture()
		mutate(f)
		_, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput())
		if err == nil || domain.PublishErrorCode(err) != "" || errors.Is(err, domain.ErrTransferInvalidInput) {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

func TestPublishTransferWithoutPublishingIsNotConfigured(t *testing.T) {
	svc := NewTransferService(newFakeTransferRepo(), &fakeTransferChatRepo{}, &fakeTransferMessageRepo{})
	if _, err := svc.PublishTransfer(context.Background(), "seller-1", publishInput()); !errors.Is(err, domain.ErrPaymentsNotConfigured) {
		t.Fatalf("err = %v", err)
	}
}

func TestTransferPublishRulesFromEnv(t *testing.T) {
	t.Setenv("TRANSFERS_SERVICE_FEE_PERCENT", "12.5")
	t.Setenv("TRANSFERS_MAX_OPEN_PER_EVENT", "2")
	t.Setenv("TRANSFERS_TICKETERAS", " RedTickets, tickantel ,,")
	rules := TransferPublishRulesFromEnv()
	if rules.ServiceFeePercent != 12.5 || rules.MaxOpenPerEvent != 2 || len(rules.Ticketeras) != 2 || rules.Ticketeras[0] != "redtickets" {
		t.Fatalf("reglas = %+v", rules)
	}

	t.Setenv("TRANSFERS_SERVICE_FEE_PERCENT", "mucho")
	t.Setenv("TRANSFERS_MAX_OPEN_PER_EVENT", "0")
	t.Setenv("TRANSFERS_TICKETERAS", "")
	rules = TransferPublishRulesFromEnv()
	if rules.ServiceFeePercent != domain.DefaultTransferServiceFeePercent || rules.MaxOpenPerEvent != domain.DefaultTransferMaxOpenPerEvent || rules.Ticketeras != nil {
		t.Fatalf("con valores inválidos tenían que quedar los de por defecto: %+v", rules)
	}
}
