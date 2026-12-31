package services

import (
	"context"
	"math"
	"strings"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Llegada registrada por la app nativa y puesta al día después de la fiesta. Ver ports.ReportDanceArrivalRequest.

// danceNow se reemplaza en los tests.
var danceNow = time.Now

func (s *danceService) recoveryRepo() (ports.DanceRecoveryRepository, error) {
	repo, ok := s.danceRepo.(ports.DanceRecoveryRepository)
	if !ok {
		return nil, ports.ErrDanceRecoveryUnavailable
	}
	return repo, nil
}

// ReportArrival valida lo que no depende de la fiesta (coordenadas, precisión, hora) y deja al repositorio el resto
// (RSVP, horario y geocerca a esa hora). Una lectura con hora en el futuro, más vieja que ports.DanceArrivalMaxAge o
// con más error que ports.DanceArrivalMaxAccuracyMeters es ErrInvalidDanceSync.
func (s *danceService) ReportArrival(ctx context.Context, userID string, req ports.ReportDanceArrivalRequest) (*domain.DanceArrival, error) {
	repo, err := s.recoveryRepo()
	if err != nil {
		return nil, err
	}
	req.EventID = strings.TrimSpace(req.EventID)
	if req.EventID == "" || !validCoordinates(req.Lat, req.Lng) ||
		math.IsNaN(req.Accuracy) || math.IsInf(req.Accuracy, 0) || req.Accuracy < 0 ||
		req.Accuracy > ports.DanceArrivalMaxAccuracyMeters || req.ObservedAt.IsZero() {
		return nil, ports.ErrInvalidDanceSync
	}
	now := danceNow()
	if req.ObservedAt.After(now.Add(ports.DanceArrivalMaxFutureSkew)) || req.ObservedAt.Before(now.Add(-ports.DanceArrivalMaxAge)) {
		return nil, ports.ErrInvalidDanceSync
	}
	if req.ObservedAt.After(now) {
		req.ObservedAt = now
	}
	return repo.ReportArrival(ctx, userID, req)
}

func (s *danceService) PendingCatchUps(ctx context.Context, userID string) ([]ports.DanceCatchUp, error) {
	repo, err := s.recoveryRepo()
	if err != nil {
		return nil, err
	}
	return repo.ListPendingCatchUps(ctx, userID, ports.DanceCatchUpMaxAge)
}

// CatchUpSteps guarda el total de pasos de una fiesta terminada. Total negativo o imposible: ErrInvalidDanceSync.
func (s *danceService) CatchUpSteps(ctx context.Context, userID string, req ports.DanceCatchUpRequest) (int, error) {
	repo, err := s.recoveryRepo()
	if err != nil {
		return 0, err
	}
	req.EventID = strings.TrimSpace(req.EventID)
	if req.EventID == "" || req.TotalSteps < 0 || req.TotalSteps > ports.MaxDanceStepsPerSession {
		return 0, ports.ErrInvalidDanceSync
	}
	req.HealthSteps = reportedSteps(req.HealthSteps)
	req.SensorSteps = reportedSteps(req.SensorSteps)
	if req.Platform != "ios" && req.Platform != "android" {
		req.Platform = ""
	}
	if now := danceNow(); req.From != nil && (req.From.After(now) || req.From.Before(now.Add(-2*ports.DanceCatchUpMaxAge))) {
		req.From = nil
	}
	return repo.CatchUpSteps(ctx, userID, req, ports.DanceCatchUpMaxAge)
}

// reportedSteps descarta una lectura informativa imposible (no hace fallar la puesta al día).
func reportedSteps(steps *int) *int {
	if steps == nil || *steps < 0 || *steps > 10*ports.MaxDanceStepsPerSession {
		return nil
	}
	return steps
}

func validCoordinates(lat, lng float64) bool {
	return !math.IsNaN(lat) && !math.IsNaN(lng) && !math.IsInf(lat, 0) && !math.IsInf(lng, 0) &&
		lat >= -90 && lat <= 90 && lng >= -180 && lng <= 180
}
