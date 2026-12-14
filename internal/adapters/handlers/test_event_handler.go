package handlers

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/go-chi/chi/v5"
)

// Eventos de prueba ocultos: GET/POST/DELETE /v1/test-events. Solo para testers (event_testers, se cargan a mano);
// para el resto 403 forbidden. Ver domain/test_event.go.
type TestEventHandler struct {
	service ports.TestEventService
}

func NewTestEventHandler(service ports.TestEventService) *TestEventHandler {
	return &TestEventHandler{service: service}
}

// writeTestEventError: errores con el formato estándar {"status","message","code"}.
func writeTestEventError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	switch {
	case errors.As(err, &validation):
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", validation.Message)
	case errors.Is(err, domain.ErrNotEventTester):
		respondWithAPIError(w, http.StatusForbidden, "forbidden", "Los eventos de prueba son solo para testers")
	case errors.Is(err, domain.ErrEventNotFound):
		respondWithAPIError(w, http.StatusNotFound, "event_not_found", "Evento de prueba no encontrado")
	default:
		log.Printf("test events: %v", err)
		respondWithAPIError(w, http.StatusInternalServerError, "internal_error", "Error interno")
	}
}

// List: GET /v1/test-events → {"events": [Event...]}.
func (h *TestEventHandler) List(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	events, err := h.service.List(r.Context(), userID)
	if err != nil {
		writeTestEventError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	respondWithJSON(w, http.StatusOK, map[string]interface{}{"events": events})
}

// Create: POST /v1/test-events → 201 con el Event. Ver ports.CreateTestEventRequest.
func (h *TestEventHandler) Create(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	var req ports.CreateTestEventRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil {
		// Primero el permiso: a quien no es tester no se le explica el formato del body.
		if err := h.service.RequireTester(r.Context(), userID); err != nil {
			writeTestEventError(w, err)
			return
		}
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Cuerpo inválido")
		return
	}
	event, err := h.service.Create(r.Context(), userID, req)
	if err != nil {
		writeTestEventError(w, err)
		return
	}
	respondWithJSON(w, http.StatusCreated, event)
}

// Delete: DELETE /v1/test-events/{id} → 204. 404 si el evento no existe o no es de prueba.
func (h *TestEventHandler) Delete(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	if err := h.service.Delete(r.Context(), userID, chi.URLParam(r, "id")); err != nil {
		writeTestEventError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// requireVisibleEvent responde 404 en las rutas /events/{param}/... cuando el evento es de prueba y quien pide no es
// tester. Va después de AuthMiddleware u OptionalAuthMiddleware (lee el usuario del contexto). Un id que no es UUID
// o un evento que no existe pasan: cada handler responde su propio error. Sin checker no filtra (solo en tests).
func requireVisibleEvent(checker ports.EventVisibilityChecker, param string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if checker == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			userID, _ := r.Context().Value(UserIDKey).(string)
			visible, err := checker.EventVisibleTo(r.Context(), chi.URLParam(r, param), userID)
			if err != nil {
				respondWithInternalError(w, r, "Error obteniendo el evento", err)
				return
			}
			if !visible {
				respondWithError(w, http.StatusNotFound, "Evento no encontrado")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
