package services

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// "Buscar a la crew" en la fiesta: GPS para acercarse y UWB (Nearby Interaction) para la flecha exacta.
// Ver domain/crew_finder.go.
type crewFinderService struct {
	repo          ports.CrewFinderRepository
	notifications ports.NotificationPublisher
	now           func() time.Time
}

func NewCrewFinderService(repo ports.CrewFinderRepository, notifications ports.NotificationPublisher) ports.CrewFinderService {
	return &crewFinderService{repo: repo, notifications: notifications, now: time.Now}
}

func validFinderIDs(ids ...string) bool {
	for _, id := range ids {
		if _, err := uuid.Parse(id); err != nil {
			return false
		}
	}
	return true
}

func (s *crewFinderService) State(ctx context.Context, crewID, userID string) (*domain.CrewFinderState, error) {
	if !validFinderIDs(crewID, userID) {
		return nil, domain.ErrCrewFinderNotMember
	}
	now := s.now()
	members, sharing, err := s.repo.FinderMembers(ctx, crewID, userID, now.Add(-domain.CrewFinderLocationTTL), now.Add(-domain.CrewFinderUWBTokenTTL))
	if err != nil {
		return nil, fmt.Errorf("crew finder members: %w", err)
	}
	if members == nil {
		members = []domain.CrewFinderMember{}
	}
	for i := range members {
		m := &members[i]
		m.Sharing = m.LastSeenAt != nil
		m.Live = m.LastSeenAt != nil && now.Sub(*m.LastSeenAt) < domain.CrewFinderLiveWindow
		// Reciprocidad: sin compartir la tuya no ves la de nadie (ni los tokens, que también dicen que está cerca).
		if !sharing {
			m.Location = nil
			m.UWBToken = nil
		}
	}
	return &domain.CrewFinderState{CrewID: crewID, Sharing: sharing, Members: members, ServerAt: now.UTC()}, nil
}

func (s *crewFinderService) Share(ctx context.Context, crewID, userID string, req ports.CrewFinderShareRequest) (*domain.CrewFinderState, error) {
	if !validFinderIDs(crewID, userID) {
		return nil, domain.ErrCrewFinderNotMember
	}
	fix, err := s.finderFix(req)
	if err != nil {
		return nil, err
	}
	tokens, err := finderTokens(userID, req.UWB)
	if err != nil {
		return nil, err
	}
	if err := s.repo.ShareFinder(ctx, crewID, userID, fix, tokens); err != nil {
		return nil, fmt.Errorf("crew finder share: %w", err)
	}
	return s.State(ctx, crewID, userID)
}

// finderFix: nil si no vino ubicación o si vino pero es demasiado imprecisa (se ignora: adentro de un boliche el
// GPS puede dar 300 m, y eso no es un error del cliente). 400 si es imposible.
func (s *crewFinderService) finderFix(req ports.CrewFinderShareRequest) (*domain.CrewFinderFix, error) {
	if req.Latitude == nil && req.Longitude == nil && req.Accuracy == nil {
		return nil, nil
	}
	if req.Latitude == nil || req.Longitude == nil || req.Accuracy == nil {
		return nil, &domain.ValidationError{Message: "lat, lng y accuracy van juntos"}
	}
	now := s.now()
	fix := domain.CrewFinderFix{Latitude: *req.Latitude, Longitude: *req.Longitude, Accuracy: *req.Accuracy, ObservedAt: now}
	if req.ObservedAt != nil && !req.ObservedAt.IsZero() {
		at := *req.ObservedAt
		if at.After(now.Add(2*time.Minute)) || now.Sub(at) > domain.CrewFinderMaxFixAge {
			return nil, &domain.ValidationError{Message: "observedAt fuera de rango"}
		}
		if at.After(now) {
			at = now
		}
		fix.ObservedAt = at
	}
	if *req.Accuracy > domain.CrewFinderMaxAccuracyMeters {
		return nil, nil
	}
	if !fix.Valid() {
		return nil, &domain.ValidationError{Message: "Ubicación inválida"}
	}
	return &fix, nil
}

func finderTokens(userID string, offers []ports.CrewFinderUWBOffer) ([]domain.CrewFinderToken, error) {
	if len(offers) > domain.CrewFinderMaxTokens {
		return nil, &domain.ValidationError{Message: "Demasiados tokens"}
	}
	seen := make(map[string]bool, len(offers))
	tokens := make([]domain.CrewFinderToken, 0, len(offers))
	for _, offer := range offers {
		to := strings.ToLower(strings.TrimSpace(offer.UserID))
		if !validFinderIDs(to) || to == strings.ToLower(userID) {
			return nil, &domain.ValidationError{Message: "userId inválido"}
		}
		token := strings.TrimSpace(offer.Token)
		if token == "" || len(token) > domain.CrewFinderMaxTokenLength {
			return nil, &domain.ValidationError{Message: "token inválido"}
		}
		if _, err := base64.StdEncoding.DecodeString(token); err != nil {
			return nil, &domain.ValidationError{Message: "token inválido"}
		}
		if seen[to] {
			continue
		}
		seen[to] = true
		tokens = append(tokens, domain.CrewFinderToken{ToUserID: to, Token: token})
	}
	return tokens, nil
}

func (s *crewFinderService) Stop(ctx context.Context, crewID, userID string) error {
	if !validFinderIDs(crewID, userID) {
		return domain.ErrCrewFinderNotMember
	}
	if err := s.repo.StopFinder(ctx, crewID, userID); err != nil {
		return fmt.Errorf("crew finder stop: %w", err)
	}
	return nil
}

func (s *crewFinderService) Ping(ctx context.Context, crewID, userID, targetID string) error {
	if !validFinderIDs(crewID, userID) {
		return domain.ErrCrewFinderNotMember
	}
	if !validFinderIDs(targetID) {
		return domain.ErrCrewFinderPeer
	}
	if strings.EqualFold(userID, targetID) {
		return domain.ErrCrewFinderSelf
	}
	name, err := s.repo.PingTarget(ctx, crewID, userID, targetID)
	if err != nil {
		return err
	}
	if s.notifications == nil {
		return nil
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Alguien de tu crew"
	}
	err = s.notifications.Publish(ctx, domain.NotificationInput{
		UserID:    targetID,
		Type:      "crew.finder_ping",
		Category:  domain.NotificationCrews,
		Title:     name + " te está buscando",
		Body:      "Abrí root para que te encuentre en la fiesta.",
		Data:      map[string]string{"crew_id": crewID, "user_id": userID},
		DedupeKey: domain.CrewFinderPingDedupeKey(crewID, userID, s.now()),
	})
	if err != nil {
		return fmt.Errorf("crew finder ping: %w", err)
	}
	return nil
}
