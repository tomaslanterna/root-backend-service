package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	coreServices "root-backend-service/internal/core/services"
)

const (
	finderCrewID = "11111111-1111-1111-1111-111111111111"
	finderUserID = "22222222-2222-2222-2222-222222222222"
	finderPeerID = "33333333-3333-3333-3333-333333333333"
)

// crewFinderRepoStub: finderUserID y finderPeerID son de la crew; el resto no.
type crewFinderRepoStub struct {
	shared    int
	stopped   int
	autoShare bool
	autoFixes int
	global    bool
}

func (s *crewFinderRepoStub) GlobalAutoShare(_ context.Context, _ string) (bool, error) {
	return s.global, nil
}

func (s *crewFinderRepoStub) SetGlobalAutoShare(_ context.Context, _ string, enabled bool) error {
	s.global = enabled
	return nil
}

func (s *crewFinderRepoStub) SetSearching(context.Context, string, string, string) error { return nil }

func (s *crewFinderRepoStub) BackgroundShare(context.Context, string, *domain.CrewFinderFix, []domain.CrewFinderToken, time.Duration, time.Duration) (*domain.CrewFinderBackgroundState, error) {
	return &domain.CrewFinderBackgroundState{}, nil
}

func (s *crewFinderRepoStub) NearbyPeers(context.Context, string, int) ([]string, error) {
	return nil, nil
}

func (s *crewFinderRepoStub) member(id string) bool { return id == finderUserID || id == finderPeerID }

func (s *crewFinderRepoStub) FinderMembers(_ context.Context, crewID, viewerID string, _, _ time.Time) ([]domain.CrewFinderMember, domain.CrewFinderViewer, error) {
	if crewID != finderCrewID || !s.member(viewerID) {
		return nil, domain.CrewFinderViewer{}, domain.ErrCrewFinderNotMember
	}
	seen := time.Now()
	token := "dG9rZW4="
	avatar := "avatars/peer.jpg"
	return []domain.CrewFinderMember{{UserID: finderPeerID, Name: "Ana", AvatarURL: &avatar, LastSeenAt: &seen,
		Location: &domain.CrewFinderLocation{Latitude: -34.9, Longitude: -56.16, Accuracy: 6, At: seen}, UWBToken: &token}}, domain.CrewFinderViewer{Sharing: s.shared > 0, AutoShare: s.autoShare}, nil
}

func (s *crewFinderRepoStub) SetAutoShare(_ context.Context, crewID, userID string, enabled bool) error {
	if crewID != finderCrewID || !s.member(userID) {
		return domain.ErrCrewFinderNotMember
	}
	s.autoShare = enabled
	return nil
}

func (s *crewFinderRepoStub) AutoShareFix(context.Context, string, domain.CrewFinderFix, time.Duration, time.Duration) (int, error) {
	s.autoFixes++
	if s.autoShare {
		return 1, nil
	}
	return 0, nil
}

func (s *crewFinderRepoStub) ShareFinder(_ context.Context, crewID, userID string, _ *domain.CrewFinderFix, _ []domain.CrewFinderToken) error {
	if crewID != finderCrewID || !s.member(userID) {
		return domain.ErrCrewFinderNotMember
	}
	s.shared++
	return nil
}

func (s *crewFinderRepoStub) StopFinder(context.Context, string, string) error {
	s.stopped++
	return nil
}

func (s *crewFinderRepoStub) PingTarget(_ context.Context, crewID, actorID, targetID string) (string, error) {
	if crewID != finderCrewID || !s.member(actorID) {
		return "", domain.ErrCrewFinderNotMember
	}
	if !s.member(targetID) {
		return "", domain.ErrCrewFinderPeer
	}
	return "Mathi", nil
}

func crewFinderRouter(repo *crewFinderRepoStub) http.Handler {
	return NewRouter(RouterConfig{CrewFinderHandler: NewCrewFinderHandler(coreServices.NewCrewFinderService(repo, nil, []byte("test-nearby-secret")), nil)})
}

func TestCrewFinderEndpoints(t *testing.T) {
	base := "/v1/crews/" + finderCrewID + "/finder"
	cases := []struct {
		name, method, path, user, body string
		status                         int
	}{
		{"sin sesión", http.MethodGet, base, "", "", http.StatusUnauthorized},
		{"fuera de la crew", http.MethodGet, base, "44444444-4444-4444-4444-444444444444", "", http.StatusNotFound},
		{"compartir fuera de la crew", http.MethodPut, base, "44444444-4444-4444-4444-444444444444", `{}`, http.StatusNotFound},
		{"body roto", http.MethodPut, base, finderUserID, `{`, http.StatusBadRequest},
		{"ubicación imposible", http.MethodPut, base, finderUserID, `{"lat":95,"lng":-56,"accuracy":5}`, http.StatusBadRequest},
		{"compartir", http.MethodPut, base, finderUserID, `{"lat":-34.9,"lng":-56.16,"accuracy":5,"uwb":[{"userId":"` + finderPeerID + `","token":"dG9rZW4="}]}`, http.StatusOK},
		{"dejar de compartir", http.MethodDelete, base, finderUserID, "", http.StatusNoContent},
		{"avisar", http.MethodPost, base + "/ping", finderUserID, `{"userId":"` + finderPeerID + `"}`, http.StatusAccepted},
		{"avisar a alguien de afuera", http.MethodPost, base + "/ping", finderUserID, `{"userId":"44444444-4444-4444-4444-444444444444"}`, http.StatusNotFound},
		{"avisarme a mí", http.MethodPost, base + "/ping", finderUserID, `{"userId":"` + finderUserID + `"}`, http.StatusBadRequest},
		{"compartir en las fiestas sin enabled", http.MethodPut, base + "/auto", finderUserID, `{}`, http.StatusBadRequest},
		{"compartir en las fiestas fuera de la crew", http.MethodPut, base + "/auto", "44444444-4444-4444-4444-444444444444", `{"enabled":true}`, http.StatusNotFound},
		{"compartir en las fiestas", http.MethodPut, base + "/auto", finderUserID, `{"enabled":true}`, http.StatusOK},
		{"envío automático sin sesión", http.MethodPost, "/v1/finder/auto-share", "", `{"lat":-34.9,"lng":-56.16,"accuracy":5}`, http.StatusUnauthorized},
		{"envío automático sin ubicación", http.MethodPost, "/v1/finder/auto-share", finderUserID, `{}`, http.StatusBadRequest},
		{"envío automático", http.MethodPost, "/v1/finder/auto-share", finderUserID, `{"lat":-34.9,"lng":-56.16,"accuracy":5}`, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doTestEventRequest(t, crewFinderRouter(&crewFinderRepoStub{}), tc.method, tc.path, tc.user, tc.body)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
		})
	}
}

func TestCrewFinderStateRequiresSharing(t *testing.T) {
	repo := &crewFinderRepoStub{}
	router := crewFinderRouter(repo)
	base := "/v1/crews/" + finderCrewID + "/finder"

	rec := doTestEventRequest(t, router, http.MethodGet, base, finderUserID, "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("get: %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	var before domain.CrewFinderState
	if err := json.Unmarshal(rec.Body.Bytes(), &before); err != nil {
		t.Fatal(err)
	}
	if before.Sharing || len(before.Members) != 1 || !before.Members[0].Sharing || before.Members[0].Location != nil || before.Members[0].UWBToken != nil {
		t.Fatalf("without sharing: %s", rec.Body.String())
	}

	rec = doTestEventRequest(t, router, http.MethodPut, base, finderUserID, `{"lat":-34.9,"lng":-56.16,"accuracy":5}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	var after domain.CrewFinderState
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil {
		t.Fatal(err)
	}
	if !after.Sharing || after.Members[0].Location == nil || after.Members[0].UWBToken == nil {
		t.Fatalf("after sharing: %s", rec.Body.String())
	}
	for _, key := range []string{`"crewId"`, `"serverTime"`, `"lat"`, `"lng"`, `"accuracy"`, `"uwbToken"`, `"live"`, `"lastSeenAt"`} {
		if !strings.Contains(rec.Body.String(), key) {
			t.Fatalf("missing %s in %s", key, rec.Body.String())
		}
	}
}

func TestCrewFinderAutoShareEndpoints(t *testing.T) {
	repo := &crewFinderRepoStub{}
	router := crewFinderRouter(repo)
	rec := doTestEventRequest(t, router, http.MethodPut, "/v1/crews/"+finderCrewID+"/finder/auto", finderUserID, `{"enabled":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"autoShare":true`) {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body.String())
	}
	rec = doTestEventRequest(t, router, http.MethodPost, "/v1/finder/auto-share", finderUserID, `{"lat":-34.9,"lng":-56.16,"accuracy":5}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"crews":1}` || repo.autoFixes != 1 {
		t.Fatalf("auto share: %d %s", rec.Code, rec.Body.String())
	}
}

func TestCrewFinderGlobalAutoShareEndpoints(t *testing.T) {
	repo := &crewFinderRepoStub{}
	router := crewFinderRouter(repo)
	rec := doTestEventRequest(t, router, http.MethodGet, "/v1/finder/auto-share", finderUserID, "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"enabled":false}` {
		t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
	}
	rec = doTestEventRequest(t, router, http.MethodPut, "/v1/finder/auto-share", finderUserID, `{"enabled":true}`)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"enabled":true}` || !repo.global {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	rec = doTestEventRequest(t, router, http.MethodPut, "/v1/finder/auto-share", finderUserID, `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("put sin enabled: %d %s", rec.Code, rec.Body.String())
	}
}
