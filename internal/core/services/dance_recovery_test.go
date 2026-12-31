package services

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type fakeRecoveryRepo struct {
	fakeDanceRepo
	arrival *ports.ReportDanceArrivalRequest
	catchUp *ports.DanceCatchUpRequest
	maxAge  time.Duration
}

func (f *fakeRecoveryRepo) ReportArrival(ctx context.Context, userID string, req ports.ReportDanceArrivalRequest) (*domain.DanceArrival, error) {
	f.arrival = &req
	return &domain.DanceArrival{ArrivedAt: req.ObservedAt}, nil
}

func (f *fakeRecoveryRepo) ListPendingCatchUps(ctx context.Context, userID string, maxAge time.Duration) ([]ports.DanceCatchUp, error) {
	f.maxAge = maxAge
	return nil, nil
}

func (f *fakeRecoveryRepo) CatchUpSteps(ctx context.Context, userID string, req ports.DanceCatchUpRequest, maxAge time.Duration) (int, error) {
	f.catchUp = &req
	f.maxAge = maxAge
	return req.TotalSteps, nil
}

func (f *fakeRecoveryRepo) PruneStepReports(context.Context, time.Duration) error { return nil }

func TestReportArrivalValidation(t *testing.T) {
	now := time.Date(2026, 12, 13, 4, 0, 0, 0, time.UTC)
	danceNow = func() time.Time { return now }
	defer func() { danceNow = time.Now }()

	valid := ports.ReportDanceArrivalRequest{EventID: "ev", Lat: -34.9, Lng: -56.1, Accuracy: 30, ObservedAt: now.Add(-time.Hour)}
	cases := map[string]func(r *ports.ReportDanceArrivalRequest){
		"sin evento":         func(r *ports.ReportDanceArrivalRequest) { r.EventID = "  " },
		"latitud imposible":  func(r *ports.ReportDanceArrivalRequest) { r.Lat = 91 },
		"longitud NaN":       func(r *ports.ReportDanceArrivalRequest) { r.Lng = math.NaN() },
		"precisión negativa": func(r *ports.ReportDanceArrivalRequest) { r.Accuracy = -1 },
		"precisión muy mala": func(r *ports.ReportDanceArrivalRequest) { r.Accuracy = ports.DanceArrivalMaxAccuracyMeters + 1 },
		"sin hora":           func(r *ports.ReportDanceArrivalRequest) { r.ObservedAt = time.Time{} },
		"en el futuro":       func(r *ports.ReportDanceArrivalRequest) { r.ObservedAt = now.Add(10 * time.Minute) },
		"más vieja que 7 días": func(r *ports.ReportDanceArrivalRequest) {
			r.ObservedAt = now.Add(-ports.DanceArrivalMaxAge - time.Minute)
		},
	}
	for name, mutate := range cases {
		repo := &fakeRecoveryRepo{}
		req := valid
		mutate(&req)
		if _, err := NewDanceService(repo, nil).ReportArrival(context.Background(), "u", req); !errors.Is(err, ports.ErrInvalidDanceSync) {
			t.Errorf("%s: err = %v, want ErrInvalidDanceSync", name, err)
		}
		if repo.arrival != nil {
			t.Errorf("%s: reached the repository", name)
		}
	}

	repo := &fakeRecoveryRepo{}
	req := valid
	req.ObservedAt = now.Add(time.Minute) // reloj un poco adelantado: se acepta como "ahora"
	if _, err := NewDanceService(repo, nil).ReportArrival(context.Background(), "u", req); err != nil {
		t.Fatal(err)
	}
	if repo.arrival == nil || !repo.arrival.ObservedAt.Equal(now) {
		t.Fatalf("observedAt = %+v, want clamped to now", repo.arrival)
	}
}

func TestCatchUpStepsValidation(t *testing.T) {
	repo := &fakeRecoveryRepo{}
	svc := NewDanceService(repo, nil)
	for _, total := range []int{-1, ports.MaxDanceStepsPerSession + 1} {
		if _, err := svc.CatchUpSteps(context.Background(), "u", ports.DanceCatchUpRequest{EventID: "ev", TotalSteps: total}); !errors.Is(err, ports.ErrInvalidDanceSync) {
			t.Errorf("total %d: err = %v, want ErrInvalidDanceSync", total, err)
		}
	}
	steps, err := svc.CatchUpSteps(context.Background(), "u", ports.DanceCatchUpRequest{EventID: " ev ", TotalSteps: 900})
	if err != nil || steps != 900 || repo.catchUp.EventID != "ev" || repo.maxAge != ports.DanceCatchUpMaxAge {
		t.Fatalf("catch-up = %d, %v, %+v, %v", steps, err, repo.catchUp, repo.maxAge)
	}
}

// El detalle de la lectura es informativo: un valor imposible se descarta y los pasos se guardan igual.
func TestCatchUpStepsDropsImpossibleDetails(t *testing.T) {
	repo := &fakeRecoveryRepo{}
	svc := NewDanceService(repo, nil)
	negative, fine, future := -1, 1200, time.Now().Add(time.Hour)
	if _, err := svc.CatchUpSteps(context.Background(), "u", ports.DanceCatchUpRequest{EventID: "ev", TotalSteps: 1200,
		HealthSteps: &negative, SensorSteps: &fine, From: &future, Platform: "windows"}); err != nil {
		t.Fatal(err)
	}
	got := repo.catchUp
	if got.HealthSteps != nil || got.SensorSteps == nil || *got.SensorSteps != 1200 || got.From != nil || got.Platform != "" {
		t.Fatalf("details = %+v", got)
	}
}

func TestDanceRecoveryNeedsRepository(t *testing.T) {
	svc := NewDanceService(&fakeDanceRepo{}, nil)
	if _, err := svc.PendingCatchUps(context.Background(), "u"); !errors.Is(err, ports.ErrDanceRecoveryUnavailable) {
		t.Fatalf("err = %v, want ErrDanceRecoveryUnavailable", err)
	}
}
