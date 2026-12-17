package community

import (
	"context"
	"errors"
	"testing"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type coverRepoStub struct {
	ports.CommunityRepository
	canPublish bool
	cover      string
	setFor     string
}

func (s *coverRepoStub) GetCommunityByIDOrSlug(_ context.Context, identifier, _ string) (*domain.Community, error) {
	if identifier != "techno" && identifier != "c-1" {
		return nil, domain.ErrCommunityNotFound
	}
	return &domain.Community{ID: "c-1", CanPublish: s.canPublish, CoverImageURL: s.cover}, nil
}

func (s *coverRepoStub) SetCommunityCover(_ context.Context, communityID, key string) error {
	s.setFor, s.cover = communityID, key
	return nil
}

func TestSetCommunityCoverOnlyForManagers(t *testing.T) {
	repo := &coverRepoStub{canPublish: true}
	community, err := NewCommunityService(repo).SetCommunityCover(context.Background(), "techno", "owner", " communities/c-1/cover/1.jpg ")
	if err != nil || repo.setFor != "c-1" || community.CoverImageURL != "communities/c-1/cover/1.jpg" {
		t.Fatalf("community %+v, set for %q, err %v", community, repo.setFor, err)
	}

	repo = &coverRepoStub{canPublish: false}
	if _, err := NewCommunityService(repo).SetCommunityCover(context.Background(), "techno", "member", "x"); !errors.Is(err, domain.ErrCommunityForbidden) || repo.setFor != "" {
		t.Fatalf("member: err %v, set for %q", err, repo.setFor)
	}
	if _, err := NewCommunityService(&coverRepoStub{canPublish: true}).SetCommunityCover(context.Background(), "techno", "", "x"); !errors.Is(err, domain.ErrCommunityForbidden) {
		t.Fatalf("anonymous: %v", err)
	}
	if _, err := NewCommunityService(&coverRepoStub{canPublish: true}).SetCommunityCover(context.Background(), "otra", "owner", "x"); !errors.Is(err, domain.ErrCommunityNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}
