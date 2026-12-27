package handlers

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// PaymentAccountHandler conecta la cuenta de Mercado Pago del vendedor (Split 1:1, docs/plan-transferencias-mp-split.md
// de root-web-app):
//
//	GET    /v1/payments/mercadopago/connect   -> {"url": "..."} para abrir fuera de la app (con KYC)
//	GET    /v1/payments/mercadopago/callback  -> sin sesión: canjea el code y redirige a la web con ?mp=<resultado>
//	GET    /v1/payments/mercadopago/account   -> estado de la cuenta conectada (sin tokens)
//	DELETE /v1/payments/mercadopago/account   -> desconectar (409 con ventas en curso)
//
// Sin service (faltan MERCADOPAGO_CLIENT_ID/SECRET/REDIRECT_URI o PAYMENT_TOKENS_KEYS) todo responde 503.
type PaymentAccountHandler struct {
	service     ports.PaymentAccountService
	frontendURL string
}

func NewPaymentAccountHandler(service ports.PaymentAccountService, frontendURL string) *PaymentAccountHandler {
	frontendURL = strings.TrimRight(strings.TrimSpace(frontendURL), "/")
	if frontendURL == "" {
		frontendURL = "https://www.estoesroot.com"
	}
	return &PaymentAccountHandler{service: service, frontendURL: frontendURL}
}

// Resultados del callback que recibe la web en ?mp=.
const (
	paymentConnectConnected = "connected"
	paymentConnectDenied    = "denied"     // la persona no autorizó en Mercado Pago
	paymentConnectExpired   = "expired"    // pasaron más de 10 minutos o el link ya se usó: volver a tocar "Conectar"
	paymentConnectTaken     = "taken"      // esa cuenta de Mercado Pago ya está conectada a otra persona
	paymentConnectOpenSales = "open_sales" // es otra cuenta y hay ventas en curso: se cambia cuando se cierren
	paymentConnectError     = "error"
)

func (h *PaymentAccountHandler) available(w http.ResponseWriter) bool {
	if h == nil || h.service == nil {
		respondWithAPIError(w, http.StatusServiceUnavailable, "payments_unavailable", "Los pagos todavía no están disponibles")
		return false
	}
	return true
}

func (h *PaymentAccountHandler) Connect(w http.ResponseWriter, r *http.Request) {
	if !h.available(w) {
		return
	}
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	authURL, err := h.service.StartConnect(r.Context(), userID)
	if err != nil {
		writePaymentAccountError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	respondWithJSON(w, http.StatusOK, map[string]string{"url": authURL})
}

func (h *PaymentAccountHandler) Callback(w http.ResponseWriter, r *http.Request) {
	// Con las transferencias apagadas no existe (igual que el resto de /transfers).
	if TransfersAccessMode() == TransfersOff {
		respondTransfersUnavailable(w)
		return
	}
	if !h.available(w) {
		return
	}
	query := r.URL.Query()
	outcome := paymentConnectConnected
	switch {
	case query.Get("error") != "":
		outcome = paymentConnectDenied
	case query.Get("code") == "" || query.Get("state") == "":
		outcome = paymentConnectError
	default:
		if err := h.service.CompleteConnect(r.Context(), query.Get("code"), query.Get("state")); err != nil {
			outcome = connectOutcome(err)
		}
	}
	// La URL de llegada trae el code: que no quede en caché ni viaje como Referer a la web.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, h.frontendURL+"/transfers/sell?mp="+url.QueryEscape(outcome), http.StatusSeeOther)
}

func connectOutcome(err error) string {
	switch {
	case errors.Is(err, domain.ErrPaymentConnectInvalidState), errors.Is(err, ports.ErrPaymentProviderUnauthorized):
		return paymentConnectExpired
	case errors.Is(err, domain.ErrPaymentAccountInUse):
		return paymentConnectTaken
	case errors.Is(err, domain.ErrPaymentAccountHasOpenTransfers):
		return paymentConnectOpenSales
	}
	log.Printf("payments: connecting mercadopago account failed: %v", err)
	return paymentConnectError
}

func (h *PaymentAccountHandler) Account(w http.ResponseWriter, r *http.Request) {
	if !h.available(w) {
		return
	}
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	view, err := h.service.Account(r.Context(), userID)
	if err != nil {
		writePaymentAccountError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	respondWithJSON(w, http.StatusOK, view)
}

func (h *PaymentAccountHandler) Disconnect(w http.ResponseWriter, r *http.Request) {
	if !h.available(w) {
		return
	}
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	if err := h.service.Disconnect(r.Context(), userID); err != nil {
		writePaymentAccountError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writePaymentAccountError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrPaymentAccountHasOpenTransfers):
		respondWithAPIError(w, http.StatusConflict, "open_transfers", "No podés desconectar Mercado Pago con ventas en curso")
	case errors.Is(err, domain.ErrPaymentAccountReconnect):
		respondWithAPIError(w, http.StatusConflict, "payment_account_reconnect", "Volvé a conectar tu cuenta de Mercado Pago")
	case errors.Is(err, ports.ErrPaymentProviderUnavailable):
		log.Printf("payments: %v", err)
		respondWithAPIError(w, http.StatusServiceUnavailable, "payments_unavailable", "Mercado Pago no responde. Probá de nuevo en un rato")
	default:
		log.Printf("payments: %v", err)
		respondWithAPIError(w, http.StatusInternalServerError, "internal_error", "Error interno")
	}
}
