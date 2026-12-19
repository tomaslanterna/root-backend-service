// Package mercadopago implementa ports.PaymentProvider con Mercado Pago Split 1:1 (marketplace): el vendedor conecta
// su cuenta por OAuth y cada cobro se crea con su token, con la comisión de root como marketplace_fee. La plata entra
// directo a la cuenta del vendedor; root nunca la tiene.
//
// Configuración (variables de entorno, ver FromEnv):
//
//	MERCADOPAGO_CLIENT_ID      número de la aplicación de root en Mercado Pago
//	MERCADOPAGO_CLIENT_SECRET  secreto de la aplicación
//	MERCADOPAGO_REDIRECT_URI   callback de OAuth, idéntico al cargado en la aplicación (https)
//	MERCADOPAGO_TEST_MODE      "true" para credenciales de prueba (sandbox)
//
// Documentación: OAuth en /developers/es/docs/security/oauth, preferencias en
// /developers/es/reference/online-payments/checkout-pro-preferences y reembolsos en
// /developers/es/reference/online-payments/checkout-api-payments/create-refund.
package mercadopago

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"root-backend-service/internal/core/ports"
)

const (
	defaultAPIBaseURL  = "https://api.mercadopago.com"
	defaultAuthBaseURL = "https://auth.mercadopago.com"
	defaultTimeout     = 15 * time.Second
	maxResponseBytes   = 1 << 20
	maxErrorMessage    = 200
)

// ErrNotConfigured: faltan las credenciales de la aplicación de Mercado Pago.
var ErrNotConfigured = errors.New("mercadopago: MERCADOPAGO_CLIENT_ID, MERCADOPAGO_CLIENT_SECRET and MERCADOPAGO_REDIRECT_URI are required")

type Config struct {
	ClientID     string
	ClientSecret string
	RedirectURI  string
	// TestMode pide credenciales de prueba al conectar cuentas (test_token) y usa la página de pago de sandbox.
	TestMode    bool
	APIBaseURL  string
	AuthBaseURL string
	HTTPClient  *http.Client
	Now         func() time.Time
}

type Client struct {
	cfg  Config
	http *http.Client
	now  func() time.Time
}

var _ ports.PaymentProvider = (*Client)(nil)

// FromEnv arma el cliente con las variables de entorno. Sin credenciales devuelve ErrNotConfigured.
func FromEnv() (*Client, error) {
	testMode, _ := strconv.ParseBool(strings.TrimSpace(os.Getenv("MERCADOPAGO_TEST_MODE")))
	return New(Config{
		ClientID:     strings.TrimSpace(os.Getenv("MERCADOPAGO_CLIENT_ID")),
		ClientSecret: strings.TrimSpace(os.Getenv("MERCADOPAGO_CLIENT_SECRET")),
		RedirectURI:  strings.TrimSpace(os.Getenv("MERCADOPAGO_REDIRECT_URI")),
		TestMode:     testMode,
	})
}

func New(cfg Config) (*Client, error) {
	if cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.RedirectURI == "" {
		return nil, ErrNotConfigured
	}
	redirect, err := url.Parse(cfg.RedirectURI)
	if err != nil || redirect.Host == "" || (redirect.Scheme != "https" && !isLocalHost(redirect.Hostname())) {
		return nil, fmt.Errorf("mercadopago: MERCADOPAGO_REDIRECT_URI must be an absolute https URL")
	}
	if cfg.APIBaseURL == "" {
		cfg.APIBaseURL = defaultAPIBaseURL
	}
	if cfg.AuthBaseURL == "" {
		cfg.AuthBaseURL = defaultAuthBaseURL
	}
	cfg.APIBaseURL = strings.TrimRight(cfg.APIBaseURL, "/")
	cfg.AuthBaseURL = strings.TrimRight(cfg.AuthBaseURL, "/")
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{Timeout: defaultTimeout}
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Client{cfg: cfg, http: httpClient, now: now}, nil
}

func isLocalHost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// ---------------------------------------------------------------------------------------------------------------
// OAuth

func (c *Client) AuthorizeURL(state, codeChallenge string) (string, error) {
	if strings.TrimSpace(state) == "" || strings.TrimSpace(codeChallenge) == "" {
		return "", rejected("authorize", "state and code challenge are required")
	}
	q := url.Values{}
	q.Set("client_id", c.cfg.ClientID)
	q.Set("response_type", "code")
	q.Set("platform_id", "mp")
	q.Set("state", state)
	q.Set("redirect_uri", c.cfg.RedirectURI)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	return c.cfg.AuthBaseURL + "/authorization?" + q.Encode(), nil
}

type tokenResponse struct {
	AccessToken  string  `json:"access_token"`
	TokenType    string  `json:"token_type"`
	ExpiresIn    int64   `json:"expires_in"`
	Scope        string  `json:"scope"`
	UserID       flexID  `json:"user_id"`
	RefreshToken string  `json:"refresh_token"`
	LiveMode     bool    `json:"live_mode"`
	PublicKey    *string `json:"public_key"`
}

func (c *Client) ExchangeCode(ctx context.Context, code, codeVerifier string) (*ports.PaymentAccountTokens, error) {
	if strings.TrimSpace(code) == "" || strings.TrimSpace(codeVerifier) == "" {
		return nil, rejected("exchange_code", "code and code_verifier are required")
	}
	body := map[string]string{
		"client_id":     c.cfg.ClientID,
		"client_secret": c.cfg.ClientSecret,
		"grant_type":    "authorization_code",
		"code":          code,
		"redirect_uri":  c.cfg.RedirectURI,
		"code_verifier": codeVerifier,
	}
	if c.cfg.TestMode {
		body["test_token"] = "true"
	}
	return c.token(ctx, "exchange_code", body)
}

func (c *Client) RefreshToken(ctx context.Context, refreshToken string) (*ports.PaymentAccountTokens, error) {
	if strings.TrimSpace(refreshToken) == "" {
		return nil, rejected("refresh_token", "refresh token is required")
	}
	return c.token(ctx, "refresh_token", map[string]string{
		"client_id":     c.cfg.ClientID,
		"client_secret": c.cfg.ClientSecret,
		"grant_type":    "refresh_token",
		"refresh_token": refreshToken,
	})
}

func (c *Client) token(ctx context.Context, op string, body map[string]string) (*ports.PaymentAccountTokens, error) {
	var resp tokenResponse
	if _, err := c.do(ctx, op, http.MethodPost, "/oauth/token", "", "", body, &resp); err != nil {
		return nil, err
	}
	if resp.AccessToken == "" || resp.UserID == "" {
		return nil, &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: op, Message: "incomplete token response"}
	}
	tokens := &ports.PaymentAccountTokens{
		AccessToken:    resp.AccessToken,
		RefreshToken:   resp.RefreshToken,
		ProviderUserID: string(resp.UserID),
		Scope:          resp.Scope,
		LiveMode:       resp.LiveMode,
	}
	if resp.ExpiresIn > 0 {
		tokens.ExpiresAt = c.now().Add(time.Duration(resp.ExpiresIn) * time.Second)
	}
	return tokens, nil
}

// GetAccountInfo consulta GET /users/me con el token del vendedor: id, país y sitio de su cuenta.
func (c *Client) GetAccountInfo(ctx context.Context, accessToken string) (*ports.ProviderAccountInfo, error) {
	const op = "account_info"
	if accessToken == "" {
		return nil, rejected(op, "access token is required")
	}
	var resp struct {
		ID        flexID `json:"id"`
		CountryID string `json:"country_id"`
		SiteID    string `json:"site_id"`
	}
	if _, err := c.do(ctx, op, http.MethodGet, "/users/me", accessToken, "", nil, &resp); err != nil {
		return nil, err
	}
	if resp.ID == "" {
		return nil, &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: op, Message: "incomplete account response"}
	}
	return &ports.ProviderAccountInfo{ID: string(resp.ID), CountryID: resp.CountryID, SiteID: resp.SiteID}, nil
}

// ---------------------------------------------------------------------------------------------------------------
// Cobros

func (c *Client) CreateCheckout(ctx context.Context, sellerToken string, in ports.CheckoutInput) (*ports.Checkout, error) {
	const op = "create_checkout"
	if err := validateCheckout(sellerToken, in); err != nil {
		return nil, err
	}
	item := map[string]interface{}{
		"id":          in.ExternalReference,
		"title":       in.Title,
		"quantity":    1,
		"unit_price":  roundMoney(in.UnitPrice),
		"currency_id": in.Currency,
	}
	if in.Description != "" {
		item["description"] = in.Description
	}
	payload := map[string]interface{}{
		"items":                []map[string]interface{}{item},
		"marketplace_fee":      roundMoney(in.MarketplaceFee),
		"external_reference":   in.ExternalReference,
		"notification_url":     in.NotificationURL,
		"statement_descriptor": "ROOT",
	}
	backURLs := map[string]string{}
	for key, value := range map[string]string{"success": in.SuccessURL, "failure": in.FailureURL, "pending": in.PendingURL} {
		if value != "" {
			backURLs[key] = value
		}
	}
	if len(backURLs) > 0 {
		payload["back_urls"] = backURLs
		// Mercado Pago exige https en back_urls para volver solo a la app.
		if strings.HasPrefix(in.SuccessURL, "https://") {
			payload["auto_return"] = "approved"
		}
	}
	if !in.ExpiresAt.IsZero() {
		payload["expires"] = true
		payload["expiration_date_from"] = formatTime(c.now())
		payload["expiration_date_to"] = formatTime(in.ExpiresAt)
	}
	if len(in.Metadata) > 0 {
		payload["metadata"] = in.Metadata
	}
	if in.ExcludeCash {
		// Sin efectivo el pago se resuelve en el momento: aprobado o rechazado, nunca pendiente.
		payload["payment_methods"] = map[string]interface{}{
			"excluded_payment_types": []map[string]string{{"id": "ticket"}, {"id": "atm"}},
		}
		payload["binary_mode"] = true
	}

	var resp struct {
		ID               string `json:"id"`
		InitPoint        string `json:"init_point"`
		SandboxInitPoint string `json:"sandbox_init_point"`
	}
	if _, err := c.do(ctx, op, http.MethodPost, "/checkout/preferences", sellerToken, in.IdempotencyKey, payload, &resp); err != nil {
		return nil, err
	}
	initPoint := resp.InitPoint
	if c.cfg.TestMode && resp.SandboxInitPoint != "" {
		initPoint = resp.SandboxInitPoint
	}
	if resp.ID == "" || initPoint == "" {
		return nil, &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: op, Message: "incomplete preference response"}
	}
	return &ports.Checkout{PreferenceID: resp.ID, InitPoint: initPoint}, nil
}

func validateCheckout(sellerToken string, in ports.CheckoutInput) error {
	const op = "create_checkout"
	switch {
	case sellerToken == "":
		return rejected(op, "seller token is required")
	case in.ExternalReference == "" || in.Title == "":
		return rejected(op, "external reference and title are required")
	case in.Currency == "":
		return rejected(op, "currency is required")
	case !(in.UnitPrice > 0) || math.IsInf(in.UnitPrice, 0):
		return rejected(op, "unit price must be positive")
	case in.MarketplaceFee < 0 || math.IsNaN(in.MarketplaceFee) || roundMoney(in.MarketplaceFee) >= roundMoney(in.UnitPrice):
		return rejected(op, "marketplace fee must be at least 0 and lower than the price")
	case !strings.HasPrefix(in.NotificationURL, "https://"):
		return rejected(op, "notification url must be https")
	case in.IdempotencyKey == "":
		return rejected(op, "idempotency key is required")
	}
	return nil
}

// ---------------------------------------------------------------------------------------------------------------
// Pagos y reembolsos

var paymentIDPattern = regexp.MustCompile(`^[0-9]{1,30}$`)

type paymentResponse struct {
	ID                        flexID  `json:"id"`
	Status                    string  `json:"status"`
	StatusDetail              string  `json:"status_detail"`
	ExternalReference         string  `json:"external_reference"`
	TransactionAmount         float64 `json:"transaction_amount"`
	TransactionAmountRefunded float64 `json:"transaction_amount_refunded"`
	CurrencyID                string  `json:"currency_id"`
	CollectorID               flexID  `json:"collector_id"`
	Collector                 *struct {
		ID flexID `json:"id"`
	} `json:"collector"`
	LiveMode     bool    `json:"live_mode"`
	DateApproved *string `json:"date_approved"`
	FeeDetails   []struct {
		Type   string  `json:"type"`
		Amount float64 `json:"amount"`
	} `json:"fee_details"`
	Metadata map[string]interface{} `json:"metadata"`
}

// paymentPersonalFields son los datos de quien pagó que no se guardan con el pago (email, documento, tarjeta, ítems).
var paymentPersonalFields = []string{"payer", "card", "additional_info"}

// redactPayment saca de la respuesta los datos de quien pagó; si no se entiende, no guarda nada.
func redactPayment(raw json.RawMessage) json.RawMessage {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil
	}
	for _, key := range paymentPersonalFields {
		delete(fields, key)
	}
	redacted, err := json.Marshal(fields)
	if err != nil {
		return nil
	}
	return redacted
}

func (c *Client) GetPayment(ctx context.Context, sellerToken, paymentID string) (*ports.ProviderPayment, error) {
	const op = "get_payment"
	if sellerToken == "" {
		return nil, rejected(op, "seller token is required")
	}
	if !paymentIDPattern.MatchString(paymentID) {
		return nil, rejected(op, "invalid payment id")
	}
	var resp paymentResponse
	raw, err := c.do(ctx, op, http.MethodGet, "/v1/payments/"+paymentID, sellerToken, "", nil, &resp)
	if err != nil {
		return nil, err
	}
	if string(resp.ID) != paymentID {
		return nil, &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: op, Message: "payment id mismatch"}
	}
	payment := &ports.ProviderPayment{
		ID:                string(resp.ID),
		Status:            resp.Status,
		StatusDetail:      resp.StatusDetail,
		ExternalReference: resp.ExternalReference,
		Amount:            resp.TransactionAmount,
		AmountRefunded:    resp.TransactionAmountRefunded,
		Currency:          resp.CurrencyID,
		CollectorID:       string(resp.CollectorID),
		LiveMode:          resp.LiveMode,
		Raw:               redactPayment(raw),
	}
	if len(resp.Metadata) > 0 {
		payment.Metadata = make(map[string]string, len(resp.Metadata))
		for key, value := range resp.Metadata {
			if value != nil {
				payment.Metadata[key] = fmt.Sprint(value)
			}
		}
	}
	if payment.CollectorID == "" && resp.Collector != nil {
		payment.CollectorID = string(resp.Collector.ID)
	}
	for _, fee := range resp.FeeDetails {
		switch fee.Type {
		case "mercadopago_fee":
			payment.ProviderFee += fee.Amount
		case "application_fee":
			payment.MarketplaceFee += fee.Amount
		}
	}
	if resp.DateApproved != nil && *resp.DateApproved != "" {
		if approved, err := time.Parse(time.RFC3339Nano, *resp.DateApproved); err == nil {
			payment.ApprovedAt = &approved
		}
	}
	return payment, nil
}

func (c *Client) Refund(ctx context.Context, sellerToken, paymentID string, amount float64, idempotencyKey string) (*ports.ProviderRefund, error) {
	const op = "refund"
	switch {
	case sellerToken == "":
		return nil, rejected(op, "seller token is required")
	case !paymentIDPattern.MatchString(paymentID):
		return nil, rejected(op, "invalid payment id")
	case amount < 0 || math.IsNaN(amount) || math.IsInf(amount, 0):
		return nil, rejected(op, "refund amount must be positive, or 0 for a full refund")
	case idempotencyKey == "":
		return nil, rejected(op, "idempotency key is required")
	}
	body := map[string]interface{}{}
	if amount > 0 {
		body["amount"] = roundMoney(amount)
	}
	var resp struct {
		ID     flexID  `json:"id"`
		Amount float64 `json:"amount"`
		Status string  `json:"status"`
	}
	if _, err := c.do(ctx, op, http.MethodPost, "/v1/payments/"+paymentID+"/refunds", sellerToken, idempotencyKey, body, &resp); err != nil {
		return nil, err
	}
	if resp.ID == "" {
		return nil, &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: op, Message: "incomplete refund response"}
	}
	return &ports.ProviderRefund{ID: string(resp.ID), Amount: resp.Amount, Status: resp.Status}, nil
}

// externalReferencePattern: las external_reference de root son ids de transferencias (UUID).
var externalReferencePattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// searchLimit: una transferencia tiene pocos pagos (los intentos de una reserva); más que esto es para revisar a mano.
const searchLimit = 50

func (c *Client) SearchPayments(ctx context.Context, sellerToken, externalReference string) ([]ports.ProviderPaymentSummary, error) {
	const op = "search_payments"
	switch {
	case sellerToken == "":
		return nil, rejected(op, "seller token is required")
	case !externalReferencePattern.MatchString(externalReference):
		return nil, rejected(op, "invalid external reference")
	}
	query := url.Values{}
	query.Set("external_reference", externalReference)
	query.Set("sort", "date_created")
	query.Set("criteria", "desc")
	query.Set("limit", fmt.Sprint(searchLimit))
	var resp struct {
		Results []struct {
			ID                flexID `json:"id"`
			Status            string `json:"status"`
			ExternalReference string `json:"external_reference"`
		} `json:"results"`
	}
	if _, err := c.do(ctx, op, http.MethodGet, "/v1/payments/search?"+query.Encode(), sellerToken, "", nil, &resp); err != nil {
		return nil, err
	}
	payments := make([]ports.ProviderPaymentSummary, 0, len(resp.Results))
	for _, r := range resp.Results {
		// Mercado Pago filtra por la referencia; igual se descarta lo que no coincide.
		if r.ID == "" || r.ExternalReference != externalReference {
			continue
		}
		payments = append(payments, ports.ProviderPaymentSummary{ID: string(r.ID), Status: r.Status, ExternalReference: r.ExternalReference})
	}
	return payments, nil
}

// ---------------------------------------------------------------------------------------------------------------
// HTTP

// do manda el pedido y decodifica la respuesta en out. Devuelve el cuerpo crudo de una respuesta exitosa.
func (c *Client) do(ctx context.Context, op, method, path, bearer, idempotencyKey string, body, out interface{}) (json.RawMessage, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("mercadopago %s: encoding request: %w", op, err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.APIBaseURL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("mercadopago %s: %w", op, err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if idempotencyKey != "" {
		req.Header.Set("X-Idempotency-Key", idempotencyKey)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		// Sin detalle del error de red: puede traer la URL, pero nunca tokens; igual alcanza con el tipo.
		kind := "network error"
		if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
			kind = "timeout"
		} else if errors.Is(err, context.Canceled) {
			kind = "canceled"
		}
		return nil, &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: op, Message: kind}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: op, StatusCode: resp.StatusCode, Message: "reading response"}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, providerError(op, resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderUnavailable, Op: op, StatusCode: resp.StatusCode, Message: "invalid response body"}
		}
	}
	return raw, nil
}

func isTimeout(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.As(err, &timeout) && timeout.Timeout()
}

// providerError traduce una respuesta de error de Mercado Pago. Los cuerpos son como
// {"message":"...","error":"bad_request","status":400,"cause":[{"code":2063,"description":"..."}]} y, en OAuth,
// {"error":"invalid_grant","error_description":"..."}.
func providerError(op string, status int, raw []byte) error {
	var body struct {
		Message          string `json:"message"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
		Cause            []struct {
			Code        flexID `json:"code"`
			Description string `json:"description"`
		} `json:"cause"`
	}
	_ = json.Unmarshal(raw, &body)
	code := body.Error
	message := body.Message
	if message == "" {
		message = body.ErrorDescription
	}
	if len(body.Cause) > 0 {
		if body.Cause[0].Code != "" {
			code = string(body.Cause[0].Code)
		}
		if body.Cause[0].Description != "" {
			message = body.Cause[0].Description
		}
	}
	if len(message) > maxErrorMessage {
		message = message[:maxErrorMessage]
	}

	kind := ports.ErrPaymentProviderRejected
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		kind = ports.ErrPaymentProviderUnauthorized
	case status == http.StatusNotFound:
		kind = ports.ErrPaymentProviderNotFound
	case status == http.StatusTooManyRequests || status >= 500:
		kind = ports.ErrPaymentProviderUnavailable
	case body.Error == "invalid_grant":
		// Code o refresh token vencido, usado o revocado: hay que volver a conectar la cuenta.
		kind = ports.ErrPaymentProviderUnauthorized
	}
	return &ports.PaymentProviderError{Kind: kind, Op: op, StatusCode: status, Code: code, Message: message}
}

func rejected(op, message string) error {
	return &ports.PaymentProviderError{Kind: ports.ErrPaymentProviderRejected, Op: op, Message: message}
}

// flexID acepta un id que Mercado Pago manda como número o como texto.
type flexID string

func (f *flexID) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*f = ""
		return nil
	}
	var text string
	if err := json.Unmarshal(data, &text); err == nil {
		*f = flexID(text)
		return nil
	}
	var number json.Number
	if err := json.Unmarshal(data, &number); err != nil {
		return err
	}
	*f = flexID(number.String())
	return nil
}

func roundMoney(amount float64) float64 {
	return math.Round(amount*100) / 100
}

func formatTime(t time.Time) string {
	return t.Format("2006-01-02T15:04:05.000-07:00")
}
