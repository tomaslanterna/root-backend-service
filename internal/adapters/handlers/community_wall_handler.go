package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"root-backend-service/internal/services/s3"
)

// CommunityWallHandler expone el muro de una comunidad (/v1/communities/{id}/wall...). Todo pide sesión y ser miembro.
type CommunityWallHandler struct {
	service ports.CommunityWallService
	s3      s3.S3Service
}

func NewCommunityWallHandler(service ports.CommunityWallService, s3Service s3.S3Service) *CommunityWallHandler {
	return &CommunityWallHandler{service: service, s3: s3Service}
}

func wallUserID(w http.ResponseWriter, r *http.Request) (string, bool) {
	userID, _ := r.Context().Value(UserIDKey).(string)
	if userID == "" {
		respondWithError(w, http.StatusUnauthorized, "Usuario no autenticado")
		return "", false
	}
	return userID, true
}

// decodeStrictJSON lee un JSON chico y estricto (sin campos de más ni basura al final).
func decodeStrictJSON(w http.ResponseWriter, r *http.Request, maxBytes int64, target any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		respondWithError(w, http.StatusBadRequest, "Cuerpo de solicitud inválido")
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		respondWithError(w, http.StatusBadRequest, "Cuerpo de solicitud inválido")
		return false
	}
	return true
}

func respondWallError(w http.ResponseWriter, err error, invalidMessage string) {
	switch {
	case errors.Is(err, domain.ErrContentPolicyViolation):
		respondWithContentPolicy(w)
	case errors.Is(err, domain.ErrCommunityInvalid):
		respondWithError(w, http.StatusBadRequest, invalidMessage)
	case errors.Is(err, domain.ErrCommunityForbidden):
		respondWithError(w, http.StatusForbidden, "Tenés que ser miembro de la comunidad para usar el muro")
	case errors.Is(err, domain.ErrCommunityNotFound):
		respondWithError(w, http.StatusNotFound, "Comunidad no encontrada")
	case errors.Is(err, domain.ErrCommunityTargetNotFound):
		respondWithError(w, http.StatusNotFound, "Publicación no encontrada")
	default:
		respondWithError(w, http.StatusInternalServerError, "No pudimos completar la acción en el muro")
	}
}

func (h *CommunityWallHandler) signKey(ctx context.Context, key string) string {
	if h.s3 == nil || key == "" || strings.HasPrefix(key, "http") {
		return key
	}
	if url, err := h.s3.GenerateViewUrl(ctx, key, 7*24*time.Hour); err == nil {
		return url
	}
	return key
}

func (h *CommunityWallHandler) signPost(ctx context.Context, post *domain.WallPost) {
	post.AuthorAvatar = h.signKey(ctx, post.AuthorAvatar)
	if post.HeaderImageURL != nil && *post.HeaderImageURL != "" {
		signed := h.signKey(ctx, *post.HeaderImageURL)
		post.HeaderImageURL = &signed
	}
}

func (h *CommunityWallHandler) signComment(ctx context.Context, comment *domain.EventComment) {
	if comment.AuthorAvatar != nil {
		signed := h.signKey(ctx, *comment.AuthorAvatar)
		comment.AuthorAvatar = &signed
	}
}

// GET /v1/communities/{id}/wall?limit=10&offset=0
func (h *CommunityWallHandler) ListWall(w http.ResponseWriter, r *http.Request) {
	userID, ok := wallUserID(w, r)
	if !ok {
		return
	}
	limit, offset, err := parseCommunityPagination(r, 10)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, err.Error())
		return
	}
	posts, total, err := h.service.ListWall(r.Context(), chi.URLParam(r, "id"), userID, limit, offset)
	if err != nil {
		respondWallError(w, err, "Solicitud inválida")
		return
	}
	for i := range posts {
		h.signPost(r.Context(), &posts[i])
	}
	respondWithJSON(w, http.StatusOK, map[string]any{
		"data": posts,
		// Último anuncio de la página: el front lo marca como leído (igual que /announcements).
		"readThroughPostId": latestWallAnnouncementID(posts),
		"meta":              map[string]any{"total": total, "limit": limit, "offset": offset, "hasMore": offset+len(posts) < total},
	})
}

func latestWallAnnouncementID(posts []domain.WallPost) string {
	var latest *domain.WallPost
	for i := range posts {
		post := &posts[i]
		if post.Kind != domain.WallPostKindAnnouncement {
			continue
		}
		if latest == nil || post.Timestamp.After(latest.Timestamp) || (post.Timestamp.Equal(latest.Timestamp) && post.ID > latest.ID) {
			latest = post
		}
	}
	if latest == nil {
		return ""
	}
	return latest.ID
}

// POST /v1/communities/{id}/wall  {"content": "..."} — solo texto.
func (h *CommunityWallHandler) CreateWallPost(w http.ResponseWriter, r *http.Request) {
	userID, ok := wallUserID(w, r)
	if !ok {
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if !decodeStrictJSON(w, r, 16384, &body) {
		return
	}
	post, err := h.service.CreateWallPost(r.Context(), chi.URLParam(r, "id"), userID, body.Content)
	if err != nil {
		respondWallError(w, err, "La publicación tiene que tener texto (hasta 2000 caracteres)")
		return
	}
	h.signPost(r.Context(), post)
	respondWithJSON(w, http.StatusCreated, post)
}

// POST /v1/communities/{id}/wall/{postID}/like — pone o saca el me gusta.
func (h *CommunityWallHandler) ToggleLike(w http.ResponseWriter, r *http.Request) {
	userID, ok := wallUserID(w, r)
	if !ok {
		return
	}
	liked, count, err := h.service.ToggleLike(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "postID"), userID)
	if err != nil {
		respondWallError(w, err, "Solicitud inválida")
		return
	}
	respondWithJSON(w, http.StatusOK, map[string]any{"liked": liked, "likesCount": count})
}

// POST /v1/communities/{id}/wall/{postID}/reactions  {"emoji": "🔥"} — pone o saca esa reacción.
func (h *CommunityWallHandler) ToggleReaction(w http.ResponseWriter, r *http.Request) {
	userID, ok := wallUserID(w, r)
	if !ok {
		return
	}
	var body struct {
		Emoji string `json:"emoji"`
	}
	if !decodeStrictJSON(w, r, 256, &body) {
		return
	}
	reactions, err := h.service.ToggleReaction(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "postID"), userID, body.Emoji)
	if err != nil {
		respondWallError(w, err, "La reacción tiene que ser un solo emoji")
		return
	}
	respondWithJSON(w, http.StatusOK, map[string]any{"reactions": reactions})
}

// GET /v1/communities/{id}/wall/{postID}/comments?limit=50&offset=0 — del más viejo al más nuevo.
func (h *CommunityWallHandler) ListComments(w http.ResponseWriter, r *http.Request) {
	userID, ok := wallUserID(w, r)
	if !ok {
		return
	}
	limit := getQueryInt(r, "limit", 50)
	if limit > 100 {
		limit = 100
	}
	offset := 0
	if raw := r.URL.Query().Get("offset"); raw != "" && raw != "0" {
		offset = getQueryInt(r, "offset", 0)
	}
	comments, total, err := h.service.ListComments(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "postID"), userID, limit, offset)
	if err != nil {
		respondWallError(w, err, "Solicitud inválida")
		return
	}
	for i := range comments {
		h.signComment(r.Context(), &comments[i])
	}
	respondWithJSON(w, http.StatusOK, map[string]any{
		"data": comments,
		"meta": map[string]any{"total": total, "limit": limit, "offset": offset, "hasMore": offset+len(comments) < total},
	})
}

// POST /v1/communities/{id}/wall/{postID}/comments  {"content": "..."}
func (h *CommunityWallHandler) CreateComment(w http.ResponseWriter, r *http.Request) {
	userID, ok := wallUserID(w, r)
	if !ok {
		return
	}
	var body struct {
		Content string `json:"content"`
	}
	if !decodeStrictJSON(w, r, 8192, &body) {
		return
	}
	comment, err := h.service.CreateComment(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "postID"), userID, body.Content)
	if err != nil {
		respondWallError(w, err, "El comentario tiene que tener texto (hasta 1000 caracteres)")
		return
	}
	h.signComment(r.Context(), comment)
	respondWithJSON(w, http.StatusCreated, comment)
}
