package services

import (
	"context"
	"errors"
	"testing"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type deletePostRepo struct {
	ports.PostRepository
	calls int
}

func (r *deletePostRepo) DeletePost(context.Context, string, string) (string, error) {
	r.calls++
	return "posts/user-1/a.jpg", nil
}

func TestDeletePostValidatesBeforeTouchingTheRepository(t *testing.T) {
	repo := &deletePostRepo{}
	service := NewPostService(repo, nil)

	if _, err := service.DeletePost(context.Background(), " ", "user-1"); !errors.Is(err, domain.ErrPostNotFound) {
		t.Fatalf("sin id: err = %v, want ErrPostNotFound", err)
	}
	if _, err := service.DeletePost(context.Background(), "post-1", ""); !errors.Is(err, domain.ErrNotPostAuthor) {
		t.Fatalf("sin usuario: err = %v, want ErrNotPostAuthor", err)
	}
	if repo.calls != 0 {
		t.Fatalf("repo called %d times before validating", repo.calls)
	}
	image, err := service.DeletePost(context.Background(), "post-1", "user-1")
	if err != nil || image != "posts/user-1/a.jpg" || repo.calls != 1 {
		t.Fatalf("DeletePost = %q, %v (calls %d)", image, err, repo.calls)
	}
}
