package handlers

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/services/s3"

	"github.com/go-chi/chi/v5"
)

// maxCommunityCoverBytes: la app manda la portada ya recortada a 1500×600 en JPEG (unos cientos de KB);
// 5 MB deja margen para una imagen subida tal cual.
const maxCommunityCoverBytes = 5 << 20

// WithStorage le da al handler el S3 para subir portadas y firmar las que se guardaron como clave.
func (h *CommunityHandler) WithStorage(storage s3.S3Service) *CommunityHandler {
	h.storage = storage
	return h
}

// signCover cambia una portada guardada como clave de S3 por una URL firmada (las URLs http quedan igual).
// Si no se puede firmar queda vacía y la app usa su portada por defecto.
func (h *CommunityHandler) signCover(ctx context.Context, community *domain.Community) {
	if community == nil {
		return
	}
	raw := strings.TrimSpace(community.CoverImageURL)
	if raw == "" || strings.HasPrefix(raw, "http") {
		return
	}
	signed := signStoredImage(ctx, h.storage, &raw)
	if signed == nil || !strings.HasPrefix(*signed, "http") {
		community.CoverImageURL = ""
		return
	}
	community.CoverImageURL = *signed
}

func (h *CommunityHandler) signCovers(ctx context.Context, communities []domain.Community) {
	for i := range communities {
		h.signCover(ctx, &communities[i])
	}
}

// PUT /v1/communities/{id}/cover (multipart, campo "image") — cambia la portada. Solo quien gestiona la
// comunidad (dueño, managers o ADMIN). Devuelve la comunidad con la portada nueva.
func (h *CommunityHandler) UploadCover(w http.ResponseWriter, r *http.Request) {
	userID, _ := r.Context().Value(UserIDKey).(string)
	if userID == "" {
		respondWithError(w, http.StatusUnauthorized, "Usuario no autenticado")
		return
	}
	if h.storage == nil {
		respondWithError(w, http.StatusServiceUnavailable, "No se pueden subir imágenes en este momento")
		return
	}
	identifier := chi.URLParam(r, "id")
	// Permiso antes de leer el archivo: alguien sin permiso no llega a subir nada a S3.
	community, err := h.communityService.GetCommunity(r.Context(), identifier, userID)
	if err != nil {
		respondWithCommunityError(w, err)
		return
	}
	if !community.CanPublish {
		respondWithCommunityError(w, domain.ErrCommunityForbidden)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxCommunityCoverBytes+(1<<20))
	if err := r.ParseMultipartForm(maxCommunityCoverBytes); err != nil {
		respondWithError(w, http.StatusBadRequest, "La imagen es demasiado grande o no se pudo leer")
		return
	}
	file, _, err := r.FormFile("image")
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Falta la imagen")
		return
	}
	defer file.Close()
	data, contentType, ext, err := readImageUpload(file, maxCommunityCoverBytes, false)
	if err != nil {
		status, message := imageUploadErrorStatus(err)
		respondWithError(w, status, message)
		return
	}

	key := fmt.Sprintf("communities/%s/cover/%d.%s", community.ID, time.Now().UnixNano(), ext)
	if _, err := h.storage.UploadToS3(r.Context(), bytes.NewReader(data), key, contentType); err != nil {
		log.Printf("community cover upload %s: %v", community.ID, err)
		respondWithError(w, http.StatusInternalServerError, "No pudimos subir la portada")
		return
	}
	updated, err := h.communityService.SetCommunityCover(r.Context(), community.ID, userID, key)
	if err != nil {
		respondWithCommunityError(w, err)
		return
	}
	h.signCover(r.Context(), updated)
	respondWithJSON(w, http.StatusOK, updated)
}

// DELETE /v1/communities/{id}/cover — quita la portada (la app vuelve a la de por defecto). Mismo permiso.
func (h *CommunityHandler) RemoveCover(w http.ResponseWriter, r *http.Request) {
	userID, _ := r.Context().Value(UserIDKey).(string)
	if userID == "" {
		respondWithError(w, http.StatusUnauthorized, "Usuario no autenticado")
		return
	}
	updated, err := h.communityService.SetCommunityCover(r.Context(), chi.URLParam(r, "id"), userID, "")
	if err != nil {
		respondWithCommunityError(w, err)
		return
	}
	h.signCover(r.Context(), updated)
	respondWithJSON(w, http.StatusOK, updated)
}
