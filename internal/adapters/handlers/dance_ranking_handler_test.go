package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Tests de los endpoints de pasos y rankings: sincronizar pasos, ranking en vivo de una fiesta,
// rankings de crew, "mis crews" y "mis sesiones".

type rankingDanceService struct {
	ports.DanceService
	syncUser      string
	syncReq       ports.SyncDanceRequest
	syncErr       error
	liveEventID   string
	liveErr       error
	boardSquad    string
	boardEvent    *string
	boardErr      error
	allCrews      []map[string]interface{}
	userCrews     []map[string]interface{}
	userCrewsUser string
	sessions      []map[string]interface{}
	crewsErr      error
}

func (s *rankingDanceService) SyncSteps(_ context.Context, userID string, req ports.SyncDanceRequest) (*domain.DanceSession, error) {
	s.syncUser, s.syncReq = userID, req
	if s.syncErr != nil {
		return nil, s.syncErr
	}
	return &domain.DanceSession{ID: "s1", UserID: userID, EventID: req.EventID, StepsCount: req.StepsCount, IsValidated: true}, nil
}

func (s *rankingDanceService) GetEventLiveRanking(_ context.Context, eventID, _ string) (map[string]interface{}, error) {
	s.liveEventID = eventID
	if s.liveErr != nil {
		return nil, s.liveErr
	}
	return map[string]interface{}{"eventId": eventID, "totalDancers": 1, "data": []map[string]interface{}{{"rank": 1, "steps": 10}}}, nil
}

func (s *rankingDanceService) GetCrewLeaderboards(_ context.Context, squadID string, eventID *string) (map[string]interface{}, error) {
	s.boardSquad, s.boardEvent = squadID, eventID
	if s.boardErr != nil {
		return nil, s.boardErr
	}
	return map[string]interface{}{"allTime": []map[string]interface{}{}}, nil
}

func (s *rankingDanceService) GetAllCrews(context.Context) ([]map[string]interface{}, error) {
	return s.allCrews, s.crewsErr
}

func (s *rankingDanceService) GetUserCrews(_ context.Context, userID string) ([]map[string]interface{}, error) {
	s.userCrewsUser = userID
	return s.userCrews, s.crewsErr
}

func (s *rankingDanceService) GetUserDanceSessions(context.Context, string) ([]map[string]interface{}, error) {
	return s.sessions, s.crewsErr
}

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]interface{} {
	t.Helper()
	var body map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("respuesta no es JSON: %s", rec.Body.String())
	}
	return body
}

func TestSyncStepsRequiresSession(t *testing.T) {
	svc := &rankingDanceService{}
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).SyncSteps(rec, visibilityRequest(http.MethodPost, "/v1/dance/sync", "", `{"eventId":"e1","stepsCount":10}`, nil))
	if rec.Code != http.StatusUnauthorized || svc.syncUser != "" {
		t.Fatalf("status = %d, llamó al servicio = %v", rec.Code, svc.syncUser != "")
	}
}

func TestSyncStepsRejectsInvalidJSON(t *testing.T) {
	svc := &rankingDanceService{}
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).SyncSteps(rec, visibilityRequest(http.MethodPost, "/v1/dance/sync", "user-1", `{"stepsCount":"muchos"}`, nil))
	if rec.Code != http.StatusBadRequest || svc.syncUser != "" {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestSyncStepsUsesSessionUserAndReturnsSession(t *testing.T) {
	svc := &rankingDanceService{}
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).SyncSteps(rec, visibilityRequest(http.MethodPost, "/v1/dance/sync", "user-1",
		`{"eventId":"e1","stepsCount":120,"lat":-34.9,"lng":-56.16,"userId":"otro"}`, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if svc.syncUser != "user-1" || svc.syncReq.EventID != "e1" || svc.syncReq.StepsCount != 120 || svc.syncReq.Lat != -34.9 {
		t.Fatalf("SyncSteps recibió user=%q req=%+v", svc.syncUser, svc.syncReq)
	}
}

func TestSyncStepsServiceErrorIsNotSuccess(t *testing.T) {
	svc := &rankingDanceService{syncErr: errors.New("db down")}
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).SyncSteps(rec, visibilityRequest(http.MethodPost, "/v1/dance/sync", "user-1", `{"eventId":"e1","stepsCount":1}`, nil))
	if rec.Code < 400 {
		t.Fatalf("un error del servicio no puede responder %d", rec.Code)
	}
}

func TestEventLiveRankingHandler(t *testing.T) {
	svc := &rankingDanceService{}
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetEventLiveRanking(rec, visibilityRequest(http.MethodGet, "/v1/events/e1/live-ranking", "", "", map[string]string{"id": "  e1 "}))
	if rec.Code != http.StatusOK || svc.liveEventID != "e1" {
		t.Fatalf("status = %d, evento = %q", rec.Code, svc.liveEventID)
	}
	if body := decodeBody(t, rec); body["eventId"] != "e1" {
		t.Fatalf("respuesta inesperada: %+v", body)
	}

	rec = httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetEventLiveRanking(rec, visibilityRequest(http.MethodGet, "/v1/events//live-ranking", "", "", map[string]string{"id": " "}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("id vacío: status = %d", rec.Code)
	}

	svc = &rankingDanceService{liveErr: errors.New("db down")}
	rec = httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetEventLiveRanking(rec, visibilityRequest(http.MethodGet, "/v1/events/e1/live-ranking", "", "", map[string]string{"id": "e1"}))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("error: status = %d", rec.Code)
	}
	if body := decodeBody(t, rec); body["error"] == "db down" || body["message"] == "db down" {
		t.Fatalf("no debería exponer el error interno: %+v", body)
	}
}

func TestCrewLeaderboardsHandlerForwardsEventFilter(t *testing.T) {
	svc := &rankingDanceService{}
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetCrewLeaderboards(rec, visibilityRequest(http.MethodGet, "/v1/crews/c1/leaderboards?eventId=e9", "user-1", "", map[string]string{"id": "c1"}))
	if rec.Code != http.StatusOK || svc.boardSquad != "c1" || svc.boardEvent == nil || *svc.boardEvent != "e9" {
		t.Fatalf("status = %d, squad = %q, evento = %v", rec.Code, svc.boardSquad, svc.boardEvent)
	}

	svc = &rankingDanceService{}
	rec = httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetCrewLeaderboards(rec, visibilityRequest(http.MethodGet, "/v1/crews/c1/leaderboards", "user-1", "", map[string]string{"id": "c1"}))
	if rec.Code != http.StatusOK || svc.boardEvent != nil {
		t.Fatalf("sin eventId no debería filtrar: status = %d, evento = %v", rec.Code, svc.boardEvent)
	}

	svc = &rankingDanceService{boardErr: errors.New("db down")}
	rec = httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetCrewLeaderboards(rec, visibilityRequest(http.MethodGet, "/v1/crews/c1/leaderboards", "user-1", "", map[string]string{"id": "c1"}))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("error: status = %d", rec.Code)
	}
}

func TestMyCrewsAllScopeHidesInviteCodes(t *testing.T) {
	svc := &rankingDanceService{allCrews: []map[string]interface{}{
		{"id": "c1", "inviteCode": "SECRETO", "invite_code": "SECRETO"},
		{"id": "c2"},
	}}
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetMyCrews(rec, visibilityRequest(http.MethodGet, "/v1/crews/me?scope=all", "", "", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	data := decodeBody(t, rec)["data"].([]interface{})
	for _, raw := range data {
		crew := raw.(map[string]interface{})
		if _, ok := crew["inviteCode"]; ok {
			t.Fatalf("el listado público expone el código: %+v", crew)
		}
		if _, ok := crew["invite_code"]; ok {
			t.Fatalf("el listado público expone el código: %+v", crew)
		}
	}
}

func TestMyCrewsRequiresSessionAndNeverReturnsNull(t *testing.T) {
	svc := &rankingDanceService{}
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetMyCrews(rec, visibilityRequest(http.MethodGet, "/v1/crews/me", "", "", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("sin sesión: status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetMyCrews(rec, visibilityRequest(http.MethodGet, "/v1/crews/me", "user-1", "", nil))
	if rec.Code != http.StatusOK || svc.userCrewsUser != "user-1" {
		t.Fatalf("status = %d, usuario = %q", rec.Code, svc.userCrewsUser)
	}
	if data, ok := decodeBody(t, rec)["data"].([]interface{}); !ok || len(data) != 0 {
		t.Fatalf("se esperaba data = [], vino %s", rec.Body.String())
	}

	rec = httptest.NewRecorder()
	(&DanceHandler{danceService: &rankingDanceService{crewsErr: errors.New("db down")}}).GetMyCrews(rec, visibilityRequest(http.MethodGet, "/v1/crews/me", "user-1", "", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("error: status = %d", rec.Code)
	}
}

func TestMyDanceSessionsHandler(t *testing.T) {
	svc := &rankingDanceService{}
	rec := httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetMyDanceSessions(rec, visibilityRequest(http.MethodGet, "/v1/dance/sessions", "", "", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("sin sesión: status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetMyDanceSessions(rec, visibilityRequest(http.MethodGet, "/v1/dance/sessions", "user-1", "", nil))
	if data, ok := decodeBody(t, rec)["data"].([]interface{}); rec.Code != http.StatusOK || !ok || len(data) != 0 {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	svc = &rankingDanceService{sessions: []map[string]interface{}{{"eventId": "e1", "steps": 900}}}
	rec = httptest.NewRecorder()
	(&DanceHandler{danceService: svc}).GetMyDanceSessions(rec, visibilityRequest(http.MethodGet, "/v1/dance/sessions", "user-1", "", nil))
	if data := decodeBody(t, rec)["data"].([]interface{}); len(data) != 1 {
		t.Fatalf("se esperaba una sesión: %s", rec.Body.String())
	}
}
