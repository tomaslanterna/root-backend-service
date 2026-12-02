package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"root-backend-service/internal/core/domain"
)

type postWordModerator struct{ seen []string }

func (m *postWordModerator) ValidateContent(_ context.Context, content string) error {
	m.seen = append(m.seen, content)
	if strings.Contains(content, "prohibido") {
		return domain.ErrContentPolicyViolation
	}
	return nil
}

func TestCreatePostRejectsImagesThatAreNotTheAuthorsUploads(t *testing.T) {
	service := NewPostService(&postRepositoryForCommunityStub{}, &communityRepositoryForPostStub{canPublish: true})
	for _, image := range []string{
		"kyc/kyc_sess_1/face.jpg",      // foto de identidad de otra persona
		"posts/otra-persona/foto.jpg",  // imagen subida por otra cuenta
		"posts/user-1/../../kyc/x.jpg", // salirse del prefijo
		"avatars/user-2/1.jpg",         // otro prefijo del bucket
		"http://tracker.example/p.gif", // sin TLS
	} {
		image := image
		err := service.CreatePost(context.Background(), &domain.Post{AuthorID: "user-1", Content: "hola", HeaderImageURL: &image})
		if !errors.Is(err, ErrInvalidPostImage) {
			t.Errorf("image %q: expected ErrInvalidPostImage, got %v", image, err)
		}
	}
	for _, image := range []string{"posts/user-1/123.jpg", "https://cdn.example/posts/user-1/123.jpg"} {
		image := image
		if err := service.CreatePost(context.Background(), &domain.Post{AuthorID: "user-1", HeaderImageURL: &image}); err != nil {
			t.Errorf("image %q: expected success, got %v", image, err)
		}
	}
}

func TestCreatePostModeratesLongContent(t *testing.T) {
	service := NewPostService(&postRepositoryForCommunityStub{}, &communityRepositoryForPostStub{canPublish: true})
	moderator := &postWordModerator{}
	UsePostModerator(service, moderator)
	long := "texto prohibido escondido en el detalle"
	err := service.CreatePost(context.Background(), &domain.Post{AuthorID: "user-1", Content: "hola", LongContent: &long})
	if !errors.Is(err, domain.ErrContentPolicyViolation) {
		t.Fatalf("expected long content to be moderated, got %v (moderator saw %q)", err, moderator.seen)
	}
}
