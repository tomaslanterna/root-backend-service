package services

import (
	"context"
	"errors"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

type chatService struct {
	chatRepo    ports.ChatRepository
	messageRepo ports.MessageRepository
	blocks      ports.BlockRepository
}

// UseChatBlocks impide abrir chats directos y escribir en ellos cuando hay un bloqueo entre las dos personas.
func UseChatBlocks(service ports.ChatService, blocks ports.BlockRepository) {
	if s, ok := service.(*chatService); ok {
		s.blocks = blocks
	}
}

func (s *chatService) blockedEitherWay(ctx context.Context, userID, otherID string) error {
	if s.blocks == nil || otherID == "" {
		return nil
	}
	byUser, byOther, err := s.blocks.BlockState(ctx, userID, otherID)
	if err != nil {
		return err
	}
	if byUser || byOther {
		return domain.ErrBlocked
	}
	return nil
}

func NewChatService(chatRepo ports.ChatRepository, messageRepo ports.MessageRepository) ports.ChatService {
	return &chatService{
		chatRepo:    chatRepo,
		messageRepo: messageRepo,
	}
}

func (s *chatService) GetMessages(ctx context.Context, chatID string, afterTimestamp string, currentUserID string) ([]domain.Message, error) {
	if _, err := s.getAuthorizedChat(ctx, chatID, currentUserID); err != nil {
		return nil, err
	}
	if afterTimestamp != "" && !strings.HasPrefix(afterTimestamp, "id:") {
		value := strings.TrimPrefix(afterTimestamp, "before:")
		parts := strings.Split(value, "|")
		if strings.HasPrefix(afterTimestamp, "before:") {
			if len(parts) != 2 {
				return nil, errors.New("invalid message cursor")
			}
			if _, err := uuid.Parse(parts[1]); err != nil {
				return nil, errors.New("invalid message cursor")
			}
		}
		if _, err := time.Parse(time.RFC3339Nano, parts[0]); err != nil {
			return nil, errors.New("invalid message cursor")
		}
	}
	return s.messageRepo.GetMessagesByChatID(ctx, chatID, afterTimestamp, currentUserID)
}

func (s *chatService) SendMessage(ctx context.Context, chatID, currentUserID, content string, msgType domain.MessageType, clientID ...string) (*domain.Message, error) {
	id := ""
	if len(clientID) > 0 {
		id = clientID[0]
	}
	return s.SendEventMessage(ctx, chatID, currentUserID, content, msgType, id, "")
}

func (s *chatService) SendEventMessage(ctx context.Context, chatID, currentUserID, content string, msgType domain.MessageType, clientID, eventID string) (*domain.Message, error) {
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, errors.New("message content cannot be empty")
	}
	if utf8.RuneCountInString(content) > 4000 || (msgType != domain.MessageTypeText && msgType != domain.MessageTypeImage) {
		return nil, errors.New("invalid message content or type")
	}
	id := uuid.New().String()
	if clientID != "" {
		parsed, err := uuid.Parse(clientID)
		if err != nil {
			return nil, errors.New("invalid client_message_id")
		}
		id = parsed.String()
	}
	var metadata interface{}
	if eventID != "" {
		parsed, err := uuid.Parse(eventID)
		if err != nil {
			return nil, errors.New("invalid event_id")
		}
		metadata = map[string]interface{}{"eventId": parsed.String()}
	}
	chat, err := s.getAuthorizedChat(ctx, chatID, currentUserID)
	if err != nil {
		return nil, err
	}
	// En un chat directo, un bloqueo (en cualquier sentido) impide escribir.
	if chat.Type == domain.ChatTypeDirect {
		for _, participant := range chat.Participants {
			if participant.ID != currentUserID {
				if err := s.blockedEitherWay(ctx, currentUserID, participant.ID); err != nil {
					return nil, err
				}
			}
		}
	}

	msg := &domain.Message{
		ID:        id,
		ChatID:    chatID,
		SenderID:  currentUserID,
		Content:   content,
		Type:      msgType,
		Metadata:  metadata,
		Timestamp: time.Now(),
		Status:    domain.MessageStatusSent,
	}

	if err := s.messageRepo.CreateMessage(ctx, msg); err != nil {
		return nil, err
	}

	return msg, nil
}

func (s *chatService) AcknowledgeMessages(ctx context.Context, chatID, userID string, messageIDs []string, read bool) error {
	if _, err := s.getAuthorizedChat(ctx, chatID, userID); err != nil {
		return err
	}
	if len(messageIDs) == 0 || len(messageIDs) > 100 {
		return errors.New("invalid message IDs")
	}
	for _, id := range messageIDs {
		if _, err := uuid.Parse(id); err != nil {
			return errors.New("invalid message IDs")
		}
	}
	return s.messageRepo.AcknowledgeMessages(ctx, chatID, userID, messageIDs, read)
}

func (s *chatService) MarkMessagesRead(ctx context.Context, chatID, currentUserID string) error {
	if _, err := s.getAuthorizedChat(ctx, chatID, currentUserID); err != nil {
		return err
	}
	return s.messageRepo.MarkMessagesRead(ctx, chatID, currentUserID)
}

func (s *chatService) GetUserChats(ctx context.Context, userID string) ([]domain.Chat, error) {
	return s.chatRepo.GetUserChats(ctx, userID)
}

func (s *chatService) GetChatByID(ctx context.Context, chatID, currentUserID string) (*domain.Chat, error) {
	return s.getAuthorizedChat(ctx, chatID, currentUserID)
}

func (s *chatService) getAuthorizedChat(ctx context.Context, chatID, currentUserID string) (*domain.Chat, error) {
	chat, err := s.chatRepo.GetChatByID(ctx, chatID)
	if err != nil {
		return nil, err
	}

	// Check if current user is participant
	isParticipant := false
	for _, p := range chat.Participants {
		if p.ID == currentUserID {
			isParticipant = true
			break
		}
	}

	if !isParticipant {
		return nil, errors.New("unauthorized: you are not a participant in this chat")
	}

	return chat, nil
}

func (s *chatService) GetOrCreateDirectChat(ctx context.Context, currentUserID, targetUserID string) (*domain.Chat, error) {
	if currentUserID == targetUserID {
		return nil, domain.ErrInvalidDirectChat
	}
	if err := s.blockedEitherWay(ctx, currentUserID, targetUserID); err != nil {
		return nil, err
	}

	// 1. Check if chat already exists
	chat, err := s.chatRepo.GetDirectChatBetweenUsers(ctx, currentUserID, targetUserID)
	if err != nil {
		return nil, err
	}

	if chat != nil {
		return chat, nil
	}

	// 2. Create new chat
	newChat := &domain.Chat{
		ID:          uuid.New().String(),
		Type:        domain.ChatTypeDirect,
		LastMessage: "",
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}

	chatID, err := s.chatRepo.CreateDirectChat(ctx, newChat, currentUserID, targetUserID)
	if err != nil {
		return nil, err
	}

	return s.chatRepo.GetChatByID(ctx, chatID)
}
