package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
)

// Tests de reservar (POST /v1/transfers/{id}/reserve) y pagar (POST /v1/transfers/{id}/pay): el código de cada rechazo
// y su status HTTP.

func TestTransferHandlerReserveReturnsTheReservation(t *testing.T) {
	svc := &fakeTransferService{}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).ReserveTransfer(rec, transferRequest(http.MethodPost, "/v1/transfers/t1/reserve", "", "buyer-1", "t1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if len(svc.reserveArgs) != 2 || svc.reserveArgs[0] != "t1" || svc.reserveArgs[1] != "buyer-1" {
		t.Fatalf("ReserveTransfer recibió %v", svc.reserveArgs)
	}
	var body domain.Transfer
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Status != domain.TransferStatusReserved {
		t.Fatalf("respuesta inesperada %s: %v", rec.Body.String(), err)
	}
}

func TestTransferHandlerPayReturnsCheckout(t *testing.T) {
	expires := time.Date(2026, 12, 18, 22, 15, 0, 0, time.UTC)
	svc := &fakeTransferService{payResult: &domain.TransferCheckoutResult{
		InitPoint: "https://mp.example/checkout/1", ExpiresAt: expires, Total: 1380, Currency: "UYU",
	}}
	rec := httptest.NewRecorder()
	NewTransferHandler(svc).PayTransfer(rec, transferRequest(http.MethodPost, "/v1/transfers/t1/pay", "", "buyer-1", "t1"))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var body struct {
		InitPoint string    `json:"init_point"`
		ExpiresAt time.Time `json:"expires_at"`
		Total     float64   `json:"total"`
		Currency  string    `json:"currency"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.InitPoint != "https://mp.example/checkout/1" ||
		!body.ExpiresAt.Equal(expires) || body.Total != 1380 || body.Currency != "UYU" {
		t.Fatalf("respuesta inesperada %s: %v", rec.Body.String(), err)
	}
}

func TestTransferHandlerCheckoutErrorCodes(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{domain.ErrCheckoutNotFound, http.StatusNotFound, domain.CheckoutErrNotFound},
		{domain.ErrCheckoutOwn, http.StatusBadRequest, domain.CheckoutErrOwnTransfer},
		{domain.ErrCheckoutNotBuyer, http.StatusForbidden, domain.CheckoutErrNotBuyer},
		{domain.ErrCheckoutNotAvailable, http.StatusConflict, domain.CheckoutErrNotAvailable},
		{domain.ErrCheckoutNotPayable, http.StatusConflict, domain.CheckoutErrNotPayable},
		{domain.ErrCheckoutExpired, http.StatusConflict, domain.CheckoutErrReservationExpired},
		{domain.ErrCheckoutPending, http.StatusConflict, domain.CheckoutErrPaymentPending},
		{domain.ErrCheckoutPaid, http.StatusConflict, domain.CheckoutErrAlreadyPaid},
		{domain.ErrCheckoutEventStarted, http.StatusUnprocessableEntity, domain.CheckoutErrEventStarted},
		{domain.CheckoutSellerUnavailableError(), http.StatusConflict, domain.CheckoutErrSellerUnavailable},
		{domain.CheckoutPaymentsUnavailableError(), http.StatusServiceUnavailable, domain.CheckoutErrPaymentsUnavailable},
		{errors.New(`creating checkout: mercadopago {"secret":"x"}`), http.StatusInternalServerError, "internal_error"},
	}
	for _, tc := range cases {
		for name, call := range map[string]func(*TransferHandler, http.ResponseWriter, *http.Request){
			"reserve": (*TransferHandler).ReserveTransfer,
			"pay":     (*TransferHandler).PayTransfer,
		} {
			t.Run(name+"/"+tc.code, func(t *testing.T) {
				svc := &fakeTransferService{reserveErr: tc.err, payErr: tc.err}
				rec := httptest.NewRecorder()
				call(NewTransferHandler(svc), rec, transferRequest(http.MethodPost, "/v1/transfers/t1/"+name, "", "buyer-1", "t1"))
				var body APIError
				if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
					t.Fatalf("respuesta inválida %s: %v", rec.Body.String(), err)
				}
				if rec.Code != tc.status || body.Code != tc.code || body.Status != tc.status {
					t.Fatalf("status = %d code = %q, se esperaba %d %q", rec.Code, body.Code, tc.status, tc.code)
				}
				if strings.Contains(rec.Body.String(), "secret") {
					t.Fatalf("no debería devolver el error interno: %s", rec.Body.String())
				}
			})
		}
	}
}
