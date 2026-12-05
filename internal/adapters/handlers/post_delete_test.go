package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type deletePostService struct {
	ports.PostService
	image  string
	err    error
	called struct{ postID, userID string }
}

func (s *deletePostService) DeletePost(_ context.Context, postID, userID string) (string, error) {
	s.called.postID, s.called.userID = postID, userID
	return s.image, s.err
}

func deletePostRequest(postID, userID string) *http.Request {
	req := httptest.NewRequest(http.MethodDelete, "/v1/posts/"+postID, nil)
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("id", postID)
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, routeContext)
	if userID != "" {
		ctx = context.WithValue(ctx, UserIDKey, userID)
	}
	return req.WithContext(ctx)
}

func TestDeletePostRemovesOwnPostAndItsImage(t *testing.T) {
	service := &deletePostService{image: "posts/user-1/123.jpg"}
	storage := &deletingStorage{}
	handler := NewPostHandler(service, storage)

	rec := httptest.NewRecorder()
	handler.DeletePost(rec, deletePostRequest("post-1", "user-1"))

	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204 (body %s)", rec.Code, rec.Body.String())
	}
	if service.called.postID != "post-1" || service.called.userID != "user-1" {
		t.Fatalf("DeletePost called with %+v", service.called)
	}
	if len(storage.deleted) != 1 || storage.deleted[0] != "posts/user-1/123.jpg" {
		t.Fatalf("deleted = %v, want the post image", storage.deleted)
	}
}

func TestDeletePostErrors(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		userID string
		want   int
	}{
		{"sin sesión", nil, "", http.StatusUnauthorized},
		{"no existe", domain.ErrPostNotFound, "user-1", http.StatusNotFound},
		{"de otra persona", domain.ErrNotPostAuthor, "user-1", http.StatusForbidden},
		{"falla la base", errors.New("db down"), "user-1", http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			storage := &deletingStorage{}
			handler := NewPostHandler(&deletePostService{err: tc.err, image: "posts/user-1/x.jpg"}, storage)
			rec := httptest.NewRecorder()
			handler.DeletePost(rec, deletePostRequest("post-1", tc.userID))
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			if len(storage.deleted) != 0 {
				t.Fatalf("no debería borrar archivos si no se borró el post: %v", storage.deleted)
			}
		})
	}
}

func TestOwnPostImageKeyOnlyMatchesTheAuthorsUploads(t *testing.T) {
	cases := map[string]string{
		"posts/user-1/a.jpg":                                     "posts/user-1/a.jpg",
		"https://cdn.example.com/posts/user-1/a.jpg?v=2":         "posts/user-1/a.jpg",
		"https://bucket.s3.amazonaws.com/posts/user-1/a.jpg?X=1": "posts/user-1/a.jpg",
		"posts/user-2/a.jpg":                                     "",
		"https://images.unsplash.com/photo.jpg":                  "",
		"posts/user-1/../user-2/a.jpg":                           "",
		"avatars/user-1/a.jpg":                                   "",
		"":                                                       "",
	}
	for image, want := range cases {
		if got := ownPostImageKey(image, "user-1"); got != want {
			t.Errorf("ownPostImageKey(%q) = %q, want %q", image, got, want)
		}
	}
}
