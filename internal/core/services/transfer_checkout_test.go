package services

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Tests de reservar y pagar (B6): el cobro se crea con el token del vendedor y root se lleva solo marketplace_fee. Las
// reglas en sí tienen sus tablas en domain/transfer_checkout_test.go.

var checkoutNow = time.Date(2026, 12, 18, 22, 0, 0, 0, time.UTC)

type checkoutProvider struct {
	ports.PaymentProvider // OAuth, pagos y reembolsos no se usan acá

	token string
	input ports.CheckoutInput
	calls int
	err   error
}

func (p *checkoutProvider) CreateCheckout(_ context.Context, token string, in ports.CheckoutInput) (*ports.Checkout, error) {
	p.calls++
	p.token, p.input = token, in
	if p.err != nil {
		return nil, p.err
	}
	return &ports.Checkout{PreferenceID: "pref-1", InitPoint: "https://mp.example/checkout/pref-1"}, nil
}

type checkoutSellers struct {
	token    string
	err      error
	asked    []string
	rejected []string
}

func (s *checkoutSellers) SellerAccessToken(_ context.Context, userID string) (string, string, error) {
	s.asked = append(s.asked, userID)
	if s.err != nil {
		return "", "", s.err
	}
	return s.token, "acct-1", nil
}

func (s *checkoutSellers) ReportRejectedToken(_ context.Context, userID string) error {
	s.rejected = append(s.rejected, userID)
	return nil
}

type checkoutFixture struct {
	*transferFixture
	events   *fakePublishEvents
	provider *checkoutProvider
	sellers  *checkoutSellers
	config   TransferCheckout
}

func newCheckoutFixture(transfers ...*domain.Transfer) *checkoutFixture {
	f := &checkoutFixture{
		transferFixture: newTransferFixture(transfers...),
		events:          &fakePublishEvents{event: &domain.Event{ID: transferEventID, Title: "Fiesta de fin de año", Date: checkoutNow.Add(48 * time.Hour)}},
		provider:        &checkoutProvider{},
		sellers:         &checkoutSellers{token: "seller-token"},
	}
	f.config = TransferCheckout{
		Rules:             domain.DefaultTransferCheckoutRules(),
		PublicAPIURL:      "https://api.example.com/",
		FrontendURL:       "https://app.example.com",
		WebhookConfigured: true,
		Now:               func() time.Time { return checkoutNow },
	}
	return f
}

func (f *checkoutFixture) service() *transferService {
	base := NewTransferServiceWithPublishing(TransferPublishing{
		Events: f.events, Accounts: &fakePublishAccounts{}, Now: func() time.Time { return checkoutNow },
	}, f.repo, f.chats, f.messages, f.pub)
	config := f.config
	config.Provider, config.Sellers = f.provider, f.sellers
	if config.Payments == nil {
		config.Payments = newFakePaymentRepo()
	}
	if config.Accounts == nil {
		config.Accounts = &fakeSellerAccounts{}
	}
	return WithCheckout(base, config).(*transferService)
}

func checkoutTransfer(status domain.TransferStatus) *domain.Transfer {
	currency, fee, tier := domain.TransferCurrencyUYU, 180.0, "General"
	return &domain.Transfer{ID: "t1", EventID: transferEventID, SellerID: "seller", Status: status, PriceAgreed: 1200,
		Currency: &currency, ServiceFee: &fee, TicketTierName: &tier}
}

func reservedFor(buyer string, until time.Time) *domain.Transfer {
	t := checkoutTransfer(domain.TransferStatusReserved)
	t.BuyerID, t.ReservedUntil, t.ChatID = &buyer, &until, strPtr("chat-old")
	return t
}

func TestReserveTransferReservesOpensChatAndNotifiesSeller(t *testing.T) {
	f := newCheckoutFixture(checkoutTransfer(domain.TransferStatusAvailable))
	reserved, err := f.service().ReserveTransfer(context.Background(), "t1", "buyer")
	if err != nil {
		t.Fatalf("ReserveTransfer: %v", err)
	}
	wantUntil := checkoutNow.Add(domain.DefaultTransferReservationTTL)
	if reserved.Status != domain.TransferStatusReserved || reserved.BuyerID == nil || *reserved.BuyerID != "buyer" ||
		reserved.ReservedUntil == nil || !reserved.ReservedUntil.Equal(wantUntil) {
		t.Fatalf("reserva inesperada: %+v", reserved)
	}
	if len(f.chats.chats) != 1 || f.chats.chats[0].Type != domain.ChatTypeTransfer || reserved.ChatID == nil || *reserved.ChatID != f.chats.chats[0].ID {
		t.Fatalf("se esperaba el chat TRANSFER de la reserva: chats=%+v chat_id=%v", f.chats.chats, reserved.ChatID)
	}
	users := map[string]bool{}
	for _, p := range f.chats.participants {
		users[p.UserID] = p.ChatID == *reserved.ChatID
	}
	if len(users) != 2 || !users["seller"] || !users["buyer"] {
		t.Fatalf("participantes inesperados: %+v", f.chats.participants)
	}
	if len(f.pub.published) != 1 || f.pub.published[0].UserID != "seller" || f.pub.published[0].Type != "transfer.reserved" {
		t.Fatalf("aviso inesperado: %+v", f.pub.published)
	}
	if f.events.viewer != "buyer" {
		t.Fatalf("el evento se lee como lo ve quien compra, vino %q", f.events.viewer)
	}
}

func TestReserveTransferAgainKeepsTheSameReservation(t *testing.T) {
	until := checkoutNow.Add(5 * time.Minute)
	f := newCheckoutFixture(reservedFor("buyer", until))
	reserved, err := f.service().ReserveTransfer(context.Background(), "t1", "buyer")
	if err != nil {
		t.Fatalf("ReserveTransfer: %v", err)
	}
	if !reserved.ReservedUntil.Equal(until) || len(f.repo.reserves) != 0 || len(f.chats.chats) != 0 || len(f.pub.published) != 0 {
		t.Fatalf("no debería tocar nada: %+v reserves=%d chats=%d", reserved, len(f.repo.reserves), len(f.chats.chats))
	}
}

func TestReserveTransferTakesOverAnExpiredReservation(t *testing.T) {
	f := newCheckoutFixture(reservedFor("other", checkoutNow.Add(-time.Minute)))
	reserved, err := f.service().ReserveTransfer(context.Background(), "t1", "buyer")
	if err != nil {
		t.Fatalf("ReserveTransfer: %v", err)
	}
	if *reserved.BuyerID != "buyer" || *reserved.ChatID == "chat-old" || len(f.chats.chats) != 1 {
		t.Fatalf("la reserva vencida de otro tiene que pasar a quien reserva, con su propio chat: %+v", reserved)
	}
}

func TestReserveTransferSameBuyerAfterExpiryKeepsChat(t *testing.T) {
	f := newCheckoutFixture(reservedFor("buyer", checkoutNow.Add(-time.Minute)))
	reserved, err := f.service().ReserveTransfer(context.Background(), "t1", "buyer")
	if err != nil {
		t.Fatalf("ReserveTransfer: %v", err)
	}
	if *reserved.ChatID != "chat-old" || len(f.chats.chats) != 0 || !reserved.ReservedUntil.After(checkoutNow) {
		t.Fatalf("el mismo comprador conserva su chat y renueva la reserva: %+v chats=%d", reserved, len(f.chats.chats))
	}
}

func TestReserveTransferRejections(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*checkoutFixture)
		buyer string
		code  string
	}{
		{"no existe", func(f *checkoutFixture) { delete(f.repo.transfers, "t1") }, "buyer", domain.CheckoutErrNotFound},
		{"la propia", nil, "seller", domain.CheckoutErrOwnTransfer},
		{"reservada por otro", func(f *checkoutFixture) {
			f.repo.transfers["t1"] = reservedFor("other", checkoutNow.Add(time.Minute))
		}, "buyer", domain.CheckoutErrNotAvailable},
		{"otro la reservó al mismo tiempo", func(f *checkoutFixture) { f.repo.reserveLost = true }, "buyer", domain.CheckoutErrNotAvailable},
		{"el evento ya empezó", func(f *checkoutFixture) { f.events.event.Date = checkoutNow.Add(-3 * time.Hour) }, "buyer", domain.CheckoutErrEventStarted},
		{"publicada antes del split", func(f *checkoutFixture) { f.repo.transfers["t1"].ServiceFee = nil }, "buyer", domain.CheckoutErrNotPayable},
		{"pagos sin configurar", func(f *checkoutFixture) { f.config.WebhookConfigured = false }, "buyer", domain.CheckoutErrPaymentsUnavailable},
		{"sin URL pública", func(f *checkoutFixture) { f.config.PublicAPIURL = "" }, "buyer", domain.CheckoutErrPaymentsUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCheckoutFixture(checkoutTransfer(domain.TransferStatusAvailable))
			if tc.setup != nil {
				tc.setup(f)
			}
			_, err := f.service().ReserveTransfer(context.Background(), "t1", tc.buyer)
			if code := domain.CheckoutErrorCode(err); code != tc.code {
				t.Fatalf("código = %q (%v), se esperaba %q", code, err, tc.code)
			}
			if len(f.chats.chats) != 0 || len(f.pub.published) != 0 {
				t.Fatal("un rechazo no abre chat ni avisa")
			}
		})
	}
}

func TestReserveTransferWithoutChatReleasesTheReservation(t *testing.T) {
	f := newCheckoutFixture(checkoutTransfer(domain.TransferStatusAvailable))
	f.chats.createErr = errors.New("db down")
	if _, err := f.service().ReserveTransfer(context.Background(), "t1", "buyer"); err == nil {
		t.Fatal("se esperaba error")
	}
	if got := f.repo.transfers["t1"]; got.Status != domain.TransferStatusAvailable || got.BuyerID != nil {
		t.Fatalf("sin chat la reserva se libera: %+v", got)
	}
}

func TestStartCheckoutChargesWithTheSellerToken(t *testing.T) {
	until := checkoutNow.Add(10 * time.Minute)
	f := newCheckoutFixture(reservedFor("buyer", until))
	result, err := f.service().StartCheckout(context.Background(), "t1", "buyer")
	if err != nil {
		t.Fatalf("StartCheckout: %v", err)
	}
	split := domain.SplitTransferCheckout(1200, 180, domain.DefaultTransferProviderFeePercent)
	if result.InitPoint != "https://mp.example/checkout/pref-1" || !result.ExpiresAt.Equal(until) || result.Total != 1380 || result.Currency != "UYU" {
		t.Fatalf("respuesta inesperada: %+v", result)
	}
	if f.provider.token != "seller-token" || len(f.sellers.asked) != 1 || f.sellers.asked[0] != "seller" {
		t.Fatalf("el cobro va con el token del vendedor: token=%q pedido para %v", f.provider.token, f.sellers.asked)
	}
	in := f.provider.input
	if len(in.Metadata) != 1 || in.Metadata[domain.PaymentMetadataBuyerID] != "buyer" {
		t.Fatalf("metadata = %v", in.Metadata)
	}
	in.Metadata = nil
	want := ports.CheckoutInput{
		ExternalReference: "t1",
		Title:             "Entrada General · Fiesta de fin de año",
		Description:       in.Description,
		UnitPrice:         1380,
		Currency:          "UYU",
		MarketplaceFee:    split.MarketplaceFee,
		NotificationURL:   "https://api.example.com/v1/webhooks/mercadopago",
		SuccessURL:        "https://app.example.com/transfers/t1?status=success",
		FailureURL:        "https://app.example.com/transfers/t1?status=failure",
		PendingURL:        "https://app.example.com/transfers/t1?status=pending",
		ExpiresAt:         until,
		ExcludeCash:       true,
		IdempotencyKey:    domain.TransferCheckoutIdempotencyKey(reservedFor("buyer", until)),
	}
	if !reflect.DeepEqual(in, want) {
		t.Fatalf("checkout inesperado:\n got %+v\nwant %+v", in, want)
	}
	if strings.Contains(in.Title+in.Description, "seller") {
		t.Fatalf("el título no lleva datos del vendedor: %q", in.Title)
	}
	if f.repo.fees["t1"] != split.MarketplaceFee || split.MarketplaceFee <= 0 {
		t.Fatalf("comisión guardada = %v, se esperaba %v", f.repo.fees["t1"], split.MarketplaceFee)
	}
}

func TestStartCheckoutAllowsCashWhenConfigured(t *testing.T) {
	f := newCheckoutFixture(reservedFor("buyer", checkoutNow.Add(time.Minute)))
	f.config.Rules.AllowCash = true
	f.config.FrontendURL = ""
	if _, err := f.service().StartCheckout(context.Background(), "t1", "buyer"); err != nil {
		t.Fatalf("StartCheckout: %v", err)
	}
	if f.provider.input.ExcludeCash || f.provider.input.SuccessURL != "" {
		t.Fatalf("con efectivo y sin URL de la web: %+v", f.provider.input)
	}
}

func TestStartCheckoutRejectionsDoNotCallMercadoPago(t *testing.T) {
	cases := []struct {
		name     string
		transfer *domain.Transfer
		buyer    string
		code     string
	}{
		{"reservada por otro", reservedFor("other", checkoutNow.Add(time.Minute)), "buyer", domain.CheckoutErrNotBuyer},
		{"reserva vencida", reservedFor("buyer", checkoutNow.Add(-time.Second)), "buyer", domain.CheckoutErrReservationExpired},
		{"sin reservar", checkoutTransfer(domain.TransferStatusAvailable), "buyer", domain.CheckoutErrReservationExpired},
		{"ya pagada", func() *domain.Transfer {
			t := reservedFor("buyer", checkoutNow.Add(time.Minute))
			t.Status = domain.TransferStatusPaid
			return t
		}(), "buyer", domain.CheckoutErrAlreadyPaid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newCheckoutFixture(tc.transfer)
			_, err := f.service().StartCheckout(context.Background(), "t1", tc.buyer)
			if code := domain.CheckoutErrorCode(err); code != tc.code {
				t.Fatalf("código = %q (%v), se esperaba %q", code, err, tc.code)
			}
			if f.provider.calls != 0 || len(f.sellers.asked) != 0 {
				t.Fatal("no debería pedir el token ni crear el cobro")
			}
		})
	}
}

func TestStartCheckoutReleasesWhenSellerMustReconnect(t *testing.T) {
	f := newCheckoutFixture(reservedFor("buyer", checkoutNow.Add(time.Minute)))
	f.sellers.err = domain.ErrPaymentAccountReconnect
	_, err := f.service().StartCheckout(context.Background(), "t1", "buyer")
	if code := domain.CheckoutErrorCode(err); code != domain.CheckoutErrSellerUnavailable {
		t.Fatalf("código = %q (%v)", code, err)
	}
	if got := f.repo.transfers["t1"]; got.Status != domain.TransferStatusAvailable || got.BuyerID != nil || got.ChatID != nil {
		t.Fatalf("la reserva se libera: %+v", got)
	}
	if f.provider.calls != 0 || len(f.pub.published) != 1 || f.pub.published[0].UserID != "seller" || f.pub.published[0].Type != "transfer.payment_account" {
		t.Fatalf("se avisa al vendedor sin crear el cobro: calls=%d avisos=%+v", f.provider.calls, f.pub.published)
	}
}

func TestStartCheckoutTokenRejectedByMercadoPago(t *testing.T) {
	f := newCheckoutFixture(reservedFor("buyer", checkoutNow.Add(time.Minute)))
	f.provider.err = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnauthorized, Op: "create_checkout", StatusCode: 401}
	_, err := f.service().StartCheckout(context.Background(), "t1", "buyer")
	if code := domain.CheckoutErrorCode(err); code != domain.CheckoutErrSellerUnavailable {
		t.Fatalf("código = %q (%v)", code, err)
	}
	if len(f.sellers.rejected) != 1 || f.sellers.rejected[0] != "seller" {
		t.Fatalf("la cuenta queda para volver a conectar: %v", f.sellers.rejected)
	}
	if f.repo.transfers["t1"].Status != domain.TransferStatusAvailable {
		t.Fatal("la reserva se libera")
	}
}

func TestStartCheckoutMercadoPagoDownKeepsTheReservation(t *testing.T) {
	for name, sellerErr := range map[string]error{
		"token": errors.New("db down"),
		"cobro": nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newCheckoutFixture(reservedFor("buyer", checkoutNow.Add(time.Minute)))
			f.sellers.err = sellerErr
			if sellerErr == nil {
				f.provider.err = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: "create_checkout", StatusCode: 503}
			}
			_, err := f.service().StartCheckout(context.Background(), "t1", "buyer")
			if code := domain.CheckoutErrorCode(err); code != domain.CheckoutErrPaymentsUnavailable {
				t.Fatalf("código = %q (%v)", code, err)
			}
			if f.repo.transfers["t1"].Status != domain.TransferStatusReserved || len(f.repo.releases) != 0 {
				t.Fatal("la reserva sigue: se puede reintentar")
			}
		})
	}
}

func TestStartCheckoutRejectedRequestIsInternal(t *testing.T) {
	f := newCheckoutFixture(reservedFor("buyer", checkoutNow.Add(time.Minute)))
	f.provider.err = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderRejected, Op: "create_checkout", StatusCode: 400}
	_, err := f.service().StartCheckout(context.Background(), "t1", "buyer")
	if err == nil || domain.CheckoutErrorCode(err) != "" {
		t.Fatalf("un pedido rechazado es un error interno, vino %v", err)
	}
	if f.repo.fees["t1"] != 0 {
		t.Fatal("sin cobro no se guarda comisión")
	}
}

func TestBuyerCancellingAReservationReleasesIt(t *testing.T) {
	f := newCheckoutFixture(reservedFor("buyer", checkoutNow.Add(time.Minute)))
	if err := f.service().UpdateTransferStatus(context.Background(), "t1", "buyer", domain.TransferStatusCancelled, nil); err != nil {
		t.Fatalf("UpdateTransferStatus: %v", err)
	}
	if got := f.repo.transfers["t1"]; got.Status != domain.TransferStatusAvailable || got.BuyerID != nil {
		t.Fatalf("la entrada vuelve a estar a la venta: %+v", got)
	}
	if len(f.repo.changedCalls()) != 0 {
		t.Fatal("no se cancela la publicación")
	}
	if len(f.pub.published) != 1 || f.pub.published[0].UserID != "seller" || f.pub.published[0].Type != "transfer.released" {
		t.Fatalf("aviso inesperado: %+v", f.pub.published)
	}
}

func TestSellerCancellingAReservedTransferStillCancels(t *testing.T) {
	f := newCheckoutFixture(reservedFor("buyer", checkoutNow.Add(time.Minute)))
	if err := f.service().UpdateTransferStatus(context.Background(), "t1", "seller", domain.TransferStatusCancelled, nil); err != nil {
		t.Fatalf("UpdateTransferStatus: %v", err)
	}
	if f.repo.transfers["t1"].Status != domain.TransferStatusCancelled || len(f.repo.releases) != 0 {
		t.Fatalf("el vendedor la cancela: %+v", f.repo.transfers["t1"])
	}
}

func TestTransferCheckoutRulesFromEnv(t *testing.T) {
	t.Setenv("TRANSFERS_RESERVATION_MINUTES", "20")
	t.Setenv("TRANSFERS_PROVIDER_FEE_PERCENT", "6,09")
	t.Setenv("TRANSFERS_ALLOW_CASH", "true")
	rules := TransferCheckoutRulesFromEnv()
	if rules.ReservationTTL != 20*time.Minute || rules.ProviderFeePercent != 6.09 || !rules.AllowCash {
		t.Fatalf("reglas = %+v", rules)
	}

	t.Setenv("TRANSFERS_RESERVATION_MINUTES", "2")
	t.Setenv("TRANSFERS_PROVIDER_FEE_PERCENT", "35")
	t.Setenv("TRANSFERS_ALLOW_CASH", "quizás")
	if rules := TransferCheckoutRulesFromEnv(); rules != domain.DefaultTransferCheckoutRules() {
		t.Fatalf("valores inválidos dejan los de por defecto: %+v", rules)
	}
}
