package services

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"root-backend-service/internal/services/secretbox"
)

type fakePaymentProvider struct {
	state, challenge string
	verifier         string
	tokens           *ports.PaymentAccountTokens
	exchangeErr      error
	info             *ports.ProviderAccountInfo
	refreshed        *ports.PaymentAccountTokens
	refreshErr       error
	refreshCalls     []string
}

func (f *fakePaymentProvider) AuthorizeURL(state, challenge string) (string, error) {
	f.state, f.challenge = state, challenge
	return "https://auth.example.com/authorization?state=" + url.QueryEscape(state), nil
}
func (f *fakePaymentProvider) ExchangeCode(_ context.Context, code, verifier string) (*ports.PaymentAccountTokens, error) {
	f.verifier = verifier
	return f.tokens, f.exchangeErr
}
func (f *fakePaymentProvider) RefreshToken(_ context.Context, refresh string) (*ports.PaymentAccountTokens, error) {
	f.refreshCalls = append(f.refreshCalls, refresh)
	return f.refreshed, f.refreshErr
}
func (f *fakePaymentProvider) GetAccountInfo(context.Context, string) (*ports.ProviderAccountInfo, error) {
	return f.info, nil
}
func (f *fakePaymentProvider) CreateCheckout(context.Context, string, ports.CheckoutInput) (*ports.Checkout, error) {
	return nil, errors.New("not used")
}
func (f *fakePaymentProvider) GetPayment(context.Context, string, string) (*ports.ProviderPayment, error) {
	return nil, errors.New("not used")
}
func (f *fakePaymentProvider) Refund(context.Context, string, string, float64, string) (*ports.ProviderRefund, error) {
	return nil, errors.New("not used")
}

func (f *fakePaymentProvider) SearchPayments(context.Context, string, string) ([]ports.ProviderPaymentSummary, error) {
	return nil, errors.New("not used")
}

type fakePaymentAccountRepo struct {
	byUser   map[string]*domain.PaymentAccount
	open     bool
	revoked  []string
	inUse    bool
	onLocked func(*domain.PaymentAccount) // simula otro pedido que cambió la fila antes del bloqueo
}

func newFakePaymentAccountRepo() *fakePaymentAccountRepo {
	return &fakePaymentAccountRepo{byUser: map[string]*domain.PaymentAccount{}}
}

func (f *fakePaymentAccountRepo) SaveConnected(_ context.Context, a domain.PaymentAccount) (*domain.PaymentAccount, error) {
	if f.inUse {
		return nil, domain.ErrPaymentAccountInUse
	}
	a.ID = "acc-" + a.UserID
	a.Status = domain.PaymentAccountActive
	a.UpdatedAt = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	f.byUser[a.UserID] = &a
	copy := a
	return &copy, nil
}
func (f *fakePaymentAccountRepo) GetByUser(_ context.Context, userID, _ string) (*domain.PaymentAccount, error) {
	a, ok := f.byUser[userID]
	if !ok {
		return nil, domain.ErrPaymentAccountNotFound
	}
	copy := *a
	return &copy, nil
}
func (f *fakePaymentAccountRepo) UpdateLocked(_ context.Context, id string, fn func(domain.PaymentAccount) (*domain.PaymentAccount, error)) (*domain.PaymentAccount, error) {
	for _, a := range f.byUser {
		if a.ID != id {
			continue
		}
		if f.onLocked != nil {
			f.onLocked(a)
		}
		next, err := fn(*a)
		if err != nil {
			return nil, err
		}
		if next != nil {
			*a = *next
		}
		copy := *a
		return &copy, nil
	}
	return nil, domain.ErrPaymentAccountNotFound
}
func (f *fakePaymentAccountRepo) Revoke(_ context.Context, id string) error {
	f.revoked = append(f.revoked, id)
	for _, a := range f.byUser {
		if a.ID == id {
			a.Status = domain.PaymentAccountRevoked
			a.AccessTokenEnc = ""
			a.RefreshTokenEnc = nil
		}
	}
	return nil
}
func (f *fakePaymentAccountRepo) ListExpiring(_ context.Context, _ string, before time.Time, _ int) ([]domain.PaymentAccount, error) {
	var out []domain.PaymentAccount
	for _, a := range f.byUser {
		if a.Status == domain.PaymentAccountActive && a.RefreshTokenEnc != nil && a.ExpiresAt != nil && a.ExpiresAt.Before(before) {
			out = append(out, *a)
		}
	}
	return out, nil
}

func (f *fakePaymentAccountRepo) GetByProviderUserID(_ context.Context, _, providerUserID string) (*domain.PaymentAccount, error) {
	for _, a := range f.byUser {
		if a.ProviderUserID == providerUserID {
			copy := *a
			return &copy, nil
		}
	}
	return nil, domain.ErrPaymentAccountNotFound
}
func (f *fakePaymentAccountRepo) SellerHasOpenTransfers(context.Context, string) (bool, error) {
	return f.open, nil
}

var paymentNow = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

type paymentFixture struct {
	repo     *fakePaymentAccountRepo
	provider *fakePaymentProvider
	box      *secretbox.Box
	svc      *paymentAccountService
}

func newPaymentFixture(t *testing.T) *paymentFixture {
	t.Helper()
	box, err := secretbox.Parse("1:" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))))
	if err != nil {
		t.Fatal(err)
	}
	f := &paymentFixture{repo: newFakePaymentAccountRepo(), box: box, provider: &fakePaymentProvider{
		tokens: &ports.PaymentAccountTokens{AccessToken: "APP_USR-access", RefreshToken: "TG-refresh", ProviderUserID: "555",
			ExpiresAt: paymentNow.Add(180 * 24 * time.Hour), LiveMode: true},
		info: &ports.ProviderAccountInfo{ID: "555", CountryID: "UY", SiteID: "MLU"},
	}}
	f.svc = &paymentAccountService{repo: f.repo, provider: f.provider, sealer: box, now: func() time.Time { return paymentNow }}
	return f
}

// connect hace el flujo completo para user-1 y devuelve la cuenta guardada.
func (f *paymentFixture) connect(t *testing.T) *domain.PaymentAccount {
	t.Helper()
	if _, err := f.svc.StartConnect(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.CompleteConnect(context.Background(), "TG-code", f.provider.state); err != nil {
		t.Fatal(err)
	}
	return f.repo.byUser["user-1"]
}

func TestStartConnectSealsUserAndVerifierInState(t *testing.T) {
	f := newPaymentFixture(t)
	authURL, err := f.svc.StartConnect(context.Background(), "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(authURL, "https://auth.example.com/") {
		t.Fatalf("url: %s", authURL)
	}
	if strings.Contains(f.provider.state, "user-1") {
		t.Fatal("el state no puede llevar el usuario en claro")
	}
	raw, err := f.box.Decrypt(f.provider.state, paymentConnectStateAAD)
	if err != nil {
		t.Fatal(err)
	}
	var state paymentConnectState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		t.Fatal(err)
	}
	if state.UserID != "user-1" || len(state.Verifier) < 43 || state.Expires != paymentNow.Add(10*time.Minute).Unix() {
		t.Fatalf("state: %+v", state)
	}
	sum := sha256.Sum256([]byte(state.Verifier))
	if f.provider.challenge != base64.RawURLEncoding.EncodeToString(sum[:]) {
		t.Fatal("el challenge tiene que ser S256 del verifier")
	}
	if strings.Contains(authURL, state.Verifier) {
		t.Fatal("el verifier no puede ir a la vista en la URL")
	}
}

func TestCompleteConnectSavesEncryptedTokens(t *testing.T) {
	f := newPaymentFixture(t)
	saved := f.connect(t)
	if f.provider.verifier == "" {
		t.Fatal("tiene que canjear el code con el verifier del state")
	}
	if saved.UserID != "user-1" || saved.ProviderUserID != "555" || saved.Country != "UY" || !saved.LiveMode ||
		saved.Provider != domain.PaymentProviderMercadoPago || saved.ExpiresAt == nil || saved.RefreshTokenEnc == nil {
		t.Fatalf("cuenta: %+v", saved)
	}
	if strings.Contains(saved.AccessTokenEnc, "APP_USR") || strings.Contains(*saved.RefreshTokenEnc, "TG-") {
		t.Fatal("los tokens se guardan cifrados")
	}
	access, err := f.box.Decrypt(saved.AccessTokenEnc, paymentTokenAAD("user-1", domain.PaymentProviderMercadoPago, "access_token"))
	if err != nil || access != "APP_USR-access" {
		t.Fatalf("access: %q, %v", access, err)
	}
	if _, err := f.box.Decrypt(saved.AccessTokenEnc, paymentTokenAAD("user-2", domain.PaymentProviderMercadoPago, "access_token")); err == nil {
		t.Fatal("el token cifrado no se puede usar en otra cuenta")
	}
}

func TestCompleteConnectRejectsBadState(t *testing.T) {
	f := newPaymentFixture(t)
	if _, err := f.svc.StartConnect(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	valid := f.provider.state

	forged, _ := f.box.Encrypt(`{"u":"attacker","v":"x","e":9999999999}`, "otro-contexto")
	other, _ := secretbox.Parse("1:" + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("z", 32))))
	otherKey, _ := other.Encrypt(`{"u":"attacker","v":"x","e":9999999999}`, paymentConnectStateAAD)
	for name, state := range map[string]string{
		"vacío": "", "texto": "user-1", "alterado": valid[:len(valid)-3] + "AAA", "otro contexto": forged, "otra clave": otherKey,
	} {
		if err := f.svc.CompleteConnect(context.Background(), "code", state); !errors.Is(err, domain.ErrPaymentConnectInvalidState) {
			t.Errorf("%s: %v", name, err)
		}
	}

	f.svc.now = func() time.Time { return paymentNow.Add(11 * time.Minute) }
	if err := f.svc.CompleteConnect(context.Background(), "code", valid); !errors.Is(err, domain.ErrPaymentConnectInvalidState) {
		t.Fatalf("vencido: %v", err)
	}
	if f.provider.verifier != "" || len(f.repo.byUser) != 0 {
		t.Fatal("con un state inválido no se llama a Mercado Pago ni se guarda nada")
	}
}

func TestCompleteConnectErrors(t *testing.T) {
	f := newPaymentFixture(t)
	f.provider.info = &ports.ProviderAccountInfo{ID: "999", CountryID: "UY"}
	if _, err := f.svc.StartConnect(context.Background(), "user-1"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.CompleteConnect(context.Background(), "code", f.provider.state); err == nil || len(f.repo.byUser) != 0 {
		t.Fatalf("token de otra cuenta: %v", err)
	}

	f = newPaymentFixture(t)
	f.provider.exchangeErr = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnauthorized, Op: "exchange_code"}
	_, _ = f.svc.StartConnect(context.Background(), "user-1")
	if err := f.svc.CompleteConnect(context.Background(), "code", f.provider.state); !errors.Is(err, ports.ErrPaymentProviderUnauthorized) {
		t.Fatalf("code vencido: %v", err)
	}

	f = newPaymentFixture(t)
	f.repo.inUse = true
	_, _ = f.svc.StartConnect(context.Background(), "user-1")
	if err := f.svc.CompleteConnect(context.Background(), "code", f.provider.state); !errors.Is(err, domain.ErrPaymentAccountInUse) {
		t.Fatalf("cuenta de otra persona: %v", err)
	}
}

func TestAccountView(t *testing.T) {
	f := newPaymentFixture(t)
	view, err := f.svc.Account(context.Background(), "user-1")
	if err != nil || view.Connected || view.Status != "" || view.Provider != domain.PaymentProviderMercadoPago {
		t.Fatalf("sin cuenta: %+v, %v", view, err)
	}

	f.connect(t)
	view, _ = f.svc.Account(context.Background(), "user-1")
	if !view.Connected || view.Status != domain.PaymentAccountActive || view.Country != "UY" || view.ConnectedAt == nil {
		t.Fatalf("conectada: %+v", view)
	}
	encoded, _ := json.Marshal(view)
	if strings.Contains(string(encoded), "555") || strings.Contains(string(encoded), "token") {
		t.Fatalf("la vista no lleva ids de la pasarela ni tokens: %s", encoded)
	}

	f.svc.now = func() time.Time { return paymentNow.Add(181 * 24 * time.Hour) }
	view, _ = f.svc.Account(context.Background(), "user-1")
	if view.Connected || view.Status != domain.PaymentAccountExpired {
		t.Fatalf("vencida: %+v", view)
	}

	f.repo.byUser["user-1"].Status = domain.PaymentAccountRevoked
	view, _ = f.svc.Account(context.Background(), "user-1")
	if view.Connected || view.Status != domain.PaymentAccountRevoked || view.Country != "" {
		t.Fatalf("desconectada: %+v", view)
	}
}

func TestDisconnect(t *testing.T) {
	f := newPaymentFixture(t)
	if err := f.svc.Disconnect(context.Background(), "user-1"); err != nil {
		t.Fatalf("sin cuenta no es error: %v", err)
	}
	f.connect(t)
	f.repo.open = true
	if err := f.svc.Disconnect(context.Background(), "user-1"); !errors.Is(err, domain.ErrPaymentAccountHasOpenTransfers) || len(f.repo.revoked) != 0 {
		t.Fatalf("con ventas en curso: %v", err)
	}
	f.repo.open = false
	if err := f.svc.Disconnect(context.Background(), "user-1"); err != nil || len(f.repo.revoked) != 1 {
		t.Fatalf("desconectar: %v", err)
	}
	if err := f.svc.Disconnect(context.Background(), "user-1"); err != nil || len(f.repo.revoked) != 1 {
		t.Fatalf("dos veces: %v", err)
	}
	if _, _, err := f.svc.SellerAccessToken(context.Background(), "user-1"); !errors.Is(err, domain.ErrPaymentAccountReconnect) {
		t.Fatalf("desconectada no cobra: %v", err)
	}
}

func TestSellerAccessTokenWithoutRefresh(t *testing.T) {
	f := newPaymentFixture(t)
	if _, _, err := f.svc.SellerAccessToken(context.Background(), "user-1"); !errors.Is(err, domain.ErrPaymentAccountReconnect) {
		t.Fatalf("sin cuenta: %v", err)
	}
	f.connect(t)
	token, accountID, err := f.svc.SellerAccessToken(context.Background(), "user-1")
	if err != nil || token != "APP_USR-access" || accountID != "acc-user-1" || len(f.provider.refreshCalls) != 0 {
		t.Fatalf("token: %q %q %v (refresh %v)", token, accountID, err, f.provider.refreshCalls)
	}
}

func TestSellerAccessTokenRefreshesNearExpiry(t *testing.T) {
	f := newPaymentFixture(t)
	f.connect(t)
	f.svc.now = func() time.Time { return paymentNow.Add(175 * 24 * time.Hour) } // le quedan 5 días
	newExpiry := paymentNow.Add(355 * 24 * time.Hour)
	f.provider.refreshed = &ports.PaymentAccountTokens{AccessToken: "APP_USR-new", RefreshToken: "TG-new", ProviderUserID: "555", ExpiresAt: newExpiry}
	token, _, err := f.svc.SellerAccessToken(context.Background(), "user-1")
	if err != nil || token != "APP_USR-new" {
		t.Fatalf("token: %q, %v", token, err)
	}
	if len(f.provider.refreshCalls) != 1 || f.provider.refreshCalls[0] != "TG-refresh" {
		t.Fatalf("refresh: %v", f.provider.refreshCalls)
	}
	saved := f.repo.byUser["user-1"]
	refresh, _ := f.box.Decrypt(*saved.RefreshTokenEnc, paymentTokenAAD("user-1", domain.PaymentProviderMercadoPago, "refresh_token"))
	if refresh != "TG-new" || !saved.ExpiresAt.Equal(newExpiry) {
		t.Fatal("hay que guardar el refresh token nuevo (el viejo ya no sirve)")
	}
	if _, _, err := f.svc.SellerAccessToken(context.Background(), "user-1"); err != nil || len(f.provider.refreshCalls) != 1 {
		t.Fatalf("ya renovada no se vuelve a renovar: %v", f.provider.refreshCalls)
	}
}

func TestSellerAccessTokenSkipsRefreshDoneByAnotherRequest(t *testing.T) {
	f := newPaymentFixture(t)
	f.connect(t)
	f.svc.now = func() time.Time { return paymentNow.Add(175 * 24 * time.Hour) }
	f.repo.onLocked = func(a *domain.PaymentAccount) {
		later := paymentNow.Add(400 * 24 * time.Hour)
		a.ExpiresAt = &later
	}
	if _, _, err := f.svc.SellerAccessToken(context.Background(), "user-1"); err != nil || len(f.provider.refreshCalls) != 0 {
		t.Fatalf("no tiene que gastar otra vez el refresh token: %v %v", err, f.provider.refreshCalls)
	}
}

func TestSellerAccessTokenRefreshRejectedMeansReconnect(t *testing.T) {
	f := newPaymentFixture(t)
	f.connect(t)
	f.svc.now = func() time.Time { return paymentNow.Add(175 * 24 * time.Hour) }
	f.provider.refreshErr = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnauthorized, Op: "refresh_token", Code: "invalid_grant"}
	if _, _, err := f.svc.SellerAccessToken(context.Background(), "user-1"); !errors.Is(err, domain.ErrPaymentAccountReconnect) {
		t.Fatalf("refresh rechazado: %v", err)
	}
	if f.repo.byUser["user-1"].Status != domain.PaymentAccountExpired {
		t.Fatal("la cuenta queda vencida para que la vuelva a conectar")
	}
}

func TestSellerAccessTokenProviderDown(t *testing.T) {
	f := newPaymentFixture(t)
	f.connect(t)
	f.provider.refreshErr = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: "refresh_token"}

	f.svc.now = func() time.Time { return paymentNow.Add(175 * 24 * time.Hour) }
	token, _, err := f.svc.SellerAccessToken(context.Background(), "user-1")
	if err != nil || token != "APP_USR-access" {
		t.Fatalf("con el token todavía vigente se usa: %q, %v", token, err)
	}

	f.svc.now = func() time.Time { return paymentNow.Add(181 * 24 * time.Hour) }
	if _, _, err := f.svc.SellerAccessToken(context.Background(), "user-1"); !errors.Is(err, ports.ErrPaymentProviderUnavailable) {
		t.Fatalf("vencido y sin poder renovar: %v", err)
	}
	if f.repo.byUser["user-1"].Status != domain.PaymentAccountActive {
		t.Fatal("una caída de Mercado Pago no desconecta la cuenta")
	}
}

func TestReportRejectedTokenAsksToReconnect(t *testing.T) {
	f := newPaymentFixture(t)
	if err := f.svc.ReportRejectedToken(context.Background(), "user-1"); err != nil {
		t.Fatalf("sin cuenta no es error: %v", err)
	}
	f.connect(t)
	if err := f.svc.ReportRejectedToken(context.Background(), "user-1"); err != nil {
		t.Fatalf("ReportRejectedToken: %v", err)
	}
	if got := f.repo.byUser["user-1"].Status; got != domain.PaymentAccountExpired {
		t.Fatalf("estado = %q", got)
	}
	if _, _, err := f.svc.SellerAccessToken(context.Background(), "user-1"); !errors.Is(err, domain.ErrPaymentAccountReconnect) {
		t.Fatalf("después de un rechazo hay que volver a conectar: %v", err)
	}
}

func TestReportRejectedTokenSkipsAnAccountReconnectedMeanwhile(t *testing.T) {
	f := newPaymentFixture(t)
	f.connect(t)
	// Mientras esperaba el bloqueo, el vendedor volvió a conectar la cuenta (otro token).
	f.repo.onLocked = func(a *domain.PaymentAccount) { a.AccessTokenEnc = "otro" }
	if err := f.svc.ReportRejectedToken(context.Background(), "user-1"); err != nil {
		t.Fatalf("ReportRejectedToken: %v", err)
	}
	if got := f.repo.byUser["user-1"].Status; got != domain.PaymentAccountActive {
		t.Fatalf("la cuenta reconectada no se toca, estado = %q", got)
	}
}

func TestRefreshExpiringTokens(t *testing.T) {
	f := newPaymentFixture(t)
	f.connect(t)
	notifier := &fakeTransferPublisher{}
	WithPaymentAccountNotifications(f.svc, notifier)

	// Le quedan 20 días: todavía no.
	f.svc.now = func() time.Time { return paymentNow.Add(160 * 24 * time.Hour) }
	if refreshed, expired, err := f.svc.RefreshExpiringTokens(context.Background()); err != nil || refreshed != 0 || expired != 0 {
		t.Fatalf("%d %d %v", refreshed, expired, err)
	}
	// Le quedan 12: se renueva (SellerAccessToken esperaría a los 7).
	f.svc.now = func() time.Time { return paymentNow.Add(168 * 24 * time.Hour) }
	newExpiry := paymentNow.Add(348 * 24 * time.Hour)
	f.provider.refreshed = &ports.PaymentAccountTokens{AccessToken: "APP_USR-new", RefreshToken: "TG-new", ProviderUserID: "555", ExpiresAt: newExpiry}
	if refreshed, expired, err := f.svc.RefreshExpiringTokens(context.Background()); err != nil || refreshed != 1 || expired != 0 {
		t.Fatalf("%d %d %v", refreshed, expired, err)
	}
	if !f.repo.byUser["user-1"].ExpiresAt.Equal(newExpiry) || len(notifier.published) != 0 {
		t.Fatal("renovada sin avisos")
	}
}

func TestRefreshExpiringTokensRejectedAsksToReconnect(t *testing.T) {
	f := newPaymentFixture(t)
	f.connect(t)
	notifier := &fakeTransferPublisher{}
	WithPaymentAccountNotifications(f.svc, notifier)
	f.svc.now = func() time.Time { return paymentNow.Add(170 * 24 * time.Hour) }
	f.provider.refreshErr = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnauthorized, Op: "refresh_token", Code: "invalid_grant"}
	if refreshed, expired, err := f.svc.RefreshExpiringTokens(context.Background()); err != nil || refreshed != 0 || expired != 1 {
		t.Fatalf("%d %d %v", refreshed, expired, err)
	}
	if f.repo.byUser["user-1"].Status != domain.PaymentAccountExpired {
		t.Fatal("queda para volver a conectar")
	}
	if len(notifier.published) != 1 || notifier.published[0].UserID != "user-1" || notifier.published[0].Type != "payments.reconnect" {
		t.Fatalf("aviso: %+v", notifier.published)
	}
}

func TestRefreshExpiringTokensProviderDownChangesNothing(t *testing.T) {
	f := newPaymentFixture(t)
	f.connect(t)
	f.svc.now = func() time.Time { return paymentNow.Add(170 * 24 * time.Hour) }
	f.provider.refreshErr = &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: "refresh_token"}
	if refreshed, expired, err := f.svc.RefreshExpiringTokens(context.Background()); err != nil || refreshed != 0 || expired != 0 {
		t.Fatalf("%d %d %v", refreshed, expired, err)
	}
	if f.repo.byUser["user-1"].Status != domain.PaymentAccountActive {
		t.Fatal("una caída no desconecta")
	}
}
