package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"root-backend-service/internal/services/s3"
)

// "Buscar a la crew" en la fiesta. Ver domain/crew_finder.go.
//
//	GET    /v1/crews/{id}/finder        → CrewFinderState (sin ubicaciones si no compartís la tuya)
//	PUT    /v1/crews/{id}/finder        → empieza o renueva lo que compartís y devuelve el estado (cada ~4 s)
//	DELETE /v1/crews/{id}/finder        → 204, deja de compartir
//	POST   /v1/crews/{id}/finder/ping   → 202 {"userId"}: push "te está buscando"
//	PUT    /v1/crews/{id}/finder/auto   {"enabled"} → estado: "compartir en las fiestas" en esa crew
//	GET    /v1/finder/auto-share        → {"enabled"}: "compartir en las fiestas" para todas las crews
//	PUT    /v1/finder/auto-share        {"enabled"} → {"enabled"}: un solo sí (o apagarlo en todas)
//	POST   /v1/finder/auto-share        {"lat","lng","accuracy","observedAt"} → {"crews":n}: la app al abrirse
//	POST   /v1/finder/background        {"uwb"} → CrewFinderBackgroundState: la app nativa, también bloqueada
type CrewFinderHandler struct {
	service ports.CrewFinderService
	s3      s3.S3Service
	avatars *avatarURLCache
}

func NewCrewFinderHandler(service ports.CrewFinderService, s3Service s3.S3Service) *CrewFinderHandler {
	return &CrewFinderHandler{service: service, s3: s3Service, avatars: &avatarURLCache{entries: map[string]cachedAvatarURL{}}}
}

func writeCrewFinderError(w http.ResponseWriter, err error) {
	var validation *domain.ValidationError
	switch {
	case errors.As(err, &validation):
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", validation.Message)
	case errors.Is(err, domain.ErrCrewFinderNotMember):
		respondWithAPIError(w, http.StatusNotFound, "crew_not_found", "No sos parte de esta crew")
	case errors.Is(err, domain.ErrCrewFinderPeer):
		respondWithAPIError(w, http.StatusNotFound, "member_not_found", "Esa persona no está en la crew")
	case errors.Is(err, domain.ErrCrewFinderSelf):
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "No te podés avisar a vos")
	default:
		log.Printf("crew finder: %v", err)
		respondWithAPIError(w, http.StatusInternalServerError, "internal_error", "Error interno")
	}
}

func (h *CrewFinderHandler) respondState(w http.ResponseWriter, r *http.Request, state *domain.CrewFinderState) {
	h.signAvatars(r.Context(), state.Members)
	w.Header().Set("Cache-Control", "private, no-store")
	respondWithJSON(w, http.StatusOK, state)
}

func (h *CrewFinderHandler) State(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	state, err := h.service.State(r.Context(), chi.URLParam(r, "id"), userID)
	if err != nil {
		writeCrewFinderError(w, err)
		return
	}
	h.respondState(w, r, state)
}

func (h *CrewFinderHandler) Share(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	var req ports.CrewFinderShareRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 96<<10)).Decode(&req); err != nil {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Cuerpo inválido")
		return
	}
	state, err := h.service.Share(r.Context(), chi.URLParam(r, "id"), userID, req)
	if err != nil {
		writeCrewFinderError(w, err)
		return
	}
	h.respondState(w, r, state)
}

func (h *CrewFinderHandler) Stop(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	if err := h.service.Stop(r.Context(), chi.URLParam(r, "id"), userID); err != nil {
		writeCrewFinderError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *CrewFinderHandler) Ping(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	var req struct {
		UserID string `json:"userId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Cuerpo inválido")
		return
	}
	target := strings.TrimSpace(req.UserID)
	if err := h.service.Ping(r.Context(), chi.URLParam(r, "id"), userID, target); err != nil {
		writeCrewFinderError(w, err)
		return
	}
	respondWithJSON(w, http.StatusAccepted, map[string]string{"userId": target})
}

func (h *CrewFinderHandler) SetAutoShare(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.Enabled == nil {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Falta enabled")
		return
	}
	state, err := h.service.SetAutoShare(r.Context(), chi.URLParam(r, "id"), userID, *req.Enabled)
	if err != nil {
		writeCrewFinderError(w, err)
		return
	}
	h.respondState(w, r, state)
}

func (h *CrewFinderHandler) AutoShare(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	var req ports.CrewFinderShareRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Cuerpo inválido")
		return
	}
	crews, err := h.service.AutoShare(r.Context(), userID, req)
	if err != nil {
		writeCrewFinderError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	respondWithJSON(w, http.StatusOK, map[string]int{"crews": crews})
}

// GlobalAutoShare: GET /v1/finder/auto-share → {"enabled"}.
func (h *CrewFinderHandler) GlobalAutoShare(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	enabled, err := h.service.GlobalAutoShare(r.Context(), userID)
	if err != nil {
		writeCrewFinderError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	respondWithJSON(w, http.StatusOK, map[string]bool{"enabled": enabled})
}

// SetGlobalAutoShare: PUT /v1/finder/auto-share {"enabled"} → {"enabled"}.
func (h *CrewFinderHandler) SetGlobalAutoShare(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil || req.Enabled == nil {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Falta enabled")
		return
	}
	enabled, err := h.service.SetGlobalAutoShare(r.Context(), userID, *req.Enabled)
	if err != nil {
		writeCrewFinderError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	respondWithJSON(w, http.StatusOK, map[string]bool{"enabled": enabled})
}

// Background: POST /v1/finder/background {"uwb":[{"userId","token"}], "lat"?, "lng"?, "accuracy"?, "observedAt"?,
// "nearby"?} → CrewFinderBackgroundState. Lo llama la app nativa de iOS durante una fiesta, también con el teléfono
// bloqueado (ver domain/crew_finder_background.go). Con "nearby": true trae las claves del Bluetooth directo.
func (h *CrewFinderHandler) Background(w http.ResponseWriter, r *http.Request) {
	userID, ok := apiUser(w, r)
	if !ok {
		return
	}
	var req ports.CrewFinderBackgroundRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 96<<10)).Decode(&req); err != nil {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Cuerpo inválido")
		return
	}
	state, err := h.service.Background(r.Context(), userID, req)
	if err != nil {
		writeCrewFinderError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	respondWithJSON(w, http.StatusOK, state)
}

// signAvatars firma las fotos guardadas como clave de S3. La pantalla pide el estado cada ~4 s: con una URL nueva
// en cada respuesta el teléfono volvería a bajar cada foto, así que la firma se reutiliza por avatarURLReuse.
func (h *CrewFinderHandler) signAvatars(ctx context.Context, members []domain.CrewFinderMember) {
	if h.s3 == nil {
		return
	}
	for i := range members {
		avatar := members[i].AvatarURL
		if avatar == nil || *avatar == "" || strings.HasPrefix(*avatar, "http") {
			continue
		}
		if url, ok := h.avatars.get(*avatar); ok {
			members[i].AvatarURL = &url
			continue
		}
		url, err := h.s3.GenerateViewUrl(ctx, *avatar, avatarURLExpiry)
		if err != nil {
			members[i].AvatarURL = nil
			continue
		}
		h.avatars.put(*avatar, url)
		members[i].AvatarURL = &url
	}
}

const (
	avatarURLExpiry = 24 * time.Hour
	// avatarURLReuse: menos que avatarURLExpiry, para que una URL entregada siga sirviendo varias horas.
	avatarURLReuse        = 12 * time.Hour
	avatarURLCacheMaxSize = 4096
)

type cachedAvatarURL struct {
	url     string
	expires time.Time
}

type avatarURLCache struct {
	mu      sync.Mutex
	entries map[string]cachedAvatarURL
}

func (c *avatarURLCache) get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || time.Now().After(entry.expires) {
		return "", false
	}
	return entry.url, true
}

func (c *avatarURLCache) put(key, url string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= avatarURLCacheMaxSize {
		now := time.Now()
		for k, v := range c.entries {
			if now.After(v.expires) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= avatarURLCacheMaxSize {
			c.entries = map[string]cachedAvatarURL{}
		}
	}
	c.entries[key] = cachedAvatarURL{url: url, expires: time.Now().Add(avatarURLReuse)}
}
