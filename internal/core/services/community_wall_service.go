package services

import (
	"context"
	"strings"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// communityWallService: el muro de una comunidad. Lo ven y lo usan solo sus miembros y su equipo (dueño, managers
// o un ADMIN: quienes tienen Community.CanPublish; un RRPP de otra comunidad no).
//
//   - Publicar: solo texto (sin imágenes), moderado igual que los comentarios de posts. Lo que publica el equipo es un
//     anuncio (notifica a los miembros y cuenta como no leído, como siempre); lo de un miembro es una publicación del muro.
//   - Me gusta, reacciones con emoji (uno solo por reacción, del teclado del celular) y comentarios moderados.
type communityWallService struct {
	repo          ports.CommunityWallRepository
	communities   ports.CommunityRepository
	moderator     ports.ContentModerationService
	notifications ports.NotificationPublisher
}

func NewCommunityWallService(repo ports.CommunityWallRepository, communities ports.CommunityRepository, moderator ports.ContentModerationService, notifications ports.NotificationPublisher) ports.CommunityWallService {
	return &communityWallService{repo: repo, communities: communities, moderator: moderator, notifications: notifications}
}

// access devuelve la comunidad si quien pide puede usar el muro.
func (s *communityWallService) access(ctx context.Context, identifier, userID string) (*domain.Community, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return nil, domain.ErrCommunityNotFound
	}
	if strings.TrimSpace(userID) == "" {
		return nil, domain.ErrCommunityForbidden
	}
	community, err := s.communities.GetCommunityByIDOrSlug(ctx, identifier, userID)
	if err != nil {
		return nil, err
	}
	if !community.IsMember && !community.CanPublish {
		return nil, domain.ErrCommunityForbidden
	}
	return community, nil
}

func (s *communityWallService) moderate(ctx context.Context, text string) error {
	if s.moderator == nil {
		return nil
	}
	return s.moderator.ValidateContent(ctx, text)
}

func clampWallPage(limit, offset, def, max int) (int, int) {
	if limit <= 0 {
		limit = def
	}
	if limit > max {
		limit = max
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func (s *communityWallService) ListWall(ctx context.Context, communityID, viewerID string, limit, offset int) ([]domain.WallPost, int, error) {
	community, err := s.access(ctx, communityID, viewerID)
	if err != nil {
		return nil, 0, err
	}
	limit, offset = clampWallPage(limit, offset, 10, 50)
	return s.repo.ListWallPosts(ctx, community.ID, viewerID, limit, offset)
}

func (s *communityWallService) CreateWallPost(ctx context.Context, communityID, authorID, content string) (*domain.WallPost, error) {
	text, err := domain.NormalizeWallText(content, domain.MaxWallPostRunes)
	if err != nil {
		return nil, err
	}
	community, err := s.access(ctx, communityID, authorID)
	if err != nil {
		return nil, err
	}
	if err := s.moderate(ctx, text); err != nil {
		return nil, err
	}
	announcement := community.CanPublish
	postID, err := s.repo.CreateWallPost(ctx, community.ID, authorID, text, announcement)
	if err != nil {
		return nil, err
	}
	if announcement && s.notifications != nil {
		_ = s.notifications.NotifyCommunityAnnouncement(ctx, authorID, community.ID, postID)
	}
	return s.repo.GetWallPost(ctx, community.ID, postID, authorID)
}

func (s *communityWallService) ToggleLike(ctx context.Context, communityID, postID, userID string) (bool, int, error) {
	community, err := s.access(ctx, communityID, userID)
	if err != nil {
		return false, 0, err
	}
	liked, count, err := s.repo.ToggleWallLike(ctx, community.ID, strings.TrimSpace(postID), userID)
	if err == nil && liked && s.notifications != nil {
		_ = s.notifications.NotifyPostLike(ctx, userID, postID)
	}
	return liked, count, err
}

func (s *communityWallService) ToggleReaction(ctx context.Context, communityID, postID, userID, emoji string) ([]domain.WallReaction, error) {
	emoji = strings.TrimSpace(emoji)
	if !domain.IsSingleEmoji(emoji) {
		return nil, domain.ErrCommunityInvalid
	}
	community, err := s.access(ctx, communityID, userID)
	if err != nil {
		return nil, err
	}
	return s.repo.ToggleWallReaction(ctx, community.ID, strings.TrimSpace(postID), userID, emoji)
}

func (s *communityWallService) ListComments(ctx context.Context, communityID, postID, viewerID string, limit, offset int) ([]domain.EventComment, int, error) {
	community, err := s.access(ctx, communityID, viewerID)
	if err != nil {
		return nil, 0, err
	}
	limit, offset = clampWallPage(limit, offset, 50, 100)
	return s.repo.ListWallComments(ctx, community.ID, strings.TrimSpace(postID), viewerID, limit, offset)
}

func (s *communityWallService) CreateComment(ctx context.Context, communityID, postID, authorID, content string) (*domain.EventComment, error) {
	text, err := domain.NormalizeWallText(content, domain.MaxWallCommentRunes)
	if err != nil {
		return nil, err
	}
	community, err := s.access(ctx, communityID, authorID)
	if err != nil {
		return nil, err
	}
	if err := s.moderate(ctx, text); err != nil {
		return nil, err
	}
	comment, err := s.repo.CreateWallComment(ctx, community.ID, strings.TrimSpace(postID), authorID, text)
	if err != nil {
		return nil, err
	}
	if s.notifications != nil {
		_ = s.notifications.NotifyPostComment(ctx, authorID, comment.TargetID, comment.ID)
	}
	return comment, nil
}
