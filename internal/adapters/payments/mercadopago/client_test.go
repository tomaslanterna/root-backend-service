package mercadopago

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/ports"
)

var fixedNow = time.Date(2026, 12, 18, 20, 0, 0, 0, time.UTC)

type recorded struct {
	url    string
	method string
	path   string
	query  url.Values
	header http.Header
	body   map[string]interface{}
}

// fakeMP levanta un Mercado Pago falso que responde status y body, y guarda el último pedido.
func fakeMP(t *testing.T, status int, body string) (*Client, *recorded) {
	t.Helper()
	rec := &recorded{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.method, rec.path, rec.query, rec.header = r.Method, r.URL.Path, r.URL.Query(), r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		rec.body = nil
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &rec.body); err != nil {
				t.Errorf("request body is not JSON: %s", raw)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	rec.url = server.URL
	return newTestClient(t, server.URL, false), rec
}

func newTestClient(t *testing.T, apiURL string, testMode bool) *Client {
	t.Helper()
	client, err := New(Config{
		ClientID: "app-123", ClientSecret: "app-secret", RedirectURI: "https://api.example.com/v1/payments/mercadopago/callback",
		APIBaseURL: apiURL, AuthBaseURL: "https://auth.example.com", TestMode: testMode,
		HTTPClient: &http.Client{Timeout: 2 * time.Second}, Now: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func assertKind(t *testing.T, err, kind error) *ports.PaymentProviderError {
	t.Helper()
	if !errors.Is(err, kind) {
		t.Fatalf("error = %v, want %v", err, kind)
	}
	var providerErr *ports.PaymentProviderError
	if !errors.As(err, &providerErr) {
		t.Fatalf("error %T is not a *PaymentProviderError", err)
	}
	return providerErr
}

func validCheckout() ports.CheckoutInput {
	return ports.CheckoutInput{
		ExternalReference: "transfer-1", Title: "Entrada para Fiesta", UnitPrice: 1200.005, Currency: "UYU",
		MarketplaceFee: 96, NotificationURL: "https://api.example.com/v1/webhooks/mercadopago",
		SuccessURL: "https://www.example.com/transfers/transfer-1?status=success",
		FailureURL: "https://www.example.com/transfers/transfer-1?status=failure",
		ExpiresAt:  fixedNow.Add(15 * time.Minute), ExcludeCash: true, IdempotencyKey: "checkout-transfer-1-1",
		Metadata: map[string]string{"buyer_id": "buyer-1"},
	}
}

func TestNewRequiresConfig(t *testing.T) {
	if _, err := New(Config{ClientID: "x", ClientSecret: "y"}); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("sin redirect: %v", err)
	}
	if _, err := New(Config{ClientID: "x", ClientSecret: "y", RedirectURI: "http://api.example.com/cb"}); err == nil {
		t.Fatal("un redirect http fuera de localhost no debería aceptarse")
	}
	if _, err := New(Config{ClientID: "x", ClientSecret: "y", RedirectURI: "http://localhost:8080/cb"}); err != nil {
		t.Fatalf("localhost en desarrollo: %v", err)
	}
	t.Setenv("MERCADOPAGO_CLIENT_ID", "")
	if _, err := FromEnv(); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("FromEnv sin variables: %v", err)
	}
}

func TestAuthorizeURL(t *testing.T) {
	client := newTestClient(t, "https://api.example.com", false)
	authURL, err := client.AuthorizeURL("signed-state", "the-challenge")
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Host != "auth.example.com" || parsed.Path != "/authorization" {
		t.Fatalf("url inesperada: %s", authURL)
	}
	q := parsed.Query()
	for key, want := range map[string]string{
		"client_id": "app-123", "response_type": "code", "platform_id": "mp", "state": "signed-state",
		"redirect_uri":   "https://api.example.com/v1/payments/mercadopago/callback",
		"code_challenge": "the-challenge", "code_challenge_method": "S256",
	} {
		if got := q.Get(key); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	for _, args := range [][2]string{{" ", "c"}, {"s", ""}} {
		if _, err := client.AuthorizeURL(args[0], args[1]); !errors.Is(err, ports.ErrPaymentProviderRejected) {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestGetAccountInfo(t *testing.T) {
	client, rec := fakeMP(t, http.StatusOK, `{"id":241983636,"nickname":"VENDEDOR","country_id":"UY","site_id":"MLU"}`)
	info, err := client.GetAccountInfo(context.Background(), "APP_USR-seller")
	if err != nil {
		t.Fatal(err)
	}
	if rec.method != http.MethodGet || rec.path != "/users/me" || rec.header.Get("Authorization") != "Bearer APP_USR-seller" {
		t.Fatalf("pedido: %s %s", rec.method, rec.path)
	}
	if *info != (ports.ProviderAccountInfo{ID: "241983636", CountryID: "UY", SiteID: "MLU"}) {
		t.Fatalf("info = %+v", info)
	}
	client, _ = fakeMP(t, http.StatusUnauthorized, `{"message":"invalid_token"}`)
	_, err = client.GetAccountInfo(context.Background(), "APP_USR-old")
	assertKind(t, err, ports.ErrPaymentProviderUnauthorized)
}

func TestExchangeCode(t *testing.T) {
	client, rec := fakeMP(t, http.StatusOK, `{"access_token":"APP_USR-seller","token_type":"bearer","expires_in":15552000,
		"scope":"offline_access read write","user_id":241983636,"refresh_token":"TG-refresh","live_mode":true}`)
	tokens, err := client.ExchangeCode(context.Background(), "TG-code", "the-verifier")
	if err != nil {
		t.Fatal(err)
	}
	if rec.method != http.MethodPost || rec.path != "/oauth/token" || rec.header.Get("Authorization") != "" {
		t.Fatalf("pedido inesperado: %s %s %v", rec.method, rec.path, rec.header)
	}
	for key, want := range map[string]string{
		"client_id": "app-123", "client_secret": "app-secret", "grant_type": "authorization_code", "code": "TG-code",
		"code_verifier": "the-verifier", "redirect_uri": "https://api.example.com/v1/payments/mercadopago/callback",
	} {
		if rec.body[key] != want {
			t.Errorf("%s = %v, want %q", key, rec.body[key], want)
		}
	}
	if _, ok := rec.body["test_token"]; ok {
		t.Error("test_token solo en modo prueba")
	}
	want := ports.PaymentAccountTokens{AccessToken: "APP_USR-seller", RefreshToken: "TG-refresh", ProviderUserID: "241983636",
		Scope: "offline_access read write", LiveMode: true, ExpiresAt: fixedNow.Add(180 * 24 * time.Hour)}
	if *tokens != want {
		t.Fatalf("tokens = %+v, want %+v", *tokens, want)
	}
}

func TestExchangeCodeInTestMode(t *testing.T) {
	_, rec := fakeMP(t, http.StatusOK, `{"access_token":"TEST-seller","user_id":"1","expires_in":10}`)
	client := newTestClient(t, rec.url, true)
	if _, err := client.ExchangeCode(context.Background(), "code", "verifier"); err != nil {
		t.Fatal(err)
	}
	if rec.body["test_token"] != "true" {
		t.Fatalf("test_token = %v", rec.body["test_token"])
	}
}

func TestExchangeCodeInvalidGrantMeansReconnect(t *testing.T) {
	client, _ := fakeMP(t, http.StatusBadRequest, `{"error":"invalid_grant","error_description":"code expired","status":400}`)
	_, err := client.ExchangeCode(context.Background(), "old", "verifier")
	providerErr := assertKind(t, err, ports.ErrPaymentProviderUnauthorized)
	if providerErr.Code != "invalid_grant" || providerErr.StatusCode != 400 {
		t.Fatalf("detalle: %+v", providerErr)
	}
}

func TestExchangeCodeIncompleteResponse(t *testing.T) {
	client, _ := fakeMP(t, http.StatusOK, `{"access_token":"APP_USR-x"}`)
	_, err := client.ExchangeCode(context.Background(), "code", "verifier")
	assertKind(t, err, ports.ErrPaymentProviderUnavailable)
}

func TestRefreshToken(t *testing.T) {
	client, rec := fakeMP(t, http.StatusOK, `{"access_token":"APP_USR-new","refresh_token":"TG-new","user_id":7,"expires_in":15552000}`)
	tokens, err := client.RefreshToken(context.Background(), "TG-old")
	if err != nil {
		t.Fatal(err)
	}
	if rec.body["grant_type"] != "refresh_token" || rec.body["refresh_token"] != "TG-old" || rec.body["code"] != nil {
		t.Fatalf("body: %v", rec.body)
	}
	if tokens.RefreshToken != "TG-new" || tokens.AccessToken != "APP_USR-new" {
		t.Fatalf("hay que devolver el refresh token nuevo: %+v", tokens)
	}
	if _, err := client.RefreshToken(context.Background(), ""); !errors.Is(err, ports.ErrPaymentProviderRejected) {
		t.Fatalf("sin refresh token: %v", err)
	}
}

func TestCreateCheckout(t *testing.T) {
	client, rec := fakeMP(t, http.StatusCreated, `{"id":"pref-1","init_point":"https://mp/checkout?pref=1","sandbox_init_point":"https://sandbox/checkout"}`)
	checkout, err := client.CreateCheckout(context.Background(), "APP_USR-seller", validCheckout())
	if err != nil {
		t.Fatal(err)
	}
	if checkout.PreferenceID != "pref-1" || checkout.InitPoint != "https://mp/checkout?pref=1" {
		t.Fatalf("checkout = %+v", checkout)
	}
	if rec.path != "/checkout/preferences" || rec.header.Get("Authorization") != "Bearer APP_USR-seller" ||
		rec.header.Get("X-Idempotency-Key") != "checkout-transfer-1-1" {
		t.Fatalf("pedido: %s %v", rec.path, rec.header)
	}
	body := rec.body
	if body["marketplace_fee"] != 96.0 || body["external_reference"] != "transfer-1" || body["binary_mode"] != true ||
		body["auto_return"] != "approved" || body["expires"] != true ||
		body["notification_url"] != "https://api.example.com/v1/webhooks/mercadopago" {
		t.Fatalf("body: %v", body)
	}
	if body["expiration_date_to"] != "2026-12-18T20:15:00.000+00:00" || body["expiration_date_from"] != "2026-12-18T20:00:00.000+00:00" {
		t.Fatalf("vencimiento: %v / %v", body["expiration_date_from"], body["expiration_date_to"])
	}
	items := body["items"].([]interface{})
	item := items[0].(map[string]interface{})
	if len(items) != 1 || item["unit_price"] != 1200.01 || item["currency_id"] != "UYU" || item["quantity"] != 1.0 {
		t.Fatalf("item: %v", item)
	}
	excluded := body["payment_methods"].(map[string]interface{})["excluded_payment_types"].([]interface{})
	if len(excluded) != 2 {
		t.Fatalf("efectivo excluido: %v", excluded)
	}
	backURLs := body["back_urls"].(map[string]interface{})
	if _, ok := backURLs["pending"]; ok || backURLs["success"] == nil {
		t.Fatalf("back_urls: %v", backURLs)
	}
	if metadata, _ := body["metadata"].(map[string]interface{}); metadata["buyer_id"] != "buyer-1" {
		t.Fatalf("metadata: %v", body["metadata"])
	}
}

func TestCreateCheckoutSandboxUsesSandboxPage(t *testing.T) {
	_, rec := fakeMP(t, http.StatusCreated, `{"id":"pref-1","init_point":"https://mp/live","sandbox_init_point":"https://mp/sandbox"}`)
	client := newTestClient(t, rec.url, true)
	checkout, err := client.CreateCheckout(context.Background(), "TEST-seller", validCheckout())
	if err != nil || checkout.InitPoint != "https://mp/sandbox" {
		t.Fatalf("checkout = %+v, %v", checkout, err)
	}
}

func TestCreateCheckoutValidatesBeforeCalling(t *testing.T) {
	client, rec := fakeMP(t, http.StatusCreated, `{}`)
	cases := map[string]func(*ports.CheckoutInput){
		"precio cero":       func(in *ports.CheckoutInput) { in.UnitPrice = 0 },
		"comisión negativa": func(in *ports.CheckoutInput) { in.MarketplaceFee = -1 },
		"comisión = precio": func(in *ports.CheckoutInput) { in.MarketplaceFee = in.UnitPrice },
		"sin moneda":        func(in *ports.CheckoutInput) { in.Currency = "" },
		"sin referencia":    func(in *ports.CheckoutInput) { in.ExternalReference = "" },
		"webhook http":      func(in *ports.CheckoutInput) { in.NotificationURL = "http://api.example.com/hook" },
		"sin idempotencia":  func(in *ports.CheckoutInput) { in.IdempotencyKey = "" },
	}
	for name, mutate := range cases {
		in := validCheckout()
		mutate(&in)
		if _, err := client.CreateCheckout(context.Background(), "APP_USR-seller", in); !errors.Is(err, ports.ErrPaymentProviderRejected) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := client.CreateCheckout(context.Background(), "", validCheckout()); !errors.Is(err, ports.ErrPaymentProviderRejected) {
		t.Errorf("sin token: %v", err)
	}
	if rec.method != "" {
		t.Fatalf("no debería llamar a Mercado Pago con datos inválidos: %s %s", rec.method, rec.path)
	}
}

func TestErrorsByStatus(t *testing.T) {
	cases := []struct {
		status int
		body   string
		kind   error
		code   string
	}{
		{http.StatusUnauthorized, `{"message":"invalid access token","error":"unauthorized","status":401}`, ports.ErrPaymentProviderUnauthorized, "unauthorized"},
		{http.StatusForbidden, `{}`, ports.ErrPaymentProviderUnauthorized, ""},
		{http.StatusNotFound, `{"message":"Payment not found","cause":[{"code":2000,"description":"Payment not found"}]}`, ports.ErrPaymentProviderNotFound, "2000"},
		{http.StatusBadRequest, `{"message":"bad","error":"bad_request","cause":[{"code":"invalid_marketplace_fee","description":"marketplace_fee must not be greater than total amount"}]}`,
			ports.ErrPaymentProviderRejected, "invalid_marketplace_fee"},
		{http.StatusTooManyRequests, `{"error":"local_rate_limited"}`, ports.ErrPaymentProviderUnavailable, "local_rate_limited"},
		{http.StatusInternalServerError, `<html>oops</html>`, ports.ErrPaymentProviderUnavailable, ""},
		{http.StatusBadGateway, ``, ports.ErrPaymentProviderUnavailable, ""},
	}
	for _, tc := range cases {
		client, _ := fakeMP(t, tc.status, tc.body)
		_, err := client.GetPayment(context.Background(), "APP_USR-secret-token", "123")
		providerErr := assertKind(t, err, tc.kind)
		if providerErr.StatusCode != tc.status || providerErr.Code != tc.code {
			t.Errorf("status %d: %+v", tc.status, providerErr)
		}
		if strings.Contains(err.Error(), "APP_USR-secret-token") {
			t.Errorf("el error no puede traer el token: %v", err)
		}
	}
}

func TestErrorMessageIsTruncated(t *testing.T) {
	client, _ := fakeMP(t, http.StatusBadRequest, `{"message":"`+strings.Repeat("x", 5000)+`"}`)
	_, err := client.GetPayment(context.Background(), "APP_USR-seller", "123")
	if providerErr := assertKind(t, err, ports.ErrPaymentProviderRejected); len(providerErr.Message) > maxErrorMessage {
		t.Fatalf("mensaje de %d caracteres", len(providerErr.Message))
	}
}

func TestTimeoutIsUnavailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	t.Cleanup(server.Close)
	client := newTestClient(t, server.URL, false)
	client.http = &http.Client{Timeout: 50 * time.Millisecond}
	_, err := client.GetPayment(context.Background(), "APP_USR-seller", "123")
	if providerErr := assertKind(t, err, ports.ErrPaymentProviderUnavailable); providerErr.Message != "timeout" {
		t.Fatalf("detalle: %+v", providerErr)
	}
}

func TestInvalidJSONIsUnavailable(t *testing.T) {
	client, _ := fakeMP(t, http.StatusOK, `not json`)
	_, err := client.GetPayment(context.Background(), "APP_USR-seller", "123")
	assertKind(t, err, ports.ErrPaymentProviderUnavailable)
}

func TestGetPayment(t *testing.T) {
	client, rec := fakeMP(t, http.StatusOK, `{"id":123,"status":"approved","status_detail":"accredited","external_reference":"transfer-1",
		"transaction_amount":1200,"transaction_amount_refunded":0,"currency_id":"UYU","collector_id":555,"live_mode":true,
		"date_approved":"2026-12-18T17:01:02.000-03:00",
		"fee_details":[{"type":"mercadopago_fee","amount":72.5,"fee_payer":"collector"},{"type":"application_fee","amount":96,"fee_payer":"collector"}],
		"metadata":{"buyer_id":"buyer-1","attempt":2},"payer":{"email":"someone@example.com"},"card":{"last_four_digits":"1234"}}`)
	payment, err := client.GetPayment(context.Background(), "APP_USR-seller", "123")
	if err != nil {
		t.Fatal(err)
	}
	if rec.method != http.MethodGet || rec.path != "/v1/payments/123" || rec.header.Get("Authorization") != "Bearer APP_USR-seller" {
		t.Fatalf("pedido: %s %s", rec.method, rec.path)
	}
	if payment.ID != "123" || payment.Status != ports.PaymentStatusApproved || payment.ExternalReference != "transfer-1" ||
		payment.Amount != 1200 || payment.Currency != "UYU" || payment.CollectorID != "555" || !payment.LiveMode ||
		payment.ProviderFee != 72.5 || payment.MarketplaceFee != 96 {
		t.Fatalf("payment = %+v", payment)
	}
	if payment.ApprovedAt == nil || !payment.ApprovedAt.Equal(time.Date(2026, 12, 18, 20, 1, 2, 0, time.UTC)) {
		t.Fatalf("approved_at = %v", payment.ApprovedAt)
	}
	if !json.Valid(payment.Raw) {
		t.Fatal("raw tiene que ser el JSON de la respuesta")
	}
	if strings.Contains(string(payment.Raw), "someone@example.com") || strings.Contains(string(payment.Raw), "1234") ||
		!strings.Contains(string(payment.Raw), `"status":"approved"`) {
		t.Fatalf("raw sin los datos de quien pagó: %s", payment.Raw)
	}
	if payment.Metadata["buyer_id"] != "buyer-1" || payment.Metadata["attempt"] != "2" {
		t.Fatalf("metadata = %v", payment.Metadata)
	}
}

func TestGetPaymentCollectorObjectAndMismatch(t *testing.T) {
	client, _ := fakeMP(t, http.StatusOK, `{"id":"123","status":"pending","collector":{"id":"777"},"date_approved":null}`)
	payment, err := client.GetPayment(context.Background(), "APP_USR-seller", "123")
	if err != nil || payment.CollectorID != "777" || payment.ApprovedAt != nil {
		t.Fatalf("payment = %+v, %v", payment, err)
	}
	client, _ = fakeMP(t, http.StatusOK, `{"id":999,"status":"approved"}`)
	_, err = client.GetPayment(context.Background(), "APP_USR-seller", "123")
	assertKind(t, err, ports.ErrPaymentProviderUnavailable)
}

func TestGetPaymentRejectsBadIDs(t *testing.T) {
	client, rec := fakeMP(t, http.StatusOK, `{}`)
	for _, id := range []string{"", "12a", "../oauth/token", "1/refunds", strings.Repeat("9", 31)} {
		if _, err := client.GetPayment(context.Background(), "APP_USR-seller", id); !errors.Is(err, ports.ErrPaymentProviderRejected) {
			t.Errorf("id %q: %v", id, err)
		}
	}
	if rec.method != "" {
		t.Fatal("no debería llamar con un id inválido")
	}
}

func TestRefund(t *testing.T) {
	client, rec := fakeMP(t, http.StatusCreated, `{"id":9001,"payment_id":123,"amount":1200,"status":"approved"}`)
	refund, err := client.Refund(context.Background(), "APP_USR-seller", "123", 0, "refund-transfer-1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.method != http.MethodPost || rec.path != "/v1/payments/123/refunds" || rec.header.Get("X-Idempotency-Key") != "refund-transfer-1" ||
		rec.header.Get("Authorization") != "Bearer APP_USR-seller" {
		t.Fatalf("pedido: %s %s %v", rec.method, rec.path, rec.header)
	}
	if _, ok := rec.body["amount"]; ok {
		t.Fatalf("un reembolso total va sin amount: %v", rec.body)
	}
	if refund.ID != "9001" || refund.Status != "approved" || refund.Amount != 1200 {
		t.Fatalf("refund = %+v", refund)
	}

	if _, err := client.Refund(context.Background(), "APP_USR-seller", "123", 300.333, "refund-partial"); err != nil {
		t.Fatal(err)
	}
	if rec.body["amount"] != 300.33 {
		t.Fatalf("parcial: %v", rec.body)
	}
}

func TestRefundValidates(t *testing.T) {
	client, rec := fakeMP(t, http.StatusCreated, `{"id":1}`)
	for name, call := range map[string]func() error{
		"sin token":        func() error { _, err := client.Refund(context.Background(), "", "123", 0, "k"); return err },
		"id inválido":      func() error { _, err := client.Refund(context.Background(), "t", "abc", 0, "k"); return err },
		"monto negativo":   func() error { _, err := client.Refund(context.Background(), "t", "123", -5, "k"); return err },
		"sin idempotencia": func() error { _, err := client.Refund(context.Background(), "t", "123", 0, ""); return err },
	} {
		if err := call(); !errors.Is(err, ports.ErrPaymentProviderRejected) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if rec.method != "" {
		t.Fatal("no debería llamar con datos inválidos")
	}
}

func TestRefundTooOld(t *testing.T) {
	client, _ := fakeMP(t, http.StatusBadRequest, `{"message":"Payment too old to be refunded","cause":[{"code":2024,"description":"Payment too old to be refunded"}]}`)
	_, err := client.Refund(context.Background(), "APP_USR-seller", "123", 0, "k")
	if providerErr := assertKind(t, err, ports.ErrPaymentProviderRejected); providerErr.Code != "2024" {
		t.Fatalf("detalle: %+v", providerErr)
	}
}

func TestSearchPayments(t *testing.T) {
	client, rec := fakeMP(t, http.StatusOK, `{"paging":{"total":3},"results":[
		{"id":123,"status":"approved","external_reference":"t-1"},
		{"id":"124","status":"rejected","external_reference":"t-1"},
		{"id":125,"status":"approved","external_reference":"otra"}]}`)
	payments, err := client.SearchPayments(context.Background(), "APP_USR-seller", "t-1")
	if err != nil {
		t.Fatal(err)
	}
	if rec.method != http.MethodGet || rec.path != "/v1/payments/search" || rec.query.Get("external_reference") != "t-1" ||
		rec.header.Get("Authorization") != "Bearer APP_USR-seller" {
		t.Fatalf("pedido: %s %s %v", rec.method, rec.path, rec.query)
	}
	want := []ports.ProviderPaymentSummary{{ID: "123", Status: "approved", ExternalReference: "t-1"}, {ID: "124", Status: "rejected", ExternalReference: "t-1"}}
	if len(payments) != 2 || payments[0] != want[0] || payments[1] != want[1] {
		t.Fatalf("pagos = %+v", payments)
	}
}

func TestSearchPaymentsValidates(t *testing.T) {
	client, rec := fakeMP(t, http.StatusOK, `{"results":[]}`)
	for _, ref := range []string{"", "t-1&collector.id=9", strings.Repeat("a", 65)} {
		if _, err := client.SearchPayments(context.Background(), "APP_USR-seller", ref); !errors.Is(err, ports.ErrPaymentProviderRejected) {
			t.Errorf("%q: %v", ref, err)
		}
	}
	if _, err := client.SearchPayments(context.Background(), "", "t-1"); !errors.Is(err, ports.ErrPaymentProviderRejected) {
		t.Errorf("sin token: %v", err)
	}
	if rec.method != "" {
		t.Fatal("no debería llamar con datos inválidos")
	}
}
