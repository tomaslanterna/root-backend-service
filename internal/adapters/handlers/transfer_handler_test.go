package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"root-backend-service/internal/core/domain"
)

// Tests de los endpoints de transferencias de entradas (/v1/transfers) y del webhook de MercadoPago.

type fakeTransferService struct {
	createCalls []struct {
		sellerID string
		input    domain.PublishTransferInput
	}
	createErr     error
	listStatus    *string
	listViewer    string
	startDealErr  error
	startDealArgs []string
	getErr        error
	updateErr     error
	updateArgs    []interface{}
	payInitPoint  string
	payErr        error
	webhookCalls  [][2]string
	webhookErr    error
}

func (f *fakeTransferService) PublishTransfer(_ context.Context, sellerID string, in domain.PublishTransferInput) (*domain.Transfer, error) {
	f.createCalls = append(f.createCalls, struct {
		sellerID string
		input    domain.PublishTransferInput
	}{sellerID, in})
	if f.createErr != nil {
		return nil, f.createErr
	}
	return &domain.Transfer{ID: "t1", EventID: in.EventID, SellerID: sellerID, PriceAgreed: in.Price, Status: domain.TransferStatusAvailable}, nil
}

func (f *fakeTransferService) GetTransfer(_ context.Context, transferID, userID string) (*domain.Transfer, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return &domain.Transfer{ID: transferID, SellerID: userID}, nil
}

func (f *fakeTransferService) UpdateTransferStatus(_ context.Context, transferID, userID string, status domain.TransferStatus, ticketURL *string) error {
	f.updateArgs = []interface{}{transferID, userID, status, ticketURL}
	return f.updateErr
}

func (f *fakeTransferService) StartDeal(_ context.Context, transferID, buyerID string) error {
	f.startDealArgs = []string{transferID, buyerID}
	return f.startDealErr
}

func (f *fakeTransferService) GetTransfers(_ context.Context, status *string, viewerID string) ([]domain.Transfer, error) {
	f.listStatus, f.listViewer = status, viewerID
	return []domain.Transfer{}, nil
}

func (f *fakeTransferService) CreatePaymentPreference(_ context.Context, transferID, buyerID string) (string, error) {
	return f.payInitPoint, f.payErr
}

func (f *fakeTransferService) HandleMercadoPagoWebhook(_ context.Context, topic, id string) error {
	f.webhookCalls = append(f.webhookCalls, [2]string{topic, id})
	return f.webhookErr
}

func transferRequest(method, target, body, userID, transferID string) *http.Request {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	ctx := req.Context()
	if transferID != "" {
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("id", transferID)
		ctx = context.WithValue(ctx, chi.RouteCtxKey, rctx)
	}
	if userID != "" {
		ctx = context.WithValue(ctx, UserIDKey, userID)
	}
	return req.WithContext(ctx)
}

func TestTransferHandlerCreateUsesSessionUserAsSeller(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).CreateTransfer(rec, transferRequest(http.MethodPost, "/v1/transfers",
		`{"event_id":"e1","price":1200,"ticket_tier_name":"General","ticketera":"redtickets","delivery_method":"nominal","proof_file_key":"k","seller_id":"someone-else"}`, "seller-1", ""))

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	want := domain.PublishTransferInput{EventID: "e1", TicketTierName: "General", Price: 1200, Ticketera: "redtickets", DeliveryMethod: "nominal", ProofFileKey: "k"}
	if len(svc.createCalls) != 1 || svc.createCalls[0].sellerID != "seller-1" || svc.createCalls[0].input != want {
		t.Fatalf("CreateTransfer recibió %+v", svc.createCalls)
	}
}

func TestTransferHandlerCreateRejectsInvalidJSON(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).CreateTransfer(rec, transferRequest(http.MethodPost, "/v1/transfers", `{`, "seller-1", ""))
	if rec.Code != http.StatusBadRequest || len(svc.createCalls) != 0 {
		t.Fatalf("status = %d, llamadas = %d", rec.Code, len(svc.createCalls))
	}
}

func TestTransferHandlerListPassesStatusFilter(t *testing.T) {
	for _, tc := range []struct {
		target string
		want   *string
	}{
		{"/v1/transfers", nil},
		{"/v1/transfers?status=AVAILABLE", strPtrHandler("AVAILABLE")},
	} {
		svc := &fakeTransferService{}
		rec := httptest.NewRecorder()
		NewTransferHandler(svc).GetTransfers(rec, transferRequest(http.MethodGet, tc.target, "", "user-1", ""))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", tc.target, rec.Code)
		}
		if (tc.want == nil) != (svc.listStatus == nil) || (tc.want != nil && *svc.listStatus != *tc.want) {
			t.Fatalf("%s: filtro = %v", tc.target, svc.listStatus)
		}
		if svc.listViewer != "user-1" {
			t.Fatalf("%s: el listado debería saber quién mira (vino %q)", tc.target, svc.listViewer)
		}
	}
}

func strPtrHandler(s string) *string { return &s }

func TestTransferHandlerStartDealStatusCodes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"ok", nil, http.StatusOK},
		{"no disponible", errors.New("transfer is not available"), http.StatusConflict},
		{"comprarse a sí mismo", fmt.Errorf("%w: cannot buy your own transfer", domain.ErrTransferInvalidInput), http.StatusBadRequest},
		{"falla interna", errors.New("db down"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &fakeTransferService{startDealErr: tc.err}
			rec := httptest.NewRecorder()
			NewTransferHandler(svc).StartDeal(rec, transferRequest(http.MethodPost, "/v1/transfers/t1/start-deal", "", "buyer-1", "t1"))
			if rec.Code != tc.want {
				t.Fatalf("status = %d, se esperaba %d", rec.Code, tc.want)
			}
			if len(svc.startDealArgs) != 2 || svc.startDealArgs[0] != "t1" || svc.startDealArgs[1] != "buyer-1" {
				t.Fatalf("StartDeal recibió %v", svc.startDealArgs)
			}
		})
	}
}

func TestTransferHandlerGetHidesUnauthorizedAsNotFound(t *testing.T) {
	svc := &fakeTransferService{getErr: domain.ErrTransferForbidden}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).GetTransfer(rec, transferRequest(http.MethodGet, "/v1/transfers/t1", "", "stranger", "t1"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestTransferHandlerUpdateStatusForwardsStatusAndTicket(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).UpdateStatus(rec, transferRequest(http.MethodPatch, "/v1/transfers/t1/status",
		`{"status":"TICKET_SENT","ticket_file_url":"https://example.com/t.pdf"}`, "seller-1", "t1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	ticket, _ := svc.updateArgs[3].(*string)
	if svc.updateArgs[0] != "t1" || svc.updateArgs[1] != "seller-1" || svc.updateArgs[2] != domain.TransferStatusTicketSent ||
		ticket == nil || *ticket != "https://example.com/t.pdf" {
		t.Fatalf("UpdateTransferStatus recibió %v", svc.updateArgs)
	}
}

func TestTransferHandlerUpdateStatusErrors(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).UpdateStatus(rec, transferRequest(http.MethodPatch, "/v1/transfers/t1/status", `nope`, "seller-1", "t1"))
	if rec.Code != http.StatusBadRequest || svc.updateArgs != nil {
		t.Fatalf("JSON inválido: status = %d", rec.Code)
	}

	for _, tc := range []struct {
		err  error
		want int
	}{
		{domain.ErrTransferForbidden, http.StatusForbidden},
		{fmt.Errorf("%w: AVAILABLE -> COMPLETED", domain.ErrTransferInvalidTransition), http.StatusConflict},
		{domain.ErrTransferNotFound, http.StatusNotFound},
		{errors.New("pq: connection refused"), http.StatusInternalServerError},
	} {
		svc = &fakeTransferService{updateErr: tc.err}
		rec = httptest.NewRecorder()
		NewTransferHandler(svc).UpdateStatus(rec, transferRequest(http.MethodPatch, "/v1/transfers/t1/status", `{"status":"COMPLETED"}`, "buyer-1", "t1"))
		if rec.Code != tc.want {
			t.Fatalf("%v: status = %d, se esperaba %d", tc.err, rec.Code, tc.want)
		}
		if strings.Contains(rec.Body.String(), "pq:") {
			t.Fatalf("no debería exponer el error interno: %s", rec.Body.String())
		}
	}
}

func TestTransferHandlerPayReturnsInitPoint(t *testing.T) {
	svc := &fakeTransferService{payInitPoint: "https://mp.example/checkout/1"}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).PayTransfer(rec, transferRequest(http.MethodPost, "/v1/transfers/t1/pay", "", "buyer-1", "t1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["init_point"] != "https://mp.example/checkout/1" {
		t.Fatalf("respuesta inesperada %s: %v", rec.Body.String(), err)
	}

	for _, tc := range []struct {
		err  error
		want int
	}{
		{fmt.Errorf("%w: user is not the buyer", domain.ErrTransferForbidden), http.StatusForbidden},
		{fmt.Errorf("%w: transfer is not in a valid status to pay", domain.ErrTransferInvalidTransition), http.StatusConflict},
		{errors.New(`mercadopago error: status 400 - body: {"secret":"x"}`), http.StatusInternalServerError},
	} {
		svc = &fakeTransferService{payErr: tc.err}
		rec = httptest.NewRecorder()
		NewTransferHandler(svc).PayTransfer(rec, transferRequest(http.MethodPost, "/v1/transfers/t1/pay", "", "buyer-1", "t1"))
		if rec.Code != tc.want {
			t.Fatalf("%v: status = %d, se esperaba %d", tc.err, rec.Code, tc.want)
		}
		if strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("no debería devolver la respuesta de MercadoPago: %s", rec.Body.String())
		}
	}
}

// Sin sesión en el contexto los handlers responden 401 en vez de entrar en pánico por la aserción de tipo.
func TestTransferHandlersWithoutSessionReturn401(t *testing.T) {
	svc := &fakeTransferService{}
	h := NewTransferHandler(svc)
	for name, handler := range map[string]http.HandlerFunc{
		"CreateTransfer": h.CreateTransfer,
		"StartDeal":      h.StartDeal,
		"GetTransfer":    h.GetTransfer,
		"UpdateStatus":   h.UpdateStatus,
		"PayTransfer":    h.PayTransfer,
	} {
		rec := httptest.NewRecorder()
		handler(rec, transferRequest(http.MethodPost, "/v1/transfers/t1", `{}`, "", "t1"))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d", name, rec.Code)
		}
	}
}

func TestMercadoPagoWebhookWithoutTopicOrIDIsAcknowledged(t *testing.T) {
	t.Setenv("MERCADOPAGO_WEBHOOK_SECRET", "")
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).MercadoPagoWebhook(rec, httptest.NewRequest(http.MethodPost, "/v1/webhooks/mercadopago", nil))
	if rec.Code != http.StatusOK || len(svc.webhookCalls) != 0 {
		t.Fatalf("status = %d, llamadas = %d", rec.Code, len(svc.webhookCalls))
	}
}

// signedWebhookRequest arma una notificación firmada como lo hace MercadoPago, con el secreto "mp-secret".
func signedWebhookRequest(t *testing.T, target, id string) *http.Request {
	t.Helper()
	t.Setenv("MERCADOPAGO_WEBHOOK_SECRET", "mp-secret")
	req := httptest.NewRequest(http.MethodPost, target, nil)
	req.Header.Set("x-request-id", "req-1")
	req.Header.Set("x-signature", signMercadoPago("mp-secret", id, "req-1", "1700000000"))
	return req
}

func TestMercadoPagoWebhookWithoutSecretRejectsEverything(t *testing.T) {
	t.Setenv("MERCADOPAGO_WEBHOOK_SECRET", "")
	svc := &fakeTransferService{}
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks/mercadopago?topic=payment&id=123", nil)
	req.Header.Set("x-request-id", "req-1")
	req.Header.Set("x-signature", signMercadoPago("", "123", "req-1", "1700000000"))
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).MercadoPagoWebhook(rec, req)
	if rec.Code != http.StatusUnauthorized || len(svc.webhookCalls) != 0 {
		t.Fatalf("status = %d, llamadas = %d", rec.Code, len(svc.webhookCalls))
	}
}

func TestMercadoPagoWebhookAcceptsBothNotificationFormats(t *testing.T) {
	for _, target := range []string{
		"/v1/webhooks/mercadopago?topic=payment&id=123",
		"/v1/webhooks/mercadopago?type=payment&data.id=123",
	} {
		svc := &fakeTransferService{}
		rec := httptest.NewRecorder()
		NewTransferHandler(svc).MercadoPagoWebhook(rec, signedWebhookRequest(t, target, "123"))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d", target, rec.Code)
		}
		if len(svc.webhookCalls) != 1 || svc.webhookCalls[0] != [2]string{"payment", "123"} {
			t.Fatalf("%s: llamadas = %v", target, svc.webhookCalls)
		}
	}
}

func TestMercadoPagoWebhookReturns500WhenProcessingFails(t *testing.T) {
	svc := &fakeTransferService{webhookErr: errors.New("db down")}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).MercadoPagoWebhook(rec, signedWebhookRequest(t, "/v1/webhooks/mercadopago?topic=payment&id=123", "123"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
}
