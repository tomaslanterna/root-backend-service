package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"root-backend-service/internal/services/s3"
)

// Link de entradas de cada RRPP oficial (Ajustes → "Mis links de entradas" en la app). Es el que abre
// "Ir a la ticketera" en la hoja del RRPP en el detalle del evento (`rrpps[].ticketUrl`).
//
//	GET    /v1/rrpp/me/ticket-links                       → RRPPTicketLinks: eventos próximos o en curso donde soy RRPP oficial
//	GET    /v1/rrpp/ticket-links                          → RRPPAllTicketLinks: los de todos los RRPP oficiales (solo ADMIN)
//	PUT    /v1/events/{id}/rrpps/{userId}/ticket-url      {"ticketUrl"} → RRPPTicketLink
//	DELETE /v1/events/{id}/rrpps/{userId}/ticket-url      → 204 (vuelve a usarse el link del evento)
//
// {userId} puede ser "me". Lo cambia el propio RRPP o un ADMIN.
type RRPPTicketLinkHandler struct {
	service ports.EventRRPPService
	s3      s3.S3Service
}

func NewRRPPTicketLinkHandler(service ports.EventRRPPService, s3Service s3.S3Service) *RRPPTicketLinkHandler {
	return &RRPPTicketLinkHandler{service: service, s3: s3Service}
}

func writeRRPPTicketLinkError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	switch {
	case errors.As(err, &validation):
		respondWithAPIError(w, http.StatusBadRequest, "invalid_ticket_url", validation.Message)
	case errors.Is(err, domain.ErrInvalidID):
		respondWithAPIError(w, http.StatusBadRequest, "invalid_id", "Id inválido")
	case errors.Is(err, domain.ErrRRPPTicketLinkForbidden):
		respondWithAPIError(w, http.StatusForbidden, "forbidden", "Solo el RRPP o un administrador pueden cambiar este link")
	case errors.Is(err, domain.ErrRRPPNotAssigned):
		respondWithAPIError(w, http.StatusNotFound, "rrpp_not_assigned", "No sos RRPP oficial de este evento")
	default:
		log.Printf("rrpp ticket links: %v", err)
		respondWithAPIError(w, http.StatusInternalServerError, "internal_error", "Error interno")
	}
}

func (h *RRPPTicketLinkHandler) MyTicketLinks(w http.ResponseWriter, r *http.Request) {
	userID := viewerID(r)
	if userID == "" {
		respondWithAPIError(w, http.StatusUnauthorized, "unauthorized", "Usuario no autenticado")
		return
	}
	links, err := h.service.MyTicketLinks(r.Context(), userID)
	if err != nil {
		writeRRPPTicketLinkError(w, err)
		return
	}
	for i := range links.Events {
		h.signFlyer(r.Context(), &links.Events[i])
	}
	w.Header().Set("Cache-Control", "private, no-store")
	respondWithJSON(w, http.StatusOK, links)
}

func (h *RRPPTicketLinkHandler) AllTicketLinks(w http.ResponseWriter, r *http.Request) {
	userID := viewerID(r)
	if userID == "" {
		respondWithAPIError(w, http.StatusUnauthorized, "unauthorized", "Usuario no autenticado")
		return
	}
	links, err := h.service.AllTicketLinks(r.Context(), userID)
	if err != nil {
		if errors.Is(err, domain.ErrRRPPTicketLinkForbidden) {
			respondWithAPIError(w, http.StatusForbidden, "forbidden", "Solo un administrador puede ver los links de todos los RRPP")
			return
		}
		writeRRPPTicketLinkError(w, err)
		return
	}
	for i := range links.Events {
		h.signFlyer(r.Context(), &links.Events[i].RRPPAssignedEvent)
		for j := range links.Events[i].RRPPs {
			h.signAvatar(r.Context(), &links.Events[i].RRPPs[j].AvatarURL)
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	respondWithJSON(w, http.StatusOK, links)
}

// signFlyer cambia la clave de S3 del flyer por una URL firmada ("" si no se puede firmar).
func (h *RRPPTicketLinkHandler) signFlyer(ctx context.Context, event *domain.RRPPAssignedEvent) {
	flyer := event.FlyerURL
	if flyer == "" || strings.HasPrefix(flyer, "http") {
		return
	}
	event.FlyerURL = ""
	if h.s3 != nil {
		if url, err := h.s3.GenerateViewUrl(ctx, flyer, 7*24*time.Hour); err == nil {
			event.FlyerURL = url
		}
	}
}

// signAvatar cambia la clave de S3 del avatar por una URL firmada (nil si no se puede firmar).
func (h *RRPPTicketLinkHandler) signAvatar(ctx context.Context, avatar **string) {
	if *avatar == nil || **avatar == "" || strings.HasPrefix(**avatar, "http") {
		return
	}
	raw := **avatar
	*avatar = nil
	if h.s3 != nil {
		if url, err := h.s3.GenerateViewUrl(ctx, raw, avatarURLExpiry); err == nil {
			*avatar = &url
		}
	}
}

// target devuelve quién pide y de qué RRPP es el link ("me" es quien pide).
func (h *RRPPTicketLinkHandler) target(w http.ResponseWriter, r *http.Request) (viewer, rrpp string, ok bool) {
	viewer = viewerID(r)
	if viewer == "" {
		respondWithAPIError(w, http.StatusUnauthorized, "unauthorized", "Usuario no autenticado")
		return "", "", false
	}
	rrpp = strings.TrimSpace(chi.URLParam(r, "userId"))
	if strings.EqualFold(rrpp, "me") {
		rrpp = viewer
	}
	return viewer, rrpp, true
}

func (h *RRPPTicketLinkHandler) SetTicketURL(w http.ResponseWriter, r *http.Request) {
	viewer, rrpp, ok := h.target(w, r)
	if !ok {
		return
	}
	var body struct {
		TicketURL string `json:"ticketUrl"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Cuerpo de solicitud inválido")
		return
	}
	link, err := h.service.SetTicketURL(r.Context(), viewer, chi.URLParam(r, "id"), rrpp, body.TicketURL)
	if err != nil {
		writeRRPPTicketLinkError(w, err)
		return
	}
	respondWithJSON(w, http.StatusOK, link)
}

func (h *RRPPTicketLinkHandler) ClearTicketURL(w http.ResponseWriter, r *http.Request) {
	viewer, rrpp, ok := h.target(w, r)
	if !ok {
		return
	}
	if err := h.service.ClearTicketURL(r.Context(), viewer, chi.URLParam(r, "id"), rrpp); err != nil {
		writeRRPPTicketLinkError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
