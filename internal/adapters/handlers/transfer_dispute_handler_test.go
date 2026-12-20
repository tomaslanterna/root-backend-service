package handlers

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"root-backend-service/internal/core/domain"
	coreServices "root-backend-service/internal/core/services"
)

// Tests de las disputas (B10).

func disputeRequest(t *testing.T, path, field, text string, files int) *http.Request {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	_ = form.WriteField(field, text)
	for i := 0; i < files; i++ {
		part, err := form.CreateFormFile("files", "captura.pdf")
		if err != nil {
			t.Fatal(err)
		}
		part.Write([]byte("%PDF-1.4 captura"))
	}
	form.Close()
	req := transferRequest(http.MethodPost, path, body.String(), "buyer-1", "t1")
	req.Header.Set("Content-Type", form.FormDataContentType())
	return req
}

func TestTransferHandlerOpenDisputeWithFiles(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).OpenDispute(rec, disputeRequest(t, "/v1/transfers/t1/dispute", "reason", "La entrada no pasó en la puerta", 2))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(svc.disputeArgs) != 3 || svc.disputeArgs[0] != "t1" || svc.disputeArgs[1] != "buyer-1" || svc.disputeArgs[2] != "La entrada no pasó en la puerta" {
		t.Fatalf("args: %v", svc.disputeArgs)
	}
	if len(svc.disputeFiles) != 2 || svc.disputeFiles[0].Ext != "pdf" {
		t.Fatalf("archivos: %+v", svc.disputeFiles)
	}
}

func TestTransferHandlerOpenDisputeJSON(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	req := transferRequest(http.MethodPost, "/v1/transfers/t1/dispute", `{"reason":"No me llegó nada"}`, "buyer-1", "t1")
	NewTransferHandler(svc).OpenDispute(rec, req)
	if rec.Code != http.StatusCreated || svc.disputeArgs[2] != "No me llegó nada" || len(svc.disputeFiles) != 0 {
		t.Fatalf("status = %d, args = %v", rec.Code, svc.disputeArgs)
	}
}

func TestTransferHandlerOpenDisputeTooManyFiles(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).OpenDispute(rec, disputeRequest(t, "/v1/transfers/t1/dispute", "reason", "La entrada no pasó en la puerta", 6))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "too_many_files") || svc.disputeArgs != nil {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
}

func TestTransferHandlerReplyDispute(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).ReplyDispute(rec, disputeRequest(t, "/v1/transfers/t1/dispute/reply", "reply", "Se la transferí, acá está la captura", 1))
	if rec.Code != http.StatusOK || svc.disputeArgs[2] != "Se la transferí, acá está la captura" || len(svc.disputeFiles) != 1 {
		t.Fatalf("status = %d, args = %v", rec.Code, svc.disputeArgs)
	}
}

func TestTransferHandlerDisputeErrors(t *testing.T) {
	cases := map[error]struct {
		status int
		code   string
	}{
		coreServices.ErrDisputesUnavailable: {http.StatusServiceUnavailable, "unavailable"},
		domain.ErrTransferForbidden:         {http.StatusNotFound, "transfer_not_found"},
		domain.ErrDisputeNotFound:           {http.StatusNotFound, "dispute_not_found"},
		domain.ErrTransferInvalidTransition: {http.StatusConflict, "invalid_status"},
		domain.ErrDisputeWindowClosed:       {http.StatusConflict, "dispute_window_closed"},
		domain.ErrDisputeReplyClosed:        {http.StatusConflict, "reply_window_closed"},
		domain.ErrDisputeAlreadyReplied:     {http.StatusConflict, "already_replied"},
		domain.ErrDisputeAlreadyResolved:    {http.StatusConflict, "already_resolved"},
		domain.ErrDisputeInvalidText:        {http.StatusBadRequest, "invalid_text"},
		domain.ErrDisputeInvalidResolution:  {http.StatusBadRequest, "invalid_resolution"},
		domain.ErrRefundAccountChanged:      {http.StatusConflict, "refund_unavailable"},
		domain.ErrTicketStorageUnavailable:  {http.StatusServiceUnavailable, "unavailable"},
	}
	for err, want := range cases {
		svc := &fakeTransferService{disputeErr: err}
		rec := httptest.NewRecorder()
		NewTransferHandler(svc).GetDispute(rec, transferRequest(http.MethodGet, "/v1/transfers/t1/dispute", "", "buyer-1", "t1"))
		if rec.Code != want.status || !strings.Contains(rec.Body.String(), want.code) {
			t.Errorf("%v: status = %d, body = %s", err, rec.Code, rec.Body.String())
		}
	}
}

func TestTransferHandlerAdminDisputes(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).AdminListDisputes(rec, transferRequest(http.MethodGet, "/v1/admin/transfers/disputes?status=resolved", "", "admin-1", ""))
	if rec.Code != http.StatusOK || svc.disputeOpen == nil || *svc.disputeOpen || !strings.Contains(rec.Body.String(), `"disputes":[]`) {
		t.Fatalf("status = %d, open = %v, body = %s", rec.Code, svc.disputeOpen, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	NewTransferHandler(svc).AdminListDisputes(rec, transferRequest(http.MethodGet, "/v1/admin/transfers/disputes?status=otro", "", "admin-1", ""))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status inválido: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req := transferRequest(http.MethodPost, "/v1/admin/transfers/t1/resolve", `{"resolution":"refund","note":"La entrada era de otra fecha"}`, "admin-1", "t1")
	NewTransferHandler(svc).AdminResolveDispute(rec, req)
	if rec.Code != http.StatusOK || strings.Join(svc.resolveArgs, "|") != "t1|admin-1|refund|La entrada era de otra fecha" {
		t.Fatalf("status = %d, args = %v", rec.Code, svc.resolveArgs)
	}
}
