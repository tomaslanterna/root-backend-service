package handlers

import (
	"context"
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
	createErr    error
	listStatus   *string
	listViewer   string
	reserveErr   error
	reserveArgs  []string
	getErr       error
	updateErr    error
	updateArgs   []interface{}
	payResult    *domain.TransferCheckoutResult
	payErr       error
	webhookCalls [][2]string
	webhookLast  domain.PaymentNotification
	webhookErr   error

	deliverArgs   [2]string
	deliverTicket *domain.TicketUpload
	deliverErr    error
	confirmArgs   [2]string
	confirmErr    error

	disputeArgs  []string
	disputeFiles []domain.TicketUpload
	disputeErr   error
	disputeOpen  *bool
	resolveArgs  []string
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

func (f *fakeTransferService) ReserveTransfer(_ context.Context, transferID, buyerID string) (*domain.Transfer, error) {
	f.reserveArgs = []string{transferID, buyerID}
	if f.reserveErr != nil {
		return nil, f.reserveErr
	}
	return &domain.Transfer{ID: transferID, BuyerID: &buyerID, Status: domain.TransferStatusReserved}, nil
}

func (f *fakeTransferService) GetTransfers(_ context.Context, status *string, viewerID string) ([]domain.Transfer, error) {
	f.listStatus, f.listViewer = status, viewerID
	return []domain.Transfer{}, nil
}

func (f *fakeTransferService) StartCheckout(_ context.Context, transferID, buyerID string) (*domain.TransferCheckoutResult, error) {
	return f.payResult, f.payErr
}

func (f *fakeTransferService) ReceivePaymentNotification(_ context.Context, n domain.PaymentNotification) error {
	f.webhookCalls = append(f.webhookCalls, [2]string{n.Topic, n.ResourceID})
	f.webhookLast = n
	return f.webhookErr
}

func (f *fakeTransferService) ProcessPaymentEvent(context.Context, int64) error { return nil }

func (f *fakeTransferService) OpenDispute(_ context.Context, id, buyer, reason string, files []domain.TicketUpload) (*domain.TransferDispute, error) {
	f.disputeArgs, f.disputeFiles = []string{id, buyer, reason}, files
	if f.disputeErr != nil {
		return nil, f.disputeErr
	}
	return &domain.TransferDispute{ID: "d1", TransferID: id, Reason: reason}, nil
}

func (f *fakeTransferService) ReplyDispute(_ context.Context, id, seller, reply string, files []domain.TicketUpload) (*domain.TransferDispute, error) {
	f.disputeArgs, f.disputeFiles = []string{id, seller, reply}, files
	if f.disputeErr != nil {
		return nil, f.disputeErr
	}
	return &domain.TransferDispute{ID: "d1", TransferID: id, SellerReply: &reply}, nil
}

func (f *fakeTransferService) GetDispute(_ context.Context, id, viewer string) (*domain.TransferDispute, error) {
	f.disputeArgs = []string{id, viewer}
	if f.disputeErr != nil {
		return nil, f.disputeErr
	}
	return &domain.TransferDispute{ID: "d1", TransferID: id}, nil
}

func (f *fakeTransferService) ListDisputes(_ context.Context, open bool) ([]domain.TransferDisputeCase, error) {
	f.disputeOpen = &open
	return []domain.TransferDisputeCase{}, f.disputeErr
}

func (f *fakeTransferService) ResolveDispute(_ context.Context, id, admin, resolution, note string) (*domain.TransferDispute, error) {
	f.resolveArgs = []string{id, admin, resolution, note}
	if f.disputeErr != nil {
		return nil, f.disputeErr
	}
	return &domain.TransferDispute{ID: "d1", TransferID: id, Resolution: &resolution}, nil
}

func (f *fakeTransferService) DeliverTicket(_ context.Context, id, seller string, ticket *domain.TicketUpload) (*domain.Transfer, error) {
	f.deliverArgs = [2]string{id, seller}
	f.deliverTicket = ticket
	if f.deliverErr != nil {
		return nil, f.deliverErr
	}
	return &domain.Transfer{ID: id, Status: domain.TransferStatusTicketSent}, nil
}

func (f *fakeTransferService) ConfirmReceived(_ context.Context, id, buyer string) (*domain.Transfer, error) {
	f.confirmArgs = [2]string{id, buyer}
	if f.confirmErr != nil {
		return nil, f.confirmErr
	}
	return &domain.Transfer{ID: id, Status: domain.TransferStatusCompleted}, nil
}

func (f *fakeTransferService) RefundTransfer(context.Context, string, string, *string) error {
	return nil
}

func (f *fakeTransferService) ReleaseExpiredReservations(context.Context) (int, error) { return 0, nil }

func (f *fakeTransferService) RefundOverdueDeliveries(context.Context) (int, error) { return 0, nil }

func (f *fakeTransferService) RemindPendingDeliveries(context.Context) (int, error) { return 0, nil }

func (f *fakeTransferService) CompleteDueTransfers(context.Context) (int, error) { return 0, nil }

func (f *fakeTransferService) ReconcilePayments(context.Context) (int, error) { return 0, nil }

func (f *fakeTransferService) RetryPaymentEvents(context.Context) (int, error) { return 0, nil }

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

// Sin sesión en el contexto los handlers responden 401 en vez de entrar en pánico por la aserción de tipo.
func TestTransferHandlersWithoutSessionReturn401(t *testing.T) {
	svc := &fakeTransferService{}
	h := NewTransferHandler(svc)
	for name, handler := range map[string]http.HandlerFunc{
		"CreateTransfer":  h.CreateTransfer,
		"ReserveTransfer": h.ReserveTransfer,
		"GetTransfer":     h.GetTransfer,
		"UpdateStatus":    h.UpdateStatus,
		"PayTransfer":     h.PayTransfer,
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
	return signedWebhookRequestWithBody(t, target, id, "")
}

func signedWebhookRequestWithBody(t *testing.T, target, id, body string) *http.Request {
	t.Helper()
	t.Setenv("MERCADOPAGO_WEBHOOK_SECRET", "mp-secret")
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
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

func TestMercadoPagoWebhookPassesSellerAccountAndAction(t *testing.T) {
	for _, body := range []string{
		`{"action":"payment.updated","type":"payment","data":{"id":"123"},"user_id":555123,"live_mode":true}`,
		`{"action":"payment.updated","type":"payment","data":{"id":"123"},"user_id":"555123"}`,
	} {
		svc := &fakeTransferService{}
		rec := httptest.NewRecorder()
		req := signedWebhookRequestWithBody(t, "/v1/webhooks/mercadopago?type=payment&data.id=123", "123", body)
		NewTransferHandler(svc).MercadoPagoWebhook(rec, req)
		want := domain.PaymentNotification{Provider: domain.PaymentProviderMercadoPago, Topic: "payment", ResourceID: "123",
			Action: "payment.updated", ProviderUserID: "555123", RequestID: "req-1"}
		if rec.Code != http.StatusOK || svc.webhookLast != want {
			t.Fatalf("status = %d, notificación = %+v", rec.Code, svc.webhookLast)
		}
	}

	// Un user_id raro no se usa: la notificación se guarda sin cuenta y no se procesa.
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).MercadoPagoWebhook(rec, signedWebhookRequestWithBody(t, "/v1/webhooks/mercadopago?type=payment&data.id=123", "123",
		`{"action":"payment.created","user_id":"../../etc"}`))
	if rec.Code != http.StatusOK || svc.webhookLast.ProviderUserID != "" || svc.webhookLast.Action != "payment.created" {
		t.Fatalf("status = %d, notificación = %+v", rec.Code, svc.webhookLast)
	}
}
