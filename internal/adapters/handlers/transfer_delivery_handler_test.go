package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"

	"root-backend-service/internal/core/domain"
)

// Tests de entregar (POST /v1/transfers/{id}/deliver) y confirmar (POST /v1/transfers/{id}/confirm).

func deliverRequest(t *testing.T, file []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if file != nil {
		part, err := form.CreateFormFile("file", "entrada.pdf")
		if err != nil {
			t.Fatal(err)
		}
		part.Write(file)
	}
	form.Close()
	req := transferRequest(http.MethodPost, "/v1/transfers/t1/deliver", body.String(), "seller-1", "t1")
	req.Header.Set("Content-Type", form.FormDataContentType())
	return req
}

func TestTransferHandlerDeliverWithFile(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).DeliverTicket(rec, deliverRequest(t, []byte("%PDF-1.4 entrada")))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if svc.deliverArgs != [2]string{"t1", "seller-1"} || svc.deliverTicket == nil || svc.deliverTicket.Ext != "pdf" ||
		svc.deliverTicket.ContentType != "application/pdf" {
		t.Fatalf("DeliverTicket recibió %v %+v", svc.deliverArgs, svc.deliverTicket)
	}
	var body domain.Transfer
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Status != domain.TransferStatusTicketSent {
		t.Fatalf("respuesta %s: %v", rec.Body.String(), err)
	}
}

func TestTransferHandlerDeliverWithoutFile(t *testing.T) {
	for name, req := range map[string]*http.Request{
		"sin cuerpo":            transferRequest(http.MethodPost, "/v1/transfers/t1/deliver", "", "seller-1", "t1"),
		"multipart sin archivo": deliverRequest(t, nil),
	} {
		svc := &fakeTransferService{}
		rec := httptest.NewRecorder()
		NewTransferHandler(svc).DeliverTicket(rec, req)
		if rec.Code != http.StatusOK || svc.deliverTicket != nil || svc.deliverArgs[1] != "seller-1" {
			t.Fatalf("%s: status = %d, ticket = %+v", name, rec.Code, svc.deliverTicket)
		}
	}
}

func TestTransferHandlerDeliverRejectsOtherFiles(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).DeliverTicket(rec, deliverRequest(t, []byte("MZ\x90\x00 ejecutable")))
	if rec.Code < 400 || rec.Code >= 500 || svc.deliverArgs[0] != "" {
		t.Fatalf("status = %d, llamada = %v", rec.Code, svc.deliverArgs)
	}
}

func TestTransferHandlerDeliveryErrors(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{domain.ErrTransferNotFound, http.StatusNotFound, "transfer_not_found"},
		{domain.ErrTransferForbidden, http.StatusNotFound, "transfer_not_found"},
		{domain.ErrTransferInvalidTransition, http.StatusConflict, "invalid_status"},
		{domain.ErrTicketRequired, http.StatusBadRequest, "ticket_required"},
		{domain.ErrTicketStorageUnavailable, http.StatusServiceUnavailable, "unavailable"},
		{errors.New("db down"), http.StatusInternalServerError, ""},
	}
	for _, tc := range cases {
		for name, call := range map[string]func(*fakeTransferService, *httptest.ResponseRecorder){
			"deliver": func(svc *fakeTransferService, rec *httptest.ResponseRecorder) {
				svc.deliverErr = tc.err
				NewTransferHandler(svc).DeliverTicket(rec, transferRequest(http.MethodPost, "/v1/transfers/t1/deliver", "", "u", "t1"))
			},
			"confirm": func(svc *fakeTransferService, rec *httptest.ResponseRecorder) {
				svc.confirmErr = tc.err
				NewTransferHandler(svc).ConfirmReceived(rec, transferRequest(http.MethodPost, "/v1/transfers/t1/confirm", "", "u", "t1"))
			},
		} {
			rec := httptest.NewRecorder()
			call(&fakeTransferService{}, rec)
			var body struct {
				Code string `json:"code"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if rec.Code != tc.status || (tc.code != "" && body.Code != tc.code) {
				t.Fatalf("%s %v: status = %d, body = %s", name, tc.err, rec.Code, rec.Body.String())
			}
		}
	}
}

func TestTransferHandlerConfirm(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).ConfirmReceived(rec, transferRequest(http.MethodPost, "/v1/transfers/t1/confirm", "", "buyer-1", "t1"))
	if rec.Code != http.StatusOK || svc.confirmArgs != [2]string{"t1", "buyer-1"} {
		t.Fatalf("status = %d, args = %v", rec.Code, svc.confirmArgs)
	}
}
