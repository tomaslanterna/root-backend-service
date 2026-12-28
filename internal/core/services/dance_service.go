package services

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type danceService struct {
	danceRepo ports.DanceRepository
	eventRepo ports.EventRepository
	moderator ports.ContentModerationService
	ranking   *liveRankingCache
}

// UseDanceModerator revisa el nombre de las crews permanentes antes de crearlas.
func UseDanceModerator(service ports.DanceService, moderator ports.ContentModerationService) {
	if s, ok := service.(*danceService); ok {
		s.moderator = moderator
	}
}

func NewDanceService(danceRepo ports.DanceRepository, eventRepo ports.EventRepository) ports.DanceService {
	return &danceService{
		danceRepo: danceRepo,
		eventRepo: eventRepo,
		ranking:   newLiveRankingCache(liveRankingCacheTTL),
	}
}

// haversine calculates the distance between two points in meters
func haversine(lat1, lon1, lat2, lon2 float64) float64 {
	const R = 6371000 // Earth radius in meters

	phi1 := lat1 * math.Pi / 180
	phi2 := lat2 * math.Pi / 180
	deltaPhi := (lat2 - lat1) * math.Pi / 180
	deltaLambda := (lon2 - lon1) * math.Pi / 180

	a := math.Sin(deltaPhi/2)*math.Sin(deltaPhi/2) +
		math.Cos(phi1)*math.Cos(phi2)*
			math.Sin(deltaLambda/2)*math.Sin(deltaLambda/2)
	c := 2 * math.Atan2(math.Sqrt(a), math.Sqrt(1-a))

	return R * c
}

func (s *danceService) SyncSteps(ctx context.Context, userID string, req ports.SyncDanceRequest) (*domain.DanceSession, error) {
	if req.StepsCount < 0 || req.StepsCount > ports.MaxDanceStepsPerSession || math.IsNaN(req.Lat) || math.IsNaN(req.Lng) || math.IsInf(req.Lat, 0) || math.IsInf(req.Lng, 0) || req.Lat < -90 || req.Lat > 90 || req.Lng < -180 || req.Lng > 180 {
		return nil, ports.ErrInvalidDanceSync
	}
	// Validate event exists and get its coordinates
	event, err := s.eventGeofence(ctx, req.EventID, userID)
	if err != nil {
		return nil, ports.ErrDanceEventNotFound
	}

	isValidated := false

	// Validate location using Haversine
	if event.Latitude != nil && event.Longitude != nil {
		radius := 300 // fallback only if geofence_radius_meters is NULL in DB (matches COALESCE(e.geofence_radius_meters, 300))
		if event.GeofenceRadiusMeters != nil && *event.GeofenceRadiusMeters > 0 {
			radius = *event.GeofenceRadiusMeters
		}

		dist := haversine(req.Lat, req.Lng, *event.Latitude, *event.Longitude)
		if dist <= float64(radius) {
			isValidated = true
		}
	} else {
		isValidated = true
	}

	session := &domain.DanceSession{
		ID:         uuid.New().String(),
		UserID:     userID,
		EventID:    event.ID, // el id real: req.EventID puede venir como slug
		StepsCount: req.StepsCount,
		// Las horas del cliente no se usan: el repositorio guarda tu llegada a la fiesta y NOW().
		StartTime:   time.Now(),
		EndTime:     time.Now(),
		IsValidated: isValidated,
		CreatedAt:   time.Now(),
	}

	if err := s.danceRepo.SaveDanceSession(ctx, session); err != nil {
		return nil, err
	}

	return session, nil
}

// eventGeofence lee la ubicación de la fiesta con la consulta liviana si el repositorio la ofrece
// (ports.EventGeofenceReader); si no, con el detalle completo.
func (s *danceService) eventGeofence(ctx context.Context, eventID, userID string) (*domain.Event, error) {
	if reader, ok := s.eventRepo.(ports.EventGeofenceReader); ok {
		return reader.GetEventGeofence(ctx, eventID)
	}
	return s.eventRepo.GetEventByID(ctx, eventID, userID)
}

func (s *danceService) CreatePermanentCrew(ctx context.Context, creatorID string, req ports.CreateCrewRequest) (map[string]interface{}, error) {
	if s.moderator != nil && strings.TrimSpace(req.Name) != "" {
		if err := s.moderator.ValidateContent(ctx, req.Name); err != nil {
			return nil, err
		}
	}
	return s.danceRepo.CreatePermanentCrew(ctx, creatorID, req)
}

func (s *danceService) JoinPermanentCrew(ctx context.Context, userID, codeOrID string) (map[string]interface{}, error) {
	return s.danceRepo.JoinPermanentCrew(ctx, userID, codeOrID)
}

// JoinPublicCrew suma al usuario a una crew pública, sin código de invitación.
func (s *danceService) JoinPublicCrew(ctx context.Context, userID, squadID string) (map[string]interface{}, error) {
	return s.danceRepo.JoinPublicCrew(ctx, userID, squadID)
}

// DeleteCrew borra la crew (permanente o temporal), su chat y sus solicitudes. Solo quien la creó.
func (s *danceService) DeleteCrew(ctx context.Context, squadID, userID string) error {
	return s.danceRepo.DeleteCrew(ctx, squadID, userID)
}

// SetCrewVisibility cambia una crew entre pública y privada. Solo quien la creó.
func (s *danceService) SetCrewVisibility(ctx context.Context, squadID, userID string, isPublic bool) error {
	return s.danceRepo.SetCrewVisibility(ctx, squadID, userID, isPublic)
}

func (s *danceService) IsCrewMember(ctx context.Context, squadID, userID string) (bool, error) {
	return s.danceRepo.IsCrewMember(ctx, squadID, userID)
}

func (s *danceService) RegenerateCrewInviteCode(ctx context.Context, squadID, userID string) (string, error) {
	return s.danceRepo.RegenerateCrewInviteCode(ctx, squadID, userID)
}

func (s *danceService) GetCrewInvitePreview(ctx context.Context, inviteCode, viewerID string) (map[string]interface{}, error) {
	return s.danceRepo.GetCrewInvitePreview(ctx, inviteCode, viewerID)
}

func (s *danceService) AddCrewMembers(ctx context.Context, squadID string, memberIDs []string, actorUserID string) (map[string]interface{}, error) {
	return s.danceRepo.AddCrewMembers(ctx, squadID, memberIDs, actorUserID)
}

func (s *danceService) RemoveCrewMember(ctx context.Context, squadID, userID, actorUserID string) error {
	return s.danceRepo.RemoveCrewMember(ctx, squadID, userID, actorUserID)
}

func (s *danceService) CanViewCrew(ctx context.Context, squadID, viewerID string) (bool, error) {
	return s.danceRepo.CanViewCrew(ctx, squadID, viewerID)
}

func (s *danceService) AddCrewEvent(ctx context.Context, squadID, eventID, userID string) error {
	return s.danceRepo.AddCrewEvent(ctx, squadID, eventID, userID)
}

func (s *danceService) GetCrewLeaderboards(ctx context.Context, squadID string, eventID *string) (map[string]interface{}, error) {
	allTime, err := s.danceRepo.GetCrewLeaderboardAllTime(ctx, squadID)
	if err != nil {
		return nil, err
	}

	nights, err := s.danceRepo.CountCrewNightsWithSteps(ctx, squadID)
	if err != nil {
		return nil, err
	}

	// Totales calculados con el mismo criterio que el ranking, para que la app no los derive de otro lado.
	response := map[string]interface{}{
		"allTime":           allTime,
		"allTimeTotalSteps": sumLeaderboardSteps(allTime),
		"nightsWithSteps":   nights,
	}

	targetEventID := ""
	if eventID != nil && *eventID != "" {
		targetEventID = *eventID
	} else {
		events, err := s.danceRepo.GetCrewEvents(ctx, squadID)
		if err == nil && len(events) > 0 {
			if eid, ok := events[0]["id"].(string); ok {
				targetEventID = eid
			}
		}
	}

	if targetEventID != "" {
		byEvent, err := s.danceRepo.GetCrewLeaderboardByEvent(ctx, squadID, targetEventID)
		if err == nil {
			response["byEvent"] = byEvent
			response["eventId"] = targetEventID
			response["eventTotalSteps"] = sumLeaderboardSteps(byEvent)
		}
	}

	return response, nil
}

func sumLeaderboardSteps(rows []map[string]interface{}) int {
	total := 0
	for _, row := range rows {
		switch v := row["steps"].(type) {
		case int:
			total += v
		case int64:
			total += int(v)
		case float64:
			total += int(v)
		}
	}
	return total
}

func (s *danceService) GetUserCrews(ctx context.Context, userID string) ([]map[string]interface{}, error) {
	return s.danceRepo.GetUserCrews(ctx, userID)
}

func (s *danceService) GetAllCrews(ctx context.Context) ([]map[string]interface{}, error) {
	return s.danceRepo.GetAllCrews(ctx)
}

func (s *danceService) GetUserDanceSessions(ctx context.Context, userID string) ([]map[string]interface{}, error) {
	return s.danceRepo.GetUserDanceSessions(ctx, userID)
}

func (s *danceService) GetCrewByID(ctx context.Context, squadID string) (map[string]interface{}, error) {
	return s.danceRepo.GetCrewByID(ctx, squadID)
}

func (s *danceService) GetCrewEvents(ctx context.Context, squadID string) ([]map[string]interface{}, error) {
	return s.danceRepo.GetCrewEvents(ctx, squadID)
}

func (s *danceService) GetEventLiveRanking(ctx context.Context, eventID, viewerID string) (map[string]interface{}, error) {
	// El ranking completo se cachea por evento; lo que cambia según quién mira se filtra después.
	ranking, err := s.ranking.get(ctx, eventID, func(ctx context.Context) (map[string]interface{}, error) {
		return s.danceRepo.GetEventLiveRanking(ctx, eventID)
	})
	if err != nil {
		return nil, err
	}
	var following, blocked []string
	if viewerID != "" {
		if following, blocked, err = s.danceRepo.RankingViewer(ctx, viewerID); err != nil {
			return nil, fmt.Errorf("loading ranking viewer: %w", err)
		}
	}
	return rankingFor(ranking, viewerID, following, blocked), nil
}

// rankingFor devuelve una copia del ranking (el original está en el caché y lo comparten todos) con lo que puede ver
// quien consulta. Dice quién está en la fiesta en este momento, que es justo lo que un perfil privado no muestra. Los
// puestos no se corrigen: si falta alguien, queda el salto.
func rankingFor(ranking map[string]interface{}, viewerID string, following, blocked []string) map[string]interface{} {
	entries, _ := ranking["data"].([]map[string]interface{})
	visible := make([]map[string]interface{}, 0, len(entries))
	for _, entry := range entries {
		id, _ := entry["userId"].(string)
		private, _ := entry["isPrivate"].(bool)
		if id != viewerID && (slices.Contains(blocked, id) || (private && !slices.Contains(following, id))) {
			continue
		}
		public := maps.Clone(entry)
		delete(public, "isPrivate")
		visible = append(visible, public)
	}
	out := maps.Clone(ranking)
	out["data"] = visible
	return out
}
