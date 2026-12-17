package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"root-backend-service/internal/services/s3"
)

// Links de RRPP. Ver domain/rrpp_referral.go.
//
//	POST /v1/rrpp/referrals            {"rp","eventId"?} → {"event","signup"}: la app cuenta un "voy" o una cuenta nueva
//	GET  /v1/rrpp/me                   → RRPPPanel (solo RRPP/ADMIN)
//	GET  /v1/events/{id}/rrpp-ranking  → RRPPRanking (ADMIN y los RRPP que figuran en él)
type RRPPReferralHandler struct {
	service ports.RRPPReferralService
	s3      s3.S3Service
	avatars *avatarURLCache
}

func NewRRPPReferralHandler(service ports.RRPPReferralService, s3Service s3.S3Service) *RRPPReferralHandler {
	return &RRPPReferralHandler{service: service, s3: s3Service, avatars: &avatarURLCache{entries: map[string]cachedAvatarURL{}}}
}

func writeRRPPReferralError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	switch {
	case errors.As(err, &validation):
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", validation.Message)
	case errors.Is(err, domain.ErrRRPPPanelForbidden):
		respondWithAPIError(w, http.StatusForbidden, "forbidden", "Solo los RRPP tienen panel")
	case errors.Is(err, domain.ErrRRPPRankingForbidden):
		respondWithAPIError(w, http.StatusForbidden, "forbidden", "No participás como RRPP en este evento")
	case errors.Is(err, domain.ErrEventNotFound):
		respondWithAPIError(w, http.StatusNotFound, "event_not_found", "Evento no encontrado")
	default:
		log.Printf("rrpp referrals: %v", err)
		respondWithAPIError(w, http.StatusInternalServerError, "internal_error", "Error interno")
	}
}

func viewerID(r *http.Request) string {
	id, _ := r.Context().Value(UserIDKey).(string)
	return id
}

func (h *RRPPReferralHandler) Claim(w http.ResponseWriter, r *http.Request) {
	userID := viewerID(r)
	if userID == "" {
		respondWithAPIError(w, http.StatusUnauthorized, "unauthorized", "Usuario no autenticado")
		return
	}
	var claim domain.RRPPReferralClaim
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if err := json.NewDecoder(r.Body).Decode(&claim); err != nil {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Cuerpo de solicitud inválido")
		return
	}
	if len(claim.EventID) > 200 {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "eventId inválido")
		return
	}
	result, err := h.service.Claim(r.Context(), userID, claim)
	if err != nil {
		writeRRPPReferralError(w, err)
		return
	}
	respondWithJSON(w, http.StatusOK, result)
}

func (h *RRPPReferralHandler) Panel(w http.ResponseWriter, r *http.Request) {
	userID := viewerID(r)
	if userID == "" {
		respondWithAPIError(w, http.StatusUnauthorized, "unauthorized", "Usuario no autenticado")
		return
	}
	panel, err := h.service.Panel(r.Context(), userID)
	if err != nil {
		writeRRPPReferralError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	respondWithJSON(w, http.StatusOK, panel)
}

func (h *RRPPReferralHandler) EventRanking(w http.ResponseWriter, r *http.Request) {
	userID := viewerID(r)
	if userID == "" {
		respondWithAPIError(w, http.StatusUnauthorized, "unauthorized", "Usuario no autenticado")
		return
	}
	ranking, err := h.service.EventRanking(r.Context(), userID, chi.URLParam(r, "id"))
	if err != nil {
		writeRRPPReferralError(w, err)
		return
	}
	// El ranking viene del caché del servicio: se firma una copia para no guardar URLs firmadas ahí.
	out := *ranking
	out.RRPPs = append([]domain.RRPPRankingEntry(nil), ranking.RRPPs...)
	h.signAvatars(r.Context(), out.RRPPs)
	w.Header().Set("Cache-Control", "private, no-store")
	respondWithJSON(w, http.StatusOK, out)
}

func (h *RRPPReferralHandler) signAvatars(ctx context.Context, entries []domain.RRPPRankingEntry) {
	for i := range entries {
		avatar := entries[i].AvatarURL
		if avatar == nil || *avatar == "" || strings.HasPrefix(*avatar, "http") {
			continue
		}
		if h.s3 == nil {
			entries[i].AvatarURL = nil
			continue
		}
		if url, ok := h.avatars.get(*avatar); ok {
			entries[i].AvatarURL = &url
			continue
		}
		url, err := h.s3.GenerateViewUrl(ctx, *avatar, avatarURLExpiry)
		if err != nil {
			entries[i].AvatarURL = nil
			continue
		}
		h.avatars.put(*avatar, url)
		entries[i].AvatarURL = &url
	}
}
