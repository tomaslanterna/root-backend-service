package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// TicketClickHandler: POST /v1/events/{id}/ticket-clicks {"rp"?,"eventLink"?} → {"url"}. Sin sesión: lo llama la ruta
// /r/<evento> de la web, que después redirige a esa url. Ver domain/ticket_click.go.
type TicketClickHandler struct{ service ports.TicketClickService }

func NewTicketClickHandler(service ports.TicketClickService) *TicketClickHandler {
	return &TicketClickHandler{service: service}
}

func (h *TicketClickHandler) Click(w http.ResponseWriter, r *http.Request) {
	var click domain.TicketClick
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := json.NewDecoder(r.Body).Decode(&click); err != nil && !errors.Is(err, io.EOF) {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Cuerpo de solicitud inválido")
		return
	}
	id := chi.URLParam(r, "id")
	if len(id) > 200 {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "eventId inválido")
		return
	}
	target, err := h.service.Click(r.Context(), id, click)
	switch {
	case errors.Is(err, domain.ErrEventNotFound):
		respondWithAPIError(w, http.StatusNotFound, "event_not_found", "Evento no encontrado")
	case errors.Is(err, domain.ErrNoTicketURL):
		respondWithAPIError(w, http.StatusNotFound, "no_ticket_url", "Este evento no tiene link de entradas")
	case err != nil:
		log.Printf("ticket clicks: %v", err)
		respondWithAPIError(w, http.StatusInternalServerError, "internal_error", "Error interno")
	default:
		w.Header().Set("Cache-Control", "no-store")
		respondWithJSON(w, http.StatusOK, target)
	}
}
