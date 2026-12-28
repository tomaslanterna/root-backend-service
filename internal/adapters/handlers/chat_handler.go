package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"log"
	"net/http"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"root-backend-service/internal/services/s3"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

type ChatHandler struct {
	chatService ports.ChatService
	s3Service   s3.S3Service
}

// signEventImage firma el flyer de las crews temporales cuando es una clave S3 (igual que en /v1/crews).
func (h *ChatHandler) signEventImage(ctx context.Context, chat *domain.Chat) {
	raw := strings.TrimSpace(chat.EventImage)
	if h.s3Service == nil || raw == "" || strings.HasPrefix(raw, "http") {
		return
	}
	if url, err := h.s3Service.GenerateViewUrl(ctx, raw, 7*24*time.Hour); err == nil {
		chat.EventImage = url
	}
}

func NewChatHandler(chatService ports.ChatService, s3Services ...s3.S3Service) *ChatHandler {
	h := &ChatHandler{
		chatService: chatService,
	}
	if len(s3Services) > 0 {
		h.s3Service = s3Services[0]
	}
	return h
}

func (h *ChatHandler) GetMessages(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	afterTimestamp := r.URL.Query().Get("after_timestamp")
	if before := r.URL.Query().Get("before"); before != "" {
		afterTimestamp = "before:" + before
	}
	if _, err := uuid.Parse(chatID); err != nil {
		respondWithError(w, 400, "Invalid chat ID")
		return
	}
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	messages, err := h.chatService.GetMessages(r.Context(), chatID, afterTimestamp, currentUserID)
	if err != nil {
		respondWithChatError(w, err)
		return
	}

	respondWithJSON(w, http.StatusOK, messages)
}

type SendMessageRequest struct {
	Content         string             `json:"content"`
	Type            domain.MessageType `json:"type"`
	ClientMessageID string             `json:"client_message_id"`
	// EventID: evento que se comparte desde la app (opcional). Vuelve en metadata.eventId.
	EventID string `json:"event_id"`
}

func (h *ChatHandler) SendMessage(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	var req SendMessageRequest
	r.Body = http.MaxBytesReader(w, r.Body, 32768)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondWithError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	if req.Type == "" {
		req.Type = domain.MessageTypeText
	}

	if _, err := uuid.Parse(chatID); err != nil {
		respondWithError(w, 400, "Invalid chat ID")
		return
	}
	msg, err := h.chatService.SendEventMessage(r.Context(), chatID, currentUserID, req.Content, req.Type, req.ClientMessageID, req.EventID)
	if err != nil {
		respondWithChatError(w, err)
		return
	}

	respondWithJSON(w, http.StatusCreated, msg)
}

func (h *ChatHandler) MarkMessagesRead(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	if err := h.chatService.MarkMessagesRead(r.Context(), chatID, currentUserID); err != nil {
		respondWithChatError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func respondWithChatError(w http.ResponseWriter, err error) {
	if errors.Is(err, domain.ErrBlocked) {
		respondWithBlocked(w)
		return
	}
	switch err.Error() {
	case "message content cannot be empty", "invalid message content or type", "invalid client_message_id", "invalid event_id", "invalid message cursor", "invalid message IDs":
		respondWithError(w, http.StatusBadRequest, err.Error())
	case "client_message_id already used":
		respondWithError(w, http.StatusConflict, err.Error())
	case "unauthorized: you are not a participant in this chat":
		respondWithError(w, http.StatusForbidden, err.Error())
	case "chat not found":
		respondWithError(w, http.StatusNotFound, err.Error())
	default:
		log.Printf("chat: %v", err)
		respondWithError(w, http.StatusInternalServerError, "No se pudo completar la acción en el chat")
	}
}

func (h *ChatHandler) AcknowledgeMessages(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IDs  []string `json:"message_ids"`
		Read bool     `json:"read"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondWithError(w, 400, "Invalid receipt")
		return
	}
	if _, err := uuid.Parse(chi.URLParam(r, "id")); err != nil {
		respondWithError(w, 400, "Invalid chat ID")
		return
	}
	if err := h.chatService.AcknowledgeMessages(r.Context(), chi.URLParam(r, "id"), r.Context().Value(UserIDKey).(string), req.IDs, req.Read); err != nil {
		respondWithChatError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *ChatHandler) GetUserChats(w http.ResponseWriter, r *http.Request) {
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	chats, err := h.chatService.GetUserChats(r.Context(), currentUserID)
	if err != nil {
		respondWithInternalError(w, r, "No se pudieron cargar los chats", err)
		return
	}
	for i := range chats {
		h.signEventImage(r.Context(), &chats[i])
	}

	respondWithJSON(w, http.StatusOK, chats)
}

func (h *ChatHandler) GetChatByID(w http.ResponseWriter, r *http.Request) {
	chatID := chi.URLParam(r, "id")
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	chat, err := h.chatService.GetChatByID(r.Context(), chatID, currentUserID)
	if err != nil {
		respondWithChatError(w, err)
		return
	}

	respondWithJSON(w, http.StatusOK, chat)
}

type CreateDirectChatRequest struct {
	TargetUserID string `json:"target_user_id"`
}

func (h *ChatHandler) CreateDirectChat(w http.ResponseWriter, r *http.Request) {
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	var req CreateDirectChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondWithError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	if req.TargetUserID == "" {
		respondWithError(w, http.StatusBadRequest, "target_user_id is required")
		return
	}

	if _, err := uuid.Parse(req.TargetUserID); err != nil {
		respondWithError(w, http.StatusBadRequest, "target_user_id is invalid")
		return
	}

	chat, err := h.chatService.GetOrCreateDirectChat(r.Context(), currentUserID, req.TargetUserID)
	if errors.Is(err, domain.ErrBlocked) {
		respondWithBlocked(w)
		return
	}
	switch {
	case errors.Is(err, domain.ErrInvalidDirectChat):
		respondWithError(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, domain.ErrUserNotFound):
		respondWithError(w, http.StatusNotFound, "user not found")
		return
	case err != nil:
		respondWithError(w, http.StatusInternalServerError, err.Error())
		return
	}

	respondWithJSON(w, http.StatusOK, chat)
}
