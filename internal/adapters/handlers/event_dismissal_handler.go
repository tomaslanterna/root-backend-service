package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// UseDismissals activa "No me interesa": los endpoints de abajo y que los destacados saquen lo descartado y bajen
// lo parecido. Sin repositorio los destacados se ordenan solo por intereses, como antes.
func (h *EventHandler) UseDismissals(repo ports.EventDismissalRepository) {
	h.dismissals = repo
}

type dismissEventRequest struct {
	Source string `json:"source"`
}

// DismissEvent: POST /v1/events/{id}/dismiss {"source":"featured"|"menu"} → 204. Volver a mandarlo no es error.
func (h *EventHandler) DismissEvent(w http.ResponseWriter, r *http.Request) {
	userID, eventID, ok := h.dismissTarget(w, r)
	if !ok {
		return
	}
	var req dismissEventRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		respondWithError(w, http.StatusBadRequest, "Pedido inválido")
		return
	}
	source, err := domain.NormalizeDismissSource(req.Source)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "source debe ser featured o menu")
		return
	}
	if err := h.dismissals.Dismiss(r.Context(), userID, eventID, source); err != nil {
		if errors.Is(err, domain.ErrDismissEventNotFound) {
			respondWithError(w, http.StatusNotFound, "Evento no encontrado")
			return
		}
		log.Printf("dismiss event: %v", err)
		respondWithError(w, http.StatusInternalServerError, "No pudimos guardar tu respuesta")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// UndoDismissEvent: DELETE /v1/events/{id}/dismiss → 204 ("Deshacer"; sin descarte también 204).
func (h *EventHandler) UndoDismissEvent(w http.ResponseWriter, r *http.Request) {
	userID, eventID, ok := h.dismissTarget(w, r)
	if !ok {
		return
	}
	if err := h.dismissals.Undo(r.Context(), userID, eventID); err != nil {
		log.Printf("undo dismiss event: %v", err)
		respondWithError(w, http.StatusInternalServerError, "No pudimos deshacerlo")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListDismissedEvents: GET /v1/events/dismissed → {"eventIds":[…]}: los descartados que todavía no terminaron (hasta
// domain.MaxDismissedEventIDs), para que la app los saque de la home en todos los dispositivos.
func (h *EventHandler) ListDismissedEvents(w http.ResponseWriter, r *http.Request) {
	userID, _ := r.Context().Value(UserIDKey).(string)
	if userID == "" {
		respondWithError(w, http.StatusUnauthorized, "Sesión requerida")
		return
	}
	if h.dismissals == nil {
		respondWithError(w, http.StatusNotFound, "No disponible")
		return
	}
	ids, err := h.dismissals.ListUpcoming(r.Context(), userID, domain.MaxDismissedEventIDs)
	if err != nil {
		log.Printf("list dismissed events: %v", err)
		respondWithError(w, http.StatusInternalServerError, "No pudimos leer tus eventos ocultos")
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	respondWithJSON(w, http.StatusOK, map[string]interface{}{"eventIds": ids})
}

func (h *EventHandler) dismissTarget(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	userID, _ := r.Context().Value(UserIDKey).(string)
	if userID == "" {
		respondWithError(w, http.StatusUnauthorized, "Sesión requerida")
		return "", "", false
	}
	if h.dismissals == nil {
		respondWithError(w, http.StatusNotFound, "No disponible")
		return "", "", false
	}
	eventID := chi.URLParam(r, "id")
	if _, err := uuid.Parse(eventID); err != nil {
		respondWithError(w, http.StatusBadRequest, "ID de evento inválido")
		return "", "", false
	}
	return userID, eventID, true
}
