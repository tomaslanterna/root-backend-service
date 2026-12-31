package handlers

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"root-backend-service/internal/core/ports"
)

// Llegada registrada por la app nativa (POST /v1/dance/arrival) y puesta al día después de la fiesta
// (GET/POST /v1/dance/catch-up). Ver ports.ReportDanceArrivalRequest.

// ReportArrival: {"eventId","lat","lng","accuracy","observedAt"} → {"arrivedAt","countFrom","userSteps"}.
func (h *DanceHandler) ReportArrival(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(UserIDKey).(string)
	if !ok || userID == "" {
		respondWithError(w, http.StatusUnauthorized, "User not authenticated")
		return
	}
	var req ports.ReportDanceArrivalRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		respondWithError(w, http.StatusBadRequest, "Invalid payload")
		return
	}
	arrival, err := h.danceService.ReportArrival(r.Context(), userID, req)
	if err != nil {
		writeDanceRecoveryError(w, userID, "arrival", err)
		return
	}
	respondWithJSON(w, http.StatusOK, map[string]interface{}{
		"arrivedAt": arrival.ArrivedAt.UTC().Format(time.RFC3339),
		"countFrom": arrival.CountFrom.UTC().Format(time.RFC3339),
		"userSteps": arrival.Steps,
	})
}

// PendingCatchUps: {"data":[{"eventId","title","countFrom","endsAt","steps"}]}.
func (h *DanceHandler) PendingCatchUps(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(UserIDKey).(string)
	if !ok || userID == "" {
		respondWithError(w, http.StatusUnauthorized, "User not authenticated")
		return
	}
	items, err := h.danceService.PendingCatchUps(r.Context(), userID)
	if err != nil {
		writeDanceRecoveryError(w, userID, "pending catch-ups", err)
		return
	}
	respondWithJSON(w, http.StatusOK, map[string]interface{}{"data": items})
}

// CatchUpSteps: {"eventId","totalSteps","to"?,"from"?,"healthSteps"?,"sensorSteps"?,"platform"?} → {"eventId","steps"}.
func (h *DanceHandler) CatchUpSteps(w http.ResponseWriter, r *http.Request) {
	userID, ok := r.Context().Value(UserIDKey).(string)
	if !ok || userID == "" {
		respondWithError(w, http.StatusUnauthorized, "User not authenticated")
		return
	}
	var req ports.DanceCatchUpRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		respondWithError(w, http.StatusBadRequest, "Invalid payload")
		return
	}
	steps, err := h.danceService.CatchUpSteps(r.Context(), userID, req)
	if err != nil {
		writeDanceRecoveryError(w, userID, "catch-up", err)
		return
	}
	respondWithJSON(w, http.StatusOK, map[string]interface{}{"eventId": req.EventID, "steps": steps})
}

func writeDanceRecoveryError(w http.ResponseWriter, userID, what string, err error) {
	switch {
	case errors.Is(err, ports.ErrInvalidDanceSync):
		respondWithError(w, http.StatusBadRequest, "Datos inválidos")
	case errors.Is(err, ports.ErrDanceArrivalRejected):
		respondWithError(w, http.StatusUnprocessableEntity, "Esa ubicación no te pone en la fiesta a esa hora")
	case errors.Is(err, ports.ErrDanceCatchUpNotAllowed):
		respondWithError(w, http.StatusConflict, "No hay pasos para ponerse al día en esa fiesta")
	case errors.Is(err, ports.ErrDanceCatchUpTooEarly):
		// No es 409: las apps toman el 409 como "ya no corresponde" y no reintentan. Con 425 reintentan más tarde.
		w.Header().Set("Retry-After", "900")
		respondWithError(w, http.StatusTooEarly, "Todavía no: la puesta al día se acepta 2 h después del fin de la fiesta")
	case errors.Is(err, ports.ErrDanceRecoveryUnavailable):
		respondWithError(w, http.StatusNotImplemented, "No disponible")
	default:
		log.Printf("dance %s failed for user %s: %v", what, userID, err)
		respondWithError(w, http.StatusInternalServerError, "No se pudo guardar")
	}
}
