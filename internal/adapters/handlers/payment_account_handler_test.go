package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type fakePaymentAccountService struct {
	connectErr    error
	completeErr   error
	completed     [2]string
	view          domain.PaymentAccountView
	disconnectErr error
	disconnected  string
}

func (f *fakePaymentAccountService) StartConnect(_ context.Context, userID string) (string, error) {
	return "https://auth.example.com/authorization?for=" + userID, f.connectErr
}
func (f *fakePaymentAccountService) CompleteConnect(_ context.Context, code, state string) error {
	f.completed = [2]string{code, state}
	return f.completeErr
}
func (f *fakePaymentAccountService) Account(context.Context, string) (domain.PaymentAccountView, error) {
	return f.view, nil
}
func (f *fakePaymentAccountService) Disconnect(_ context.Context, userID string) error {
	f.disconnected = userID
	return f.disconnectErr
}
func (f *fakePaymentAccountService) SellerAccessToken(context.Context, string) (string, string, error) {
	return "", "", errors.New("not used")
}
func (f *fakePaymentAccountService) ReportRejectedToken(context.Context, string) error { return nil }

func (f *fakePaymentAccountService) RefreshExpiringTokens(context.Context) (int, int, error) {
	return 0, 0, nil
}

func callbackRedirect(t *testing.T, h *PaymentAccountHandler, query string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.Callback(rec, httptest.NewRequest(http.MethodGet, "/v1/payments/mercadopago/callback?"+query, nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("%s: status %d", query, rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers: %v", rec.Header())
	}
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || location.Host != "www.estoesroot.com" || location.Path != "/transfers/sell" {
		t.Fatalf("location: %s", rec.Header().Get("Location"))
	}
	return location.Query().Get("mp")
}

func TestPaymentCallbackOutcomes(t *testing.T) {
	t.Setenv("TRANSFERS_ENABLED", "admin")
	svc := &fakePaymentAccountService{}
	h := NewPaymentAccountHandler(svc, "")

	if got := callbackRedirect(t, h, "code=TG-1&state=sealed"); got != "connected" || svc.completed != [2]string{"TG-1", "sealed"} {
		t.Fatalf("conectada: %q %v", got, svc.completed)
	}
	svc.completed = [2]string{}
	if got := callbackRedirect(t, h, "error=access_denied&state=sealed"); got != "denied" || svc.completed[0] != "" {
		t.Fatalf("rechazó en Mercado Pago: %q", got)
	}
	if got := callbackRedirect(t, h, "state=sealed"); got != "error" {
		t.Fatalf("sin code: %q", got)
	}
	for err, want := range map[error]string{
		domain.ErrPaymentConnectInvalidState: "expired",
		&ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnauthorized, Op: "exchange_code"}: "expired",
		domain.ErrPaymentAccountInUse:            "taken",
		domain.ErrPaymentAccountHasOpenTransfers: "open_sales",
		errors.New("db down"):                    "error",
		&ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: "exchange_code"}: "error",
	} {
		svc.completeErr = err
		if got := callbackRedirect(t, h, "code=TG-1&state=sealed"); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
}

func TestPaymentCallbackUsesFrontendURL(t *testing.T) {
	t.Setenv("TRANSFERS_ENABLED", "admin")
	h := NewPaymentAccountHandler(&fakePaymentAccountService{}, " https://staging.example.com/ ")
	rec := httptest.NewRecorder()
	h.Callback(rec, httptest.NewRequest(http.MethodGet, "/v1/payments/mercadopago/callback?code=a&state=b", nil))
	if got := rec.Header().Get("Location"); got != "https://staging.example.com/transfers/sell?mp=connected" {
		t.Fatalf("location: %s", got)
	}
}

func TestPaymentCallbackWhenTransfersOffOrNotConfigured(t *testing.T) {
	t.Setenv("TRANSFERS_ENABLED", "false")
	svc := &fakePaymentAccountService{}
	rec := httptest.NewRecorder()
	NewPaymentAccountHandler(svc, "").Callback(rec, httptest.NewRequest(http.MethodGet, "/x?code=a&state=b", nil))
	if rec.Code != http.StatusNotFound || svc.completed[0] != "" {
		t.Fatalf("apagadas: %d", rec.Code)
	}

	t.Setenv("TRANSFERS_ENABLED", "admin")
	for name, h := range map[string]*PaymentAccountHandler{"sin service": NewPaymentAccountHandler(nil, ""), "nil": nil} {
		rec = httptest.NewRecorder()
		h.Callback(rec, httptest.NewRequest(http.MethodGet, "/x?code=a&state=b", nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
}

func withPaymentUser(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), UserIDKey, "user-1"))
}

func TestPaymentConnectAccountAndDisconnect(t *testing.T) {
	svc := &fakePaymentAccountService{view: domain.PaymentAccountView{Provider: "mercadopago", Connected: true, Status: "active", Country: "UY"}}
	h := NewPaymentAccountHandler(svc, "")

	rec := httptest.NewRecorder()
	h.Connect(rec, withPaymentUser(httptest.NewRequest(http.MethodGet, "/v1/payments/mercadopago/connect", nil)))
	var body map[string]string
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil || body["url"] != "https://auth.example.com/authorization?for=user-1" {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body)
	}

	rec = httptest.NewRecorder()
	h.Connect(rec, httptest.NewRequest(http.MethodGet, "/v1/payments/mercadopago/connect", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("sin sesión: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.Account(rec, withPaymentUser(httptest.NewRequest(http.MethodGet, "/v1/payments/mercadopago/account", nil)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"connected":true`) {
		t.Fatalf("account: %d %s", rec.Code, rec.Body)
	}

	rec = httptest.NewRecorder()
	h.Disconnect(rec, withPaymentUser(httptest.NewRequest(http.MethodDelete, "/v1/payments/mercadopago/account", nil)))
	if rec.Code != http.StatusNoContent || svc.disconnected != "user-1" {
		t.Fatalf("disconnect: %d", rec.Code)
	}

	svc.disconnectErr = domain.ErrPaymentAccountHasOpenTransfers
	rec = httptest.NewRecorder()
	h.Disconnect(rec, withPaymentUser(httptest.NewRequest(http.MethodDelete, "/v1/payments/mercadopago/account", nil)))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "open_transfers") {
		t.Fatalf("con ventas en curso: %d %s", rec.Code, rec.Body)
	}

	rec = httptest.NewRecorder()
	NewPaymentAccountHandler(nil, "").Connect(rec, withPaymentUser(httptest.NewRequest(http.MethodGet, "/x", nil)))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "payments_unavailable") {
		t.Fatalf("sin configurar: %d %s", rec.Code, rec.Body)
	}
}

// En el router: connect exige sesión, ADMIN (modo por defecto) y KYC; el callback anda sin sesión.
func TestPaymentAccountRoutes(t *testing.T) {
	t.Setenv("TRANSFERS_ENABLED", "admin")
	const unverifiedAdmin = "dddddddd-dddd-dddd-dddd-dddddddddddd"
	svc := &fakePaymentAccountService{}
	t.Setenv("JWT_SECRET", "afters-test-secret")
	router := NewRouter(RouterConfig{
		ViewerAccess: accessFake{
			adminUser:       {UserID: adminUser, Role: "ADMIN", IsKycVerified: true},
			unverifiedAdmin: {UserID: unverifiedAdmin, Role: "ADMIN"},
		},
		PaymentAccountHandler: NewPaymentAccountHandler(svc, ""),
	})

	get := func(path, user string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if user != "" {
			req.Header.Set("Authorization", "Bearer "+testJWT(t, user))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	if rec := get("/v1/payments/mercadopago/connect", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("connect sin sesión: %d", rec.Code)
	}
	if rec := get("/v1/payments/mercadopago/connect", unverifiedAdmin); rec.Code != http.StatusForbidden {
		t.Errorf("connect sin KYC: %d", rec.Code)
	}
	if rec := get("/v1/payments/mercadopago/connect", adminUser); rec.Code != http.StatusOK {
		t.Errorf("connect admin con KYC: %d %s", rec.Code, rec.Body)
	}
	if rec := get("/v1/payments/mercadopago/callback?code=a&state=b", ""); rec.Code != http.StatusSeeOther {
		t.Errorf("callback sin sesión: %d", rec.Code)
	}
}
