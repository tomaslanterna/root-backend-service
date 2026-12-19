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

type fakeProofFiles struct {
	data map[string][]byte
	err  error
	max  int64
}

func (f *fakeProofFiles) GetObjectLimited(_ context.Context, key string, maxBytes int64) ([]byte, error) {
	f.max = maxBytes
	if f.err != nil {
		return nil, f.err
	}
	data, ok := f.data[key]
	if !ok {
		return nil, errors.New("NoSuchKey")
	}
	return data, nil
}

// fakeProofReader devuelve una lectura fija y anota lo que le pidieron.
type fakeProofReader struct {
	reading  *domain.TransferProofReading
	err      error
	calls    int
	got      domain.TransferProofDocument
	expected domain.TransferProofExpectation
	deadline bool
}

func (f *fakeProofReader) ReadProof(ctx context.Context, proof domain.TransferProofDocument, expected domain.TransferProofExpectation) (*domain.TransferProofReading, error) {
	f.calls++
	f.got, f.expected = proof, expected
	_, f.deadline = ctx.Deadline()
	if f.err != nil {
		return nil, f.err
	}
	return f.reading, nil
}

type publishFixture struct {
	repo     *fakeTransferRepo
	events   *fakePublishEvents
	accounts *fakePublishAccounts
	rules    domain.TransferPublishRules
	files    *fakeProofFiles
	proofs   *fakeProofReader
	noProofs bool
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
		rules: domain.TransferPublishRules{ServiceFeePercent: 15, MaxOpenPerEvent: 3, ScreenshotTicketeras: []string{"entraste"}},
		files: &fakeProofFiles{data: map[string][]byte{publishProofKey: []byte("%PDF-1.7 comprobante")}},
		proofs: &fakeProofReader{reading: &domain.TransferProofReading{
			IsPurchaseProof: true, TicketeraMatches: true, EventMatches: true, TierName: "General", TierMatches: true, UnitPrice: 1500, Currency: "UYU", Quantity: 1,
		}},
	}
}

func (f *publishFixture) service() *transferService {
	publishing := TransferPublishing{
		Events: f.events, Accounts: f.accounts, Rules: f.rules, Now: func() time.Time { return publishNow },
	}
	if !f.noProofs {
		publishing.ProofFiles, publishing.Proofs = f.files, f.proofs
	}
	return NewTransferServiceWithPublishing(publishing, f.repo, &fakeTransferChatRepo{}, &fakeTransferMessageRepo{}).(*transferService)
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

func TestPublishTransferReadsProofAgainstChosenTier(t *testing.T) {
	f := newPublishFixture()
	f.events.event.Title = "Fiesta de fin de año"
	if _, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput()); err != nil {
		t.Fatalf("PublishTransfer: %v", err)
	}
	if f.proofs.calls != 1 || f.proofs.got.Format != domain.TransferProofPDF || string(f.proofs.got.Data) != "%PDF-1.7 comprobante" {
		t.Fatalf("lectura = %d, documento = %+v", f.proofs.calls, f.proofs.got)
	}
	want := domain.TransferProofExpectation{EventTitle: "Fiesta de fin de año", EventDate: f.events.event.Date, TierName: "General", FaceValue: 1500, Currency: "UYU", Ticketera: "redtickets"}
	if f.proofs.expected != want {
		t.Fatalf("esperado = %+v", f.proofs.expected)
	}
	if !f.proofs.deadline || f.files.max != domain.MaxTransferProofBytes {
		t.Fatalf("la lectura tiene que tener timeout (%v) y la descarga tope (%d)", f.proofs.deadline, f.files.max)
	}
}

const publishScreenshotKey = "transfers/proofs/seller-1/0b5c1a3e-7f0e-4a51-9d0c-3f5b2a1c9e77.jpg"

func TestPublishTransferProofVerifiedFlag(t *testing.T) {
	f := newPublishFixture()
	transfer, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput())
	if err != nil || transfer.ProofVerified == nil || !*transfer.ProofVerified {
		t.Fatalf("PDF: proof_verified = %v, err = %v", transfer.ProofVerified, err)
	}
}

func TestPublishTransferScreenshotOfEntraste(t *testing.T) {
	f := newPublishFixture()
	f.files.data[publishScreenshotKey] = []byte("\xff\xd8\xff captura")
	in := publishInput()
	in.Ticketera, in.ProofFileKey = "entraste", publishScreenshotKey
	transfer, err := f.service().PublishTransfer(context.Background(), "seller-1", in)
	if err != nil {
		t.Fatalf("PublishTransfer: %v", err)
	}
	// La captura se lee igual (evento, tanda, precio) y la transferencia queda sin verificar.
	if f.proofs.calls != 1 || f.proofs.got.Format != domain.TransferProofJPG || f.proofs.expected.Ticketera != "entraste" {
		t.Fatalf("lectura = %d, documento = %q, esperado = %+v", f.proofs.calls, f.proofs.got.Format, f.proofs.expected)
	}
	if transfer.ProofVerified == nil || *transfer.ProofVerified {
		t.Fatalf("proof_verified = %v, se esperaba false", transfer.ProofVerified)
	}

	// La misma captura no se lee si la tanda no coincide.
	f = newPublishFixture()
	f.files.data[publishScreenshotKey] = []byte("\xff\xd8\xff captura")
	f.proofs.reading.TierMatches = false
	if _, err := f.service().PublishTransfer(context.Background(), "seller-1", in); domain.PublishErrorCode(err) != domain.PublishErrProofTierMismatch {
		t.Fatalf("err = %v", err)
	}
}

func TestPublishTransferScreenshotOfOtherTicketeraIsRejected(t *testing.T) {
	f := newPublishFixture()
	f.files.data[publishScreenshotKey] = []byte("\xff\xd8\xff captura")
	in := publishInput() // redtickets
	in.ProofFileKey = publishScreenshotKey
	_, err := f.service().PublishTransfer(context.Background(), "seller-1", in)
	if domain.PublishErrorCode(err) != domain.PublishErrProofNotOriginal || len(f.repo.created) != 0 {
		t.Fatalf("err = %v, guardadas = %d", err, len(f.repo.created))
	}
	if f.proofs.calls != 0 {
		t.Fatalf("no tenía que leer el comprobante: %d", f.proofs.calls)
	}
}

func TestPublishTransferProofRejections(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*publishFixture)
		code   string
	}{
		{name: "no es un comprobante", mutate: func(f *publishFixture) { f.proofs.reading.IsPurchaseProof = false }, code: domain.PublishErrProofUnreadable},
		{name: "otra ticketera", mutate: func(f *publishFixture) { f.proofs.reading.TicketeraMatches = false }, code: domain.PublishErrProofTicketeraMismatch},
		{name: "otro evento", mutate: func(f *publishFixture) { f.proofs.reading.EventMatches = false }, code: domain.PublishErrProofEventMismatch},
		{name: "otra tanda", mutate: func(f *publishFixture) { f.proofs.reading.TierMatches = false }, code: domain.PublishErrProofTierMismatch},
		{name: "otro precio", mutate: func(f *publishFixture) { f.proofs.reading.UnitPrice = 1800 }, code: domain.PublishErrProofPriceMismatch},
		{name: "otra moneda", mutate: func(f *publishFixture) { f.proofs.reading.Currency = "USD" }, code: domain.PublishErrProofPriceMismatch},
		{name: "archivo editado", mutate: func(f *publishFixture) { f.proofs.err = domain.ProofEditedPDFError() }, code: domain.PublishErrProofNotOriginal},
		{name: "Gemini caído", mutate: func(f *publishFixture) { f.proofs.err = errors.New("googleapi: 503") }, code: domain.PublishErrProofCheckUnavailable},
		{name: "timeout", mutate: func(f *publishFixture) { f.proofs.err = context.DeadlineExceeded }, code: domain.PublishErrProofCheckUnavailable},
		{name: "lectura vacía", mutate: func(f *publishFixture) { f.proofs.reading = nil }, code: domain.PublishErrProofCheckUnavailable},
		{name: "no se puede bajar", mutate: func(f *publishFixture) { f.files.err = errors.New("s3 down") }, code: domain.PublishErrProofCheckUnavailable},
		{name: "sin lector configurado", mutate: func(f *publishFixture) { f.noProofs = true }, code: domain.PublishErrProofCheckUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newPublishFixture()
			tc.mutate(f)
			_, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput())
			if got := domain.PublishErrorCode(err); got != tc.code {
				t.Fatalf("código = %q, se esperaba %q (err %v)", got, tc.code, err)
			}
			if len(f.repo.created) != 0 {
				t.Fatal("no tenía que guardar nada")
			}
		})
	}
}

func TestPublishTransferChecksProofAfterEventRules(t *testing.T) {
	f := newPublishFixture()
	in := publishInput()
	in.Price = 2000 // más caro que la tanda: se rechaza antes de gastar una lectura
	if _, err := f.service().PublishTransfer(context.Background(), "seller-1", in); domain.PublishErrorCode(err) != domain.PublishErrPriceAboveFaceValue {
		t.Fatalf("err = %v", err)
	}
	if f.proofs.calls != 0 {
		t.Fatalf("no tenía que leer el comprobante: %d lecturas", f.proofs.calls)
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

func TestTransferListingAndDetailShowProofVerified(t *testing.T) {
	repo := newFakeTransferRepo()
	pdf, shot := publishProofKey, publishScreenshotKey
	repo.transfers["t-pdf"] = &domain.Transfer{ID: "t-pdf", SellerID: "seller-1", Status: domain.TransferStatusAvailable, ProofFileKey: &pdf}
	repo.transfers["t-shot"] = &domain.Transfer{ID: "t-shot", SellerID: "seller-1", Status: domain.TransferStatusAvailable, ProofFileKey: &shot}
	repo.transfers["t-old"] = &domain.Transfer{ID: "t-old", SellerID: "seller-1", Status: domain.TransferStatusAvailable}
	svc := NewTransferService(repo, &fakeTransferChatRepo{}, &fakeTransferMessageRepo{})

	want := map[string]*bool{"t-pdf": ptrBool(true), "t-shot": ptrBool(false), "t-old": nil}
	// El listado lo ve quien compra (no es parte del trato).
	list, err := svc.GetTransfers(context.Background(), nil, "buyer-x")
	if err != nil || len(list) != 3 {
		t.Fatalf("GetTransfers: %d, %v", len(list), err)
	}
	for _, transfer := range list {
		if !sameBoolPtr(transfer.ProofVerified, want[transfer.ID]) {
			t.Fatalf("listado %s: proof_verified = %v", transfer.ID, transfer.ProofVerified)
		}
	}
	detail, err := svc.GetTransfer(context.Background(), "t-shot", "seller-1")
	if err != nil || !sameBoolPtr(detail.ProofVerified, ptrBool(false)) {
		t.Fatalf("detalle: proof_verified = %v, err = %v", detail.ProofVerified, err)
	}
}

func ptrBool(v bool) *bool { return &v }

func sameBoolPtr(a, b *bool) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

// existingProofTransfer es una transferencia ya guardada de la misma compra.
func existingProofTransfer(id, seller, tier, key string, status domain.TransferStatus) *domain.Transfer {
	return &domain.Transfer{ID: id, SellerID: seller, Status: status, TicketTierName: &tier, ProofOrderKey: &key}
}

func TestPublishTransferProofQuantity(t *testing.T) {
	const orderKey = "redtickets:ORD86UGLEVB"
	newFixture := func() *publishFixture {
		f := newPublishFixture()
		f.proofs.reading.OrderID, f.proofs.reading.Quantity = "ORD-86UGLEVB", 3
		return f
	}

	t.Run("guarda la compra y la cantidad de la tanda", func(t *testing.T) {
		f := newFixture()
		transfer, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput())
		if err != nil {
			t.Fatalf("PublishTransfer: %v", err)
		}
		if transfer.ProofOrderKey == nil || *transfer.ProofOrderKey != orderKey || transfer.ProofQuantity == nil || *transfer.ProofQuantity != 3 {
			t.Fatalf("clave = %v, cantidad = %v", transfer.ProofOrderKey, transfer.ProofQuantity)
		}
	})

	t.Run("3 entradas: la 4ª se rechaza", func(t *testing.T) {
		f := newFixture()
		svc := f.service()
		for i := 1; i <= 3; i++ {
			if _, err := svc.PublishTransfer(context.Background(), "seller-1", publishInput()); err != nil {
				t.Fatalf("entrada %d: %v", i, err)
			}
		}
		_, err := svc.PublishTransfer(context.Background(), "seller-1", publishInput())
		if domain.PublishErrorCode(err) != domain.PublishErrProofQuantityUsed || err.Error() != "Ya publicaste las 3 entradas de esa compra" {
			t.Fatalf("4ª: %v", err)
		}
		if len(f.repo.created) != 3 {
			t.Fatalf("guardadas = %d", len(f.repo.created))
		}
	})

	t.Run("otra cuenta con el mismo comprobante", func(t *testing.T) {
		f := newFixture()
		f.proofs.reading.Quantity = 1
		f.repo.transfers["t-otra"] = existingProofTransfer("t-otra", "otra-cuenta", "GENERAL", orderKey, domain.TransferStatusPaid)
		_, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput())
		if domain.PublishErrorCode(err) != domain.PublishErrProofQuantityUsed || err.Error() != "Las entradas de esa compra ya están publicadas" {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("otra tanda del mismo pedido cuenta aparte", func(t *testing.T) {
		f := newFixture()
		f.proofs.reading.Quantity = 1
		f.repo.transfers["t-vip"] = existingProofTransfer("t-vip", "seller-1", "VIP", orderKey, domain.TransferStatusAvailable)
		if _, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput()); err != nil {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("una cancelada libera el lugar", func(t *testing.T) {
		f := newFixture()
		f.proofs.reading.Quantity = 1
		f.repo.transfers["t-cancelada"] = existingProofTransfer("t-cancelada", "seller-1", "General", orderKey, domain.TransferStatusCancelled)
		if _, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput()); err != nil {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("sin orden usa el hash del archivo", func(t *testing.T) {
		f := newFixture()
		f.proofs.reading.OrderID, f.proofs.reading.Quantity = "", 0
		transfer, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput())
		if err != nil {
			t.Fatalf("err = %v", err)
		}
		if want := domain.ProofOrderKey("redtickets", "", []byte("%PDF-1.7 comprobante")); *transfer.ProofOrderKey != want || *transfer.ProofQuantity != 1 {
			t.Fatalf("clave = %q, cantidad = %d", *transfer.ProofOrderKey, *transfer.ProofQuantity)
		}
		if _, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput()); domain.PublishErrorCode(err) != domain.PublishErrProofQuantityUsed ||
			err.Error() != "Ya publicaste la entrada de esa compra" {
			t.Fatalf("segunda con el mismo archivo: %v", err)
		}
	})

	t.Run("las viejas sin clave no cuentan", func(t *testing.T) {
		f := newFixture()
		f.proofs.reading.Quantity = 1
		tier := "General"
		f.repo.transfers["t-vieja"] = &domain.Transfer{ID: "t-vieja", SellerID: "seller-1", Status: domain.TransferStatusAvailable, TicketTierName: &tier}
		if _, err := f.service().PublishTransfer(context.Background(), "seller-1", publishInput()); err != nil {
			t.Fatalf("err = %v", err)
		}
	})
}
