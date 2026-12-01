package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type wallServiceStub struct {
	ports.CommunityWallService
	err     error
	calls   int
	userID  string
	content string
}

func (s *wallServiceStub) ListWall(_ context.Context, _, userID string, _, _ int) ([]domain.WallPost, int, error) {
	s.calls++
	s.userID = userID
	now := time.Now()
	return []domain.WallPost{
		{ID: "member", Kind: domain.WallPostKindPost, Timestamp: now.Add(time.Minute), Reactions: []domain.WallReaction{}},
		{ID: "announcement", Kind: domain.WallPostKindAnnouncement, Timestamp: now, Reactions: []domain.WallReaction{}},
	}, 2, s.err
}
func (s *wallServiceStub) CreateWallPost(_ context.Context, _, userID, content string) (*domain.WallPost, error) {
	s.calls++
	s.userID, s.content = userID, content
	if s.err != nil {
		return nil, s.err
	}
	return &domain.WallPost{ID: "p", Content: content, Reactions: []domain.WallReaction{}}, nil
}
func (s *wallServiceStub) ToggleReaction(_ context.Context, _, _, userID, emoji string) ([]domain.WallReaction, error) {
	s.calls++
	s.userID, s.content = userID, emoji
	return []domain.WallReaction{{Emoji: emoji, Count: 1, Reacted: true}}, s.err
}

func wallRequest(method, body, userID string) *http.Request {
	request := communityRequestWithRouteAndUser(httptest.NewRequest(method, "/", strings.NewReader(body)), "techno", userID)
	chi.RouteContext(request.Context()).URLParams.Add("postID", "post-1")
	return request
}

func TestWallHTTPNeedsSessionAndStrictBody(t *testing.T) {
	for _, tc := range []struct {
		body, user string
		status     int
	}{
		{`{"content":"hola"}`, "", 401},
		{`{"content":"hola","headerImageUrl":"x.jpg"}`, "jwt-user", 400}, // solo texto: no acepta imagen
		{`{"content":"hola","authorId":"otro"}`, "jwt-user", 400},
		{`{"content":"hola"} {}`, "jwt-user", 400},
		{`not json`, "jwt-user", 400},
		{`{"content":"hola"}`, "jwt-user", 201},
	} {
		service := &wallServiceStub{}
		response := httptest.NewRecorder()
		NewCommunityWallHandler(service, nil).CreateWallPost(response, wallRequest(http.MethodPost, tc.body, tc.user))
		if response.Code != tc.status {
			t.Fatalf("%s (%s): %d %s", tc.body, tc.user, response.Code, response.Body.String())
		}
		if tc.status == 201 && service.userID != "jwt-user" {
			t.Fatal("author must come from the session")
		}
		if tc.status != 201 && service.calls != 0 {
			t.Fatal("invalid request reached the service")
		}
	}
}

func TestWallHTTPMapsErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{domain.ErrContentPolicyViolation, 422},
		{domain.ErrCommunityInvalid, 400},
		{domain.ErrCommunityForbidden, 403},
		{domain.ErrCommunityNotFound, 404},
		{domain.ErrCommunityTargetNotFound, 404},
		{context.DeadlineExceeded, 500},
	} {
		response := httptest.NewRecorder()
		NewCommunityWallHandler(&wallServiceStub{err: tc.err}, nil).CreateWallPost(response, wallRequest(http.MethodPost, `{"content":"hola"}`, "u"))
		if response.Code != tc.status {
			t.Fatalf("%v: %d", tc.err, response.Code)
		}
	}
}

func TestWallHTTPListMarksOnlyAnnouncementsAsRead(t *testing.T) {
	response := httptest.NewRecorder()
	NewCommunityWallHandler(&wallServiceStub{}, nil).ListWall(response, wallRequest(http.MethodGet, "", "u"))
	if response.Code != 200 {
		t.Fatalf("%d %s", response.Code, response.Body.String())
	}
	var body struct {
		Data              []domain.WallPost `json:"data"`
		ReadThroughPostID string            `json:"readThroughPostId"`
		Meta              struct {
			Total   int  `json:"total"`
			HasMore bool `json:"hasMore"`
		} `json:"meta"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.ReadThroughPostID != "announcement" || len(body.Data) != 2 || body.Meta.Total != 2 || body.Meta.HasMore {
		t.Fatalf("unexpected list: %+v", body)
	}
}

func TestWallHTTPReaction(t *testing.T) {
	service := &wallServiceStub{}
	response := httptest.NewRecorder()
	NewCommunityWallHandler(service, nil).ToggleReaction(response, wallRequest(http.MethodPost, `{"emoji":"🔥"}`, "u"))
	if response.Code != 200 || service.content != "🔥" || !strings.Contains(response.Body.String(), `"reacted":true`) {
		t.Fatalf("%d %s", response.Code, response.Body.String())
	}
}
