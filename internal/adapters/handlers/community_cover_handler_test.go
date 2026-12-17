package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/go-chi/chi/v5"
)

type coverServiceStub struct {
	ports.CommunityService
	canPublish bool
	cover      string
	setCalls   int
	setUser    string
}

func (s *coverServiceStub) GetCommunity(_ context.Context, identifier, _ string) (*domain.Community, error) {
	if identifier != "techno" && identifier != "c-1" {
		return nil, domain.ErrCommunityNotFound
	}
	return &domain.Community{ID: "c-1", Slug: "techno", CanPublish: s.canPublish, CoverImageURL: s.cover}, nil
}

func (s *coverServiceStub) SetCommunityCover(_ context.Context, identifier, userID, key string) (*domain.Community, error) {
	s.setCalls++
	s.setUser = userID
	if !s.canPublish {
		return nil, domain.ErrCommunityForbidden
	}
	s.cover = key
	return &domain.Community{ID: "c-1", Slug: "techno", CanPublish: true, CoverImageURL: key}, nil
}

func coverRequest(t *testing.T, method, id string, image []byte) *http.Request {
	t.Helper()
	var req *http.Request
	if image != nil {
		req = multipartImagesRequest(t, method, "/v1/communities/"+id+"/cover", "image", image)
	} else {
		req = httptest.NewRequest(method, "/v1/communities/"+id+"/cover", nil)
		req = req.WithContext(context.WithValue(req.Context(), UserIDKey, "user-1"))
	}
	routeCtx := chi.NewRouteContext()
	routeCtx.URLParams.Add("id", id)
	return req.WithContext(context.WithValue(req.Context(), chi.RouteCtxKey, routeCtx))
}

func TestUploadCoverSavesS3KeyAndReturnsSignedURL(t *testing.T) {
	service := &coverServiceStub{canPublish: true}
	storage := &bannerS3Stub{}
	rec := httptest.NewRecorder()
	NewCommunityHandler(service).WithStorage(storage).UploadCover(rec, coverRequest(t, http.MethodPut, "techno", bannerImageBytes))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(storage.uploadedKey, "communities/c-1/cover/") || !strings.HasSuffix(storage.uploadedKey, ".jpg") || strings.Contains(storage.uploadedKey, "evil") {
		t.Fatalf("uploaded key %q", storage.uploadedKey)
	}
	if service.cover != storage.uploadedKey || service.setUser != "user-1" {
		t.Fatalf("saved cover %q by %q, uploaded %q", service.cover, service.setUser, storage.uploadedKey)
	}
	var community domain.Community
	if err := json.Unmarshal(rec.Body.Bytes(), &community); err != nil || community.CoverImageURL != "https://signed/"+storage.uploadedKey {
		t.Fatalf("body %s (%v)", rec.Body.String(), err)
	}
}

func TestUploadCoverWithoutPermissionUploadsNothing(t *testing.T) {
	service := &coverServiceStub{canPublish: false}
	storage := &bannerS3Stub{}
	rec := httptest.NewRecorder()
	NewCommunityHandler(service).WithStorage(storage).UploadCover(rec, coverRequest(t, http.MethodPut, "techno", bannerImageBytes))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if storage.uploadedKey != "" || service.setCalls != 0 {
		t.Fatalf("uploaded %q, set calls %d", storage.uploadedKey, service.setCalls)
	}
}

func TestUploadCoverRejectsNonImagesAndUnknownCommunities(t *testing.T) {
	storage := &bannerS3Stub{}
	rec := httptest.NewRecorder()
	NewCommunityHandler(&coverServiceStub{canPublish: true}).WithStorage(storage).UploadCover(rec, coverRequest(t, http.MethodPut, "techno", []byte("<svg onload=alert(1)>")))
	if rec.Code != http.StatusUnsupportedMediaType || storage.uploadedKey != "" {
		t.Fatalf("svg: status %d, uploaded %q", rec.Code, storage.uploadedKey)
	}
	rec = httptest.NewRecorder()
	NewCommunityHandler(&coverServiceStub{canPublish: true}).WithStorage(storage).UploadCover(rec, coverRequest(t, http.MethodPut, "otra", bannerImageBytes))
	if rec.Code != http.StatusNotFound || storage.uploadedKey != "" {
		t.Fatalf("unknown: status %d, uploaded %q", rec.Code, storage.uploadedKey)
	}
}

func TestUploadCoverWithoutStorageIs503(t *testing.T) {
	rec := httptest.NewRecorder()
	NewCommunityHandler(&coverServiceStub{canPublish: true}).UploadCover(rec, coverRequest(t, http.MethodPut, "techno", bannerImageBytes))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestRemoveCoverClearsItAndChecksPermission(t *testing.T) {
	service := &coverServiceStub{canPublish: true, cover: "communities/c-1/cover/1.jpg"}
	rec := httptest.NewRecorder()
	NewCommunityHandler(service).RemoveCover(rec, coverRequest(t, http.MethodDelete, "techno", nil))
	if rec.Code != http.StatusOK || service.cover != "" {
		t.Fatalf("status %d, cover %q", rec.Code, service.cover)
	}
	rec = httptest.NewRecorder()
	NewCommunityHandler(&coverServiceStub{}).RemoveCover(rec, coverRequest(t, http.MethodDelete, "techno", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestCommunityResponsesSignStoredCovers(t *testing.T) {
	handler := NewCommunityHandler(&coverServiceStub{canPublish: true, cover: "communities/c-1/cover/1.jpg"}).WithStorage(&bannerS3Stub{})
	rec := httptest.NewRecorder()
	handler.GetCommunity(rec, coverRequest(t, http.MethodGet, "techno", nil))
	var community domain.Community
	if err := json.Unmarshal(rec.Body.Bytes(), &community); err != nil || community.CoverImageURL != "https://signed/communities/c-1/cover/1.jpg" {
		t.Fatalf("body %s (%v)", rec.Body.String(), err)
	}
	// Las URLs http (portadas viejas) quedan igual; una clave sin S3 se vacía para que la app use la de por defecto.
	external := domain.Community{CoverImageURL: "https://images.example/cover.jpg"}
	handler.signCover(context.Background(), &external)
	unsigned := domain.Community{CoverImageURL: "communities/c-1/cover/1.jpg"}
	NewCommunityHandler(&coverServiceStub{}).signCover(context.Background(), &unsigned)
	if external.CoverImageURL != "https://images.example/cover.jpg" || unsigned.CoverImageURL != "" {
		t.Fatalf("external %q, unsigned %q", external.CoverImageURL, unsigned.CoverImageURL)
	}
}
