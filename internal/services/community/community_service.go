package community

import (
	"context"
	"errors"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"strings"
)

type communityService struct {
	repo      ports.CommunityRepository
	moderator ports.ContentModerationService
}

func NewCommunityService(repo ports.CommunityRepository) ports.CommunityService {
	return &communityService{repo: repo}
}

// UseModerator hace que el nombre y la descripción de las comunidades nuevas pasen por la moderación de contenido.
func UseModerator(service ports.CommunityService, moderator ports.ContentModerationService) {
	if s, ok := service.(*communityService); ok {
		s.moderator = moderator
	}
}

// moderate revisa con el filtro de contenido los mensajes del canal (en modo chat abierto los ve toda la
// comunidad). Sin moderador no revisa.
func (s *communityService) moderate(ctx context.Context, parts ...string) error {
	if s.moderator == nil {
		return nil
	}
	text := strings.TrimSpace(strings.Join(parts, "\n"))
	if text == "" {
		return nil
	}
	return s.moderator.ValidateContent(ctx, text)
}

// CreateCommunity: un RRPP (o ADMIN) crea una comunidad y queda como su dueño y primer miembro.
func (s *communityService) CreateCommunity(ctx context.Context, ownerID string, input domain.CreateCommunityInput) (*domain.Community, error) {
	if ownerID == "" {
		return nil, domain.ErrCommunityForbidden
	}
	normalized, err := input.Normalize()
	if err != nil {
		return nil, err
	}
	if s.moderator != nil {
		text := strings.TrimSpace(normalized.Name + "\n" + normalized.Zone + "\n" + normalized.Description)
		if err := s.moderator.ValidateContent(ctx, text); err != nil {
			return nil, err
		}
	}
	communityID, err := s.repo.CreateCommunity(ctx, ownerID, normalized)
	if err != nil {
		return nil, err
	}
	return s.repo.GetCommunityByIDOrSlug(ctx, communityID, ownerID)
}

// SetCommunityCover cambia la portada. La gestionan el dueño, sus managers o un ADMIN (Community.CanPublish).
func (s *communityService) SetCommunityCover(ctx context.Context, identifier, userID, coverKey string) (*domain.Community, error) {
	if userID == "" {
		return nil, domain.ErrCommunityForbidden
	}
	community, err := s.repo.GetCommunityByIDOrSlug(ctx, identifier, userID)
	if err != nil {
		return nil, err
	}
	if !community.CanPublish {
		return nil, domain.ErrCommunityForbidden
	}
	if err := s.repo.SetCommunityCover(ctx, community.ID, strings.TrimSpace(coverKey)); err != nil {
		return nil, err
	}
	return s.repo.GetCommunityByIDOrSlug(ctx, community.ID, userID)
}

func (s *communityService) GetCommunities(ctx context.Context, filter domain.CommunityFilter, currentUserID string) ([]domain.Community, int, error) {
	if filter.Scope != "" && filter.Scope != "mine" && filter.Scope != "explore" {
		return nil, 0, domain.ErrCommunityInvalid
	}
	if filter.Scope == "mine" && currentUserID == "" {
		return nil, 0, domain.ErrCommunityForbidden
	}
	filter.ViewerID = currentUserID
	filter.Country = strings.TrimSpace(filter.Country)
	filter.Category = strings.TrimSpace(filter.Category)
	filter.Department = strings.TrimSpace(filter.Department)
	filter.Query = strings.TrimSpace(filter.Query)
	if filter.Limit <= 0 {
		filter.Limit = 12
	}
	if filter.Limit > 50 {
		filter.Limit = 50
	}
	if filter.Offset < 0 {
		return nil, 0, errors.New("offset must be non-negative")
	}
	return s.repo.GetCommunities(ctx, filter, currentUserID)
}

func (s *communityService) GetCommunity(ctx context.Context, identifier, currentUserID string) (*domain.Community, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return nil, domain.ErrCommunityNotFound
	}
	return s.repo.GetCommunityByIDOrSlug(ctx, identifier, currentUserID)
}

func (s *communityService) JoinCommunity(ctx context.Context, communityID, userID string) (int, error) {
	return s.repo.JoinCommunity(ctx, strings.TrimSpace(communityID), userID)
}

func (s *communityService) LeaveCommunity(ctx context.Context, communityID, userID string) (int, error) {
	return s.repo.LeaveCommunity(ctx, strings.TrimSpace(communityID), userID)
}

func (s *communityService) GetUserCommunities(ctx context.Context, username, currentUserID string) ([]domain.Community, error) {
	return s.repo.GetUserCommunities(ctx, strings.TrimSpace(username), currentUserID)
}

func (s *communityService) GetCurrentUserCommunities(ctx context.Context, userID string) ([]domain.Community, error) {
	return s.repo.GetCurrentUserCommunities(ctx, userID)
}
