package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"root-backend-service/internal/core/domain"
)

// Tests de publicar una entrada (POST /v1/transfers) y de subir el comprobante (POST /v1/transfers/proofs).

func TestTransferHandlerCreateMapsPublishErrors(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{&domain.TransferPublishError{Code: domain.PublishErrInvalidRequest, Message: "x"}, http.StatusBadRequest, domain.PublishErrInvalidRequest},
		{&domain.TransferPublishError{Code: domain.PublishErrProofRequired, Message: "x"}, http.StatusBadRequest, domain.PublishErrProofRequired},
		{&domain.TransferPublishError{Code: domain.PublishErrPaymentAccount, Message: "x"}, http.StatusConflict, domain.PublishErrPaymentAccount},
		{&domain.TransferPublishError{Code: domain.PublishErrPaymentReconnect, Message: "x"}, http.StatusConflict, domain.PublishErrPaymentReconnect},
		{&domain.TransferPublishError{Code: domain.PublishErrEventNotFound, Message: "x"}, http.StatusNotFound, domain.PublishErrEventNotFound},
		{&domain.TransferPublishError{Code: domain.PublishErrPriceAboveFaceValue, Message: "x"}, http.StatusUnprocessableEntity, domain.PublishErrPriceAboveFaceValue},
		{domain.PublishLimitError(), http.StatusTooManyRequests, domain.PublishErrLimitReached},
		{domain.ProofCheckUnavailableError(), http.StatusServiceUnavailable, domain.PublishErrProofCheckUnavailable},
		{domain.ProofEditedPDFError(), http.StatusUnprocessableEntity, domain.PublishErrProofNotOriginal},
		{&domain.TransferPublishError{Code: domain.PublishErrProofUnreadable, Message: "x"}, http.StatusUnprocessableEntity, domain.PublishErrProofUnreadable},
		{&domain.TransferPublishError{Code: domain.PublishErrProofEventMismatch, Message: "x"}, http.StatusUnprocessableEntity, domain.PublishErrProofEventMismatch},
		{&domain.TransferPublishError{Code: domain.PublishErrProofTierMismatch, Message: "x"}, http.StatusUnprocessableEntity, domain.PublishErrProofTierMismatch},
		{&domain.TransferPublishError{Code: domain.PublishErrProofPriceMismatch, Message: "x"}, http.StatusUnprocessableEntity, domain.PublishErrProofPriceMismatch},
		{domain.ErrPaymentsNotConfigured, http.StatusServiceUnavailable, "payments_unavailable"},
		{errors.New("db down"), http.StatusInternalServerError, "internal_error"},
	}
	for _, tc := range cases {
		svc := &fakeTransferService{createErr: tc.err}
		rec := httptest.NewRecorder()
		NewTransferHandler(svc).CreateTransfer(rec, transferRequest(http.MethodPost, "/v1/transfers", `{"event_id":"e1"}`, "seller-1", ""))
		var body APIError
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != tc.status || body.Code != tc.code || body.Status != tc.status {
			t.Errorf("%v: status = %d, body = %s", tc.err, rec.Code, rec.Body.String())
		}
		if tc.status == http.StatusInternalServerError && strings.Contains(rec.Body.String(), "db down") {
			t.Errorf("el error interno no tiene que llegar al cliente: %s", rec.Body.String())
		}
	}
}

func proofRequest(t *testing.T, userID string, payload []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	part, _ := w.CreateFormFile("file", "comprobante.pdf")
	part.Write(payload)
	w.Close()
	req := transferRequest(http.MethodPost, "/v1/transfers/proofs", "", userID, "")
	req.Body = httptest.NewRequest(http.MethodPost, "/", &body).Body
	req.Header.Set("Content-Type", w.FormDataContentType())
	return req
}

// fakeProofChecker responde siempre lo mismo y anota lo que recibió.
type fakeProofChecker struct {
	format, contentType string
	err                 error
	got                 []byte
}

func (f *fakeProofChecker) Check(_ context.Context, data []byte) (string, string, error) {
	f.got = data
	return f.format, f.contentType, f.err
}

func TestTransferHandlerUploadProofSavesPrivateKeyOfSeller(t *testing.T) {
	cases := map[string]struct {
		payload []byte
		checker TransferProofChecker
		ext     string
	}{
		// Con el revisor de verdad: un PDF sin rastros de edición.
		"pdf": {payload: append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte{' '}, 64)...), ext: ".pdf"},
		"eml": {payload: []byte("From: ventas@tickets.example.uy\r\n\r\nhola"), ext: ".eml",
			checker: &fakeProofChecker{format: domain.TransferProofEML, contentType: "message/rfc822"}},
	}
	for name, tc := range cases {
		storage := &avatarStorage{}
		rec := httptest.NewRecorder()
		NewTransferHandler(&fakeTransferService{}).WithStorage(storage).WithProofChecker(tc.checker).UploadProof(rec, proofRequest(t, "seller-1", tc.payload))
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: status = %d, body = %s", name, rec.Code, rec.Body.String())
		}
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		key := body["proof_file_key"]
		if key == "" || key != storage.uploaded || !strings.HasPrefix(key, domain.TransferProofPrefix("seller-1")) || !strings.HasSuffix(key, tc.ext) {
			t.Fatalf("%s: clave = %q, subida = %q", name, key, storage.uploaded)
		}
		// La clave que devuelve tiene que servir para publicar.
		in := domain.PublishTransferInput{EventID: "aaaaaaaa-0000-0000-0000-000000000001", TicketTierName: "General", Price: 10,
			Ticketera: "redtickets", DeliveryMethod: "file", ProofFileKey: key}
		if _, err := domain.NormalizePublishInput(in, "seller-1", domain.DefaultTransferPublishRules()); err != nil {
			t.Fatalf("%s: la clave subida no se acepta al publicar: %v", name, err)
		}
	}
}

func TestTransferHandlerUploadProofRejections(t *testing.T) {
	storage := &avatarStorage{}
	h := NewTransferHandler(&fakeTransferService{}).WithStorage(storage)

	for name, payload := range map[string][]byte{
		"foto":        jpegBytes,
		"html":        []byte("<html>no</html>"),
		"PDF editado": []byte("%PDF-1.7\n<< /Producer (iLovePDF) >>\n%%EOF\n"),
	} {
		rec := httptest.NewRecorder()
		h.UploadProof(rec, proofRequest(t, "seller-1", payload))
		var body APIError
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusUnprocessableEntity || body.Code != domain.PublishErrProofNotOriginal || storage.uploaded != "" {
			t.Fatalf("%s: status = %d, body = %s, subida = %q", name, rec.Code, rec.Body.String(), storage.uploaded)
		}
	}

	rec := httptest.NewRecorder()
	h.UploadProof(rec, proofRequest(t, "seller-1", jpegBytes))
	if !strings.Contains(rec.Body.String(), "capturas y fotos no sirven") {
		t.Fatalf("mensaje = %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	NewTransferHandler(&fakeTransferService{}).WithStorage(storage).WithProofChecker(&fakeProofChecker{err: domain.ProofCheckUnavailableError()}).
		UploadProof(rec, proofRequest(t, "seller-1", []byte("From: x@y.uy\r\n\r\n")))
	if rec.Code != http.StatusServiceUnavailable || storage.uploaded != "" {
		t.Fatalf("DNS caído: status = %d, subida = %q", rec.Code, storage.uploaded)
	}

	rec = httptest.NewRecorder()
	h.UploadProof(rec, proofRequest(t, "seller-1", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("vacío: status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.UploadProof(rec, proofRequest(t, "", jpegBytes))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("sin sesión: status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	NewTransferHandler(&fakeTransferService{}).UploadProof(rec, proofRequest(t, "seller-1", jpegBytes))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("sin almacenamiento: status = %d", rec.Code)
	}
}
