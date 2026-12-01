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
)

type communityCreateServiceStub struct {
	ports.CommunityService
	ownerID string
	input   domain.CreateCommunityInput
	err     error
}

func (s *communityCreateServiceStub) CreateCommunity(_ context.Context, ownerID string, input domain.CreateCommunityInput) (*domain.Community, error) {
	s.ownerID, s.input = ownerID, input
	if s.err != nil {
		return nil, s.err
	}
	return &domain.Community{ID: "c-new", Slug: "techno-del-este", Name: input.Name, CanPublish: true, IsMember: true}, nil
}

const createCommunityBody = `{"name":"Techno del Este","category":"electrónica","zone":"","countryId":"UY","description":"Fiestas"}`

func postCommunity(t *testing.T, service ports.CommunityService, user, body string) *httptest.ResponseRecorder {
	t.Helper()
	t.Setenv("JWT_SECRET", "afters-test-secret")
	router := NewRouter(RouterConfig{CommunityHandler: NewCommunityHandler(service)})
	req := httptest.NewRequest(http.MethodPost, "/v1/communities", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("Authorization", "Bearer "+testJWT(t, user))
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestCreateCommunityRouteCreatesAndReturns201(t *testing.T) {
	service := &communityCreateServiceStub{}
	rec := postCommunity(t, service, "rrpp-1", createCommunityBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var community domain.Community
	if err := json.Unmarshal(rec.Body.Bytes(), &community); err != nil || community.Slug != "techno-del-este" || !community.CanPublish {
		t.Fatalf("body %s (%v)", rec.Body.String(), err)
	}
	if service.ownerID != "rrpp-1" || service.input.Name != "Techno del Este" || service.input.CountryID != "UY" {
		t.Fatalf("service got %q %+v", service.ownerID, service.input)
	}
}

func TestCreateCommunityRouteErrors(t *testing.T) {
	cases := []struct {
		name   string
		user   string
		body   string
		err    error
		status int
	}{
		{"sin sesión", "", createCommunityBody, nil, http.StatusUnauthorized},
		{"campos de más", "rrpp-1", `{"name":"x","prOwnerId":"otro"}`, nil, http.StatusBadRequest},
		{"no es RRPP", "user-1", createCommunityBody, domain.ErrCommunityForbidden, http.StatusForbidden},
		{"datos inválidos", "rrpp-1", createCommunityBody, domain.ErrCommunityInvalid, http.StatusBadRequest},
		{"moderación", "rrpp-1", createCommunityBody, domain.ErrContentPolicyViolation, http.StatusUnprocessableEntity},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := postCommunity(t, &communityCreateServiceStub{err: tc.err}, tc.user, tc.body)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
		})
	}
}
