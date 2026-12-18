package handlers

import (
	"bytes"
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

func TestTransferHandlerUploadProofSavesPrivateKeyOfSeller(t *testing.T) {
	for name, payload := range map[string][]byte{
		"pdf":  append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte{' '}, 64)...),
		"jpeg": jpegBytes,
	} {
		storage := &avatarStorage{}
		rec := httptest.NewRecorder()
		NewTransferHandler(&fakeTransferService{}).WithStorage(storage).UploadProof(rec, proofRequest(t, "seller-1", payload))
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: status = %d, body = %s", name, rec.Code, rec.Body.String())
		}
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		key := body["proof_file_key"]
		if key == "" || key != storage.uploaded || !strings.HasPrefix(key, domain.TransferProofPrefix("seller-1")) {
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

	rec := httptest.NewRecorder()
	h.UploadProof(rec, proofRequest(t, "seller-1", []byte("<html>no</html>")))
	if rec.Code != http.StatusUnsupportedMediaType || storage.uploaded != "" {
		t.Fatalf("html: status = %d, subida = %q", rec.Code, storage.uploaded)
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
