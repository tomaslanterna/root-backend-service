package community

import (
	"context"
	"errors"
	"testing"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type createRepoStub struct {
	ports.CommunityRepository
	created   *domain.CreateCommunityInput
	ownerID   string
	createErr error
}

func (s *createRepoStub) CreateCommunity(_ context.Context, ownerID string, input domain.CreateCommunityInput) (string, error) {
	if s.createErr != nil {
		return "", s.createErr
	}
	s.ownerID, s.created = ownerID, &input
	return "new-id", nil
}

func (s *createRepoStub) GetCommunityByIDOrSlug(_ context.Context, id, viewer string) (*domain.Community, error) {
	return &domain.Community{ID: id, Name: s.created.Name, CanPublish: viewer == s.ownerID, IsMember: true}, nil
}

type moderatorStub struct {
	seen string
	err  error
}

func (m *moderatorStub) ValidateContent(_ context.Context, text string) error {
	m.seen = text
	return m.err
}

func validCreateInput() domain.CreateCommunityInput {
	return domain.CreateCommunityInput{Name: " Techno del Este ", Category: "electronica", Zone: "Punta", CountryID: "uy", Description: "Fiestas en el Este"}
}

func TestCreateCommunityNormalizesModeratesAndReturnsTheOwnedCommunity(t *testing.T) {
	repo := &createRepoStub{}
	moderator := &moderatorStub{}
	svc := NewCommunityService(repo)
	UseModerator(svc, moderator)

	community, err := svc.CreateCommunity(context.Background(), "rrpp-1", validCreateInput())
	if err != nil {
		t.Fatal(err)
	}
	if repo.ownerID != "rrpp-1" || repo.created.Name != "Techno del Este" || repo.created.Category != "electrónica" || repo.created.CountryID != "UY" {
		t.Fatalf("repo got %q %+v", repo.ownerID, repo.created)
	}
	if moderator.seen != "Techno del Este\nPunta\nFiestas en el Este" {
		t.Fatalf("moderated text: %q", moderator.seen)
	}
	if community.ID != "new-id" || !community.CanPublish || !community.IsMember {
		t.Fatalf("community: %+v", community)
	}
}

func TestCreateCommunityRejections(t *testing.T) {
	t.Run("sin sesión", func(t *testing.T) {
		if _, err := NewCommunityService(&createRepoStub{}).CreateCommunity(context.Background(), "", validCreateInput()); !errors.Is(err, domain.ErrCommunityForbidden) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("datos inválidos no llegan a la base", func(t *testing.T) {
		repo := &createRepoStub{}
		in := validCreateInput()
		in.Name = "ab"
		if _, err := NewCommunityService(repo).CreateCommunity(context.Background(), "rrpp-1", in); !errors.Is(err, domain.ErrCommunityInvalid) || repo.created != nil {
			t.Fatalf("got %v, created %+v", err, repo.created)
		}
	})
	t.Run("moderación rechaza", func(t *testing.T) {
		repo := &createRepoStub{}
		svc := NewCommunityService(repo)
		UseModerator(svc, &moderatorStub{err: domain.ErrContentPolicyViolation})
		if _, err := svc.CreateCommunity(context.Background(), "rrpp-1", validCreateInput()); !errors.Is(err, domain.ErrContentPolicyViolation) || repo.created != nil {
			t.Fatalf("got %v, created %+v", err, repo.created)
		}
	})
	t.Run("quien no es RRPP", func(t *testing.T) {
		repo := &createRepoStub{createErr: domain.ErrCommunityForbidden}
		if _, err := NewCommunityService(repo).CreateCommunity(context.Background(), "user-1", validCreateInput()); !errors.Is(err, domain.ErrCommunityForbidden) {
			t.Fatalf("got %v", err)
		}
	})
}
