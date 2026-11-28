package handlers

import (
	"encoding/json"
	"net/http"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/go-chi/chi/v5"
)

type TransferHandler struct {
	transferService ports.TransferService
}

func NewTransferHandler(transferService ports.TransferService) *TransferHandler {
	return &TransferHandler{
		transferService: transferService,
	}
}

type CreateTransferRequest struct {
	EventID string  `json:"event_id"`
	Price   float64 `json:"price"`
}

func (h *TransferHandler) CreateTransfer(w http.ResponseWriter, r *http.Request) {
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	var req CreateTransferRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondWithError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	// currentUserID acts as the Seller
	transfer, err := h.transferService.CreateTransfer(r.Context(), req.EventID, currentUserID, req.Price)
	if err != nil {
		respondTransferError(w, err)
		return
	}

	respondWithJSON(w, http.StatusCreated, transfer)
}

func (h *TransferHandler) GetTransfers(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	var statusPtr *string
	if status != "" {
		statusPtr = &status
	}

	currentUserID, _ := r.Context().Value(UserIDKey).(string)
	transfers, err := h.transferService.GetTransfers(r.Context(), statusPtr, currentUserID)
	if err != nil {
		respondTransferError(w, err)
		return
	}
	respondWithJSON(w, http.StatusOK, transfers)
}

func (h *TransferHandler) StartDeal(w http.ResponseWriter, r *http.Request) {
	transferID := chi.URLParam(r, "id")
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	err := h.transferService.StartDeal(r.Context(), transferID, currentUserID)
	if err != nil {
		if err.Error() == "transfer is not available" || err.Error() == "conflict: transfer not available" {
			respondWithError(w, http.StatusConflict, err.Error())
			return
		}
		respondTransferError(w, err)
		return
	}

	respondWithJSON(w, http.StatusOK, map[string]string{"status": "success", "message": "Deal started"})
}

func (h *TransferHandler) GetTransfer(w http.ResponseWriter, r *http.Request) {
	transferID := chi.URLParam(r, "id")
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	transfer, err := h.transferService.GetTransfer(r.Context(), transferID, currentUserID)
	if err != nil {
		respondTransferLookupError(w, err)
		return
	}

	respondWithJSON(w, http.StatusOK, transfer)
}

type UpdateTransferStatusRequest struct {
	Status    domain.TransferStatus `json:"status"`
	TicketURL *string               `json:"ticket_file_url,omitempty"`
}

func (h *TransferHandler) UpdateStatus(w http.ResponseWriter, r *http.Request) {
	transferID := chi.URLParam(r, "id")
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	var req UpdateTransferStatusRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondWithError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	err := h.transferService.UpdateTransferStatus(r.Context(), transferID, currentUserID, req.Status, req.TicketURL)
	if err != nil {
		respondTransferError(w, err)
		return
	}

	respondWithJSON(w, http.StatusOK, map[string]string{"status": "success"})
}

func (h *TransferHandler) PayTransfer(w http.ResponseWriter, r *http.Request) {
	transferID := chi.URLParam(r, "id")
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	initPoint, err := h.transferService.CreatePaymentPreference(r.Context(), transferID, currentUserID)
	if err != nil {
		// 403 si no es quien compra, 409 si el trato no está para pagar; una falla de MercadoPago es 500 sin
		// detalle (antes devolvía 400 con el cuerpo de la respuesta de MercadoPago).
		respondTransferError(w, err)
		return
	}

	respondWithJSON(w, http.StatusOK, map[string]string{"init_point": initPoint})
}

func (h *TransferHandler) MercadoPagoWebhook(w http.ResponseWriter, r *http.Request) {
	topic := r.URL.Query().Get("topic")
	id := r.URL.Query().Get("id")

	// Mercado pago sometimes sends them in body for v1 webhooks if not in query
	if topic == "" || id == "" {
		topic = r.URL.Query().Get("type")
		id = r.URL.Query().Get("data.id")
	}

	if topic != "" && id != "" {
		err := h.transferService.HandleMercadoPagoWebhook(r.Context(), topic, id)
		if err != nil {
			// Log error but return 200 so MP doesn't retry unnecessarily unless it's a critical DB issue
			respondWithError(w, http.StatusInternalServerError, err.Error())
			return
		}
	}

	w.WriteHeader(http.StatusOK)
}
