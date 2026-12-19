package handlers

import (
	"errors"
	"log"
	"net/http"

	"root-backend-service/internal/core/domain"
)

// respondTransferError elige el código según el error: 400 datos inválidos, 403 no es parte del trato,
// 404 no existe, 409 cambio de estado no permitido y 500 (sin el detalle interno) para lo demás.
func respondTransferError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrTicketRequired):
		respondWithAPIError(w, http.StatusBadRequest, "ticket_required", "Adjuntá la entrada")
	case errors.Is(err, domain.ErrTicketStorageUnavailable):
		respondWithAPIError(w, http.StatusServiceUnavailable, "unavailable", "No se pueden subir archivos ahora")
	case errors.Is(err, domain.ErrTransferInvalidInput):
		respondWithError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, domain.ErrTransferForbidden):
		respondWithError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, domain.ErrTransferNotFound):
		respondWithError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, domain.ErrTransferInvalidTransition):
		respondWithError(w, http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrPaymentsNotConfigured):
		log.Printf("transfers: %v", err)
		respondWithError(w, http.StatusServiceUnavailable, "Los pagos todavía no están disponibles")
	default:
		log.Printf("transfers: %v", err)
		respondWithError(w, http.StatusInternalServerError, "No se pudo procesar la transferencia")
	}
}

// respondTransferLookupError: en GET /transfers/{id} no se distingue "no existe" de "no es tuya" (404 en los dos).
func respondTransferLookupError(w http.ResponseWriter, err error) {
	if errors.Is(err, domain.ErrTransferNotFound) || errors.Is(err, domain.ErrTransferForbidden) {
		respondWithError(w, http.StatusNotFound, "Transfer not found or unauthorized")
		return
	}
	respondTransferError(w, err)
}
