package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/go-chi/chi/v5"
)

var privateUserFields = []string{"email", "dob", "documentId", "passwordHash", "country", "createdAt", "updatedAt"}

func sampleUser() domain.User {
	dob, doc, country, avatar := "1999-01-01", "12345678", "AR", "https://cdn.example/a.jpg"
	return domain.User{
		ID: "u1", Email: "secret@example.com", PasswordHash: "hash", Name: "Ana", Username: "ana",
		Role: "ADMIN", AvatarURL: &avatar, Dob: &dob, DocumentID: &doc, Country: &country,
		Followers: []string{"u2", "u3"}, Following: []string{"u4"}, IsKycVerified: true,
	}
}

func assertNoFields(t *testing.T, obj map[string]interface{}, fields []string) {
	t.Helper()
	for _, f := range fields {
		if _, ok := obj[f]; ok {
			t.Errorf("field %q must not be exposed, got %v", f, obj[f])
		}
	}
}

func TestSearchUsersExposesOnlyPublicFields(t *testing.T) {
	handler := NewSearchHandler(searchStub{[]domain.User{sampleUser()}}, &bannerS3Stub{})
	req := httptest.NewRequest(http.MethodPost, "/v1/search", bytes.NewBufferString(`{"query":"a","type":"users"}`))
	rec := httptest.NewRecorder()
	handler.Search(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("secret@example.com")) {
		t.Fatalf("email leaked in body: %s", rec.Body.String())
	}
	var body struct {
		Results []map[string]interface{} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(body.Results))
	}
	got := body.Results[0]
	assertNoFields(t, got, append(privateUserFields, "role", "followers", "following"))
	want := map[string]interface{}{"id": "u1", "name": "Ana", "username": "ana", "avatarUrl": "https://cdn.example/a.jpg", "isKycVerified": true}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
}

type profileUserService struct {
	ports.UserService
	user     domain.User
	countErr error
}

// Sin bloqueos entre quien mira y el perfil.
func (s *profileUserService) BlockState(context.Context, string, string) (bool, bool, error) {
	return false, false, nil
}

// Perfil público: nadie tiene solicitud pendiente.
func (s *profileUserService) FollowStatus(context.Context, string, *domain.User) (string, error) {
	return domain.FollowStatusNone, nil
}

func (s *profileUserService) PostsCount(context.Context, string) (int, error) { return 41, s.countErr }

func (s *profileUserService) GetUserByUsername(context.Context, string, string) (*domain.User, bool, error) {
	u := s.user
	return &u, false, nil
}

func getProfile(t *testing.T, viewerID string) map[string]interface{} {
	t.Helper()
	return getProfileOf(t, sampleUser(), viewerID)
}

func getProfileOf(t *testing.T, user domain.User, viewerID string) map[string]interface{} {
	t.Helper()
	profile, _ := getProfileResponse(t, &profileUserService{user: user}, viewerID)["user"].(map[string]interface{})
	return profile
}

func getProfileResponse(t *testing.T, service *profileUserService, viewerID string) map[string]interface{} {
	t.Helper()
	h := NewUserHandler(service, nil)
	req := httptest.NewRequest(http.MethodGet, "/v1/users/ana", nil)
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("username", "ana")
	ctx := context.WithValue(req.Context(), chi.RouteCtxKey, rctx)
	if viewerID != "" {
		ctx = context.WithValue(ctx, UserIDKey, viewerID)
	}
	rec := httptest.NewRecorder()
	h.GetUser(rec, req.WithContext(ctx))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

// Perfil privado sin seguirlo: se ven las cantidades (fotos, seguidores, seguidos), pero no quiénes son.
func TestGetUserPrivateProfileShowsOnlyCounts(t *testing.T) {
	user := sampleUser()
	user.IsPrivate = true
	body := getProfileResponse(t, &profileUserService{user: user}, "u9")
	got := body["user"].(map[string]interface{})
	if body["canViewContent"] != false || body["postsCount"] != float64(41) {
		t.Errorf("canViewContent = %v, postsCount = %v", body["canViewContent"], body["postsCount"])
	}
	if got["followersCount"] != float64(2) || got["followingCount"] != float64(1) {
		t.Errorf("counts = %v / %v", got["followersCount"], got["followingCount"])
	}
	for _, list := range []string{"followers", "following"} {
		if ids, ok := got[list].([]interface{}); !ok || len(ids) != 0 {
			t.Errorf("%s = %v, want []", list, got[list])
		}
	}
	// El dueño sigue viendo todo.
	own := getProfileResponse(t, &profileUserService{user: user}, "u1")
	if ids := own["user"].(map[string]interface{})["followers"].([]interface{}); len(ids) != 2 || own["postsCount"] != float64(41) {
		t.Errorf("own profile: followers %v postsCount %v", ids, own["postsCount"])
	}
}

func TestGetUserWithoutPostsCount(t *testing.T) {
	body := getProfileResponse(t, &profileUserService{user: sampleUser(), countErr: errors.New("db")}, "")
	if _, ok := body["postsCount"]; ok {
		t.Errorf("postsCount must be missing when it could not be read: %v", body["postsCount"])
	}
}

func TestGetUserHidesPrivateFieldsFromOthers(t *testing.T) {
	for name, viewer := range map[string]string{"anonymous": "", "other user": "u9"} {
		t.Run(name, func(t *testing.T) {
			got := getProfile(t, viewer)
			assertNoFields(t, got, privateUserFields)
			if got["username"] != "ana" || got["isKycVerified"] != true {
				t.Errorf("public fields missing: %v", got)
			}
			if got["followersCount"] != float64(2) || got["followingCount"] != float64(1) {
				t.Errorf("counts = %v / %v", got["followersCount"], got["followingCount"])
			}
		})
	}
}

func TestGetUserShowsOwnerTheirPrivateFields(t *testing.T) {
	got := getProfile(t, "u1")
	if got["email"] != "secret@example.com" || got["documentId"] != "12345678" {
		t.Errorf("owner should see their own private fields, got %v", got)
	}
	if _, ok := got["passwordHash"]; ok {
		t.Error("password hash must never be serialized")
	}
}

// La bio la ve quien puede ver el perfil; en uno privado, solo el dueño y sus seguidores.
func TestGetUserBioFollowsProfilePrivacy(t *testing.T) {
	bio := "Techno y mate"
	for name, c := range map[string]struct {
		private bool
		viewer  string
		visible bool
	}{
		"público sin sesión": {false, "", true},
		"privado, otro":      {true, "u9", false},
		"privado, el dueño":  {true, "u1", true},
	} {
		t.Run(name, func(t *testing.T) {
			user := sampleUser()
			user.Bio, user.IsPrivate = &bio, c.private
			got, present := getProfileOf(t, user, c.viewer)["bio"]
			if !present {
				t.Fatal("bio must always be in the response")
			}
			if (got == bio) != c.visible {
				t.Fatalf("bio = %v, visible = %v", got, c.visible)
			}
		})
	}
}
