package services

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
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
	// nearbySecret: de dónde salen las claves del Bluetooth directo (domain.CrewFinderNearbySecret). Sin él no se
	// mandan claves y la app pasa los tokens solo por el backend.
	nearbySecret []byte
	now          func() time.Time
}

func NewCrewFinderService(repo ports.CrewFinderRepository, notifications ports.NotificationPublisher, nearbySecret []byte) ports.CrewFinderService {
	return &crewFinderService{repo: repo, notifications: notifications, nearbySecret: nearbySecret, now: time.Now}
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
	members, viewer, err := s.repo.FinderMembers(ctx, crewID, userID, now.Add(-domain.CrewFinderLocationTTL), now.Add(-domain.CrewFinderUWBTokenTTL))
	if err != nil {
		return nil, fmt.Errorf("crew finder members: %w", err)
	}
	if members == nil {
		members = []domain.CrewFinderMember{}
	}
	for i := range members {
		m := &members[i]
		m.Sharing = m.LastSeenAt != nil
		// Una ubicación mandada con el teléfono bloqueado no es la pantalla abierta (ver crew_finder_background.go).
		m.Live = m.LastSeenAt != nil && !m.SeenInBackground && now.Sub(*m.LastSeenAt) < domain.CrewFinderLiveWindow
		// Reciprocidad: sin compartir la tuya no ves la de nadie (ni los tokens, que también dicen que está cerca, ni las
		// claves para reconocerlo por Bluetooth).
		if !viewer.Sharing {
			m.Location = nil
			m.UWBToken = nil
			continue
		}
		// También quien activó "compartir en las fiestas" sin compartir ahora: con el teléfono bloqueado se lo puede
		// reconocer por Bluetooth aunque en la fiesta no haya datos para pedir el estado de nuevo.
		if m.Sharing || m.AutoShare {
			m.NearbyKeys = domain.CrewFinderNearbyKeys(s.nearbySecret, m.UserID, now)
		}
	}
	state := &domain.CrewFinderState{CrewID: crewID, Sharing: viewer.Sharing, AutoShare: viewer.AutoShare, Members: members, ServerAt: now.UTC()}
	if viewer.Sharing {
		if keys := domain.CrewFinderNearbyKeys(s.nearbySecret, userID, now); keys != nil {
			state.Nearby = &domain.CrewFinderNearby{Keys: keys}
		}
	}
	return state, nil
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
	// Las apps anteriores no lo mandan: sin el campo no se toca lo anotado.
	if req.Searching != nil {
		target := strings.ToLower(strings.TrimSpace(*req.Searching))
		if target != "" && (!validFinderIDs(target) || target == strings.ToLower(userID)) {
			return nil, &domain.ValidationError{Message: "searching inválido"}
		}
		if err := s.repo.SetSearching(ctx, crewID, userID, target); err != nil {
			return nil, fmt.Errorf("crew finder searching: %w", err)
		}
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

func (s *crewFinderService) SetAutoShare(ctx context.Context, crewID, userID string, enabled bool) (*domain.CrewFinderState, error) {
	if !validFinderIDs(crewID, userID) {
		return nil, domain.ErrCrewFinderNotMember
	}
	if err := s.repo.SetAutoShare(ctx, crewID, userID, enabled); err != nil {
		return nil, fmt.Errorf("crew finder auto share: %w", err)
	}
	return s.State(ctx, crewID, userID)
}

func (s *crewFinderService) GlobalAutoShare(ctx context.Context, userID string) (bool, error) {
	if !validFinderIDs(userID) {
		return false, domain.ErrCrewFinderNotMember
	}
	return s.repo.GlobalAutoShare(ctx, userID)
}

func (s *crewFinderService) SetGlobalAutoShare(ctx context.Context, userID string, enabled bool) (bool, error) {
	if !validFinderIDs(userID) {
		return false, domain.ErrCrewFinderNotMember
	}
	if err := s.repo.SetGlobalAutoShare(ctx, userID, enabled); err != nil {
		return false, fmt.Errorf("crew finder global auto share: %w", err)
	}
	return enabled, nil
}

func (s *crewFinderService) AutoShare(ctx context.Context, userID string, req ports.CrewFinderShareRequest) (int, error) {
	if !validFinderIDs(userID) {
		return 0, domain.ErrCrewFinderNotMember
	}
	if len(req.UWB) > 0 {
		return 0, &domain.ValidationError{Message: "uwb no va en este pedido"}
	}
	fix, err := s.finderFix(req)
	if err != nil {
		return 0, err
	}
	if fix == nil {
		// Sin ubicación (o muy imprecisa) no hay nada que guardar.
		if req.Latitude == nil {
			return 0, &domain.ValidationError{Message: "lat, lng y accuracy son obligatorios"}
		}
		return 0, nil
	}
	crews, err := s.repo.AutoShareFix(ctx, userID, *fix, domain.CrewFinderPartyLead, domain.CrewFinderPartyTail)
	if err != nil {
		return 0, fmt.Errorf("crew finder auto share fix: %w", err)
	}
	return crews, nil
}

// Background: ver domain/crew_finder_background.go.
func (s *crewFinderService) Background(ctx context.Context, userID string, req ports.CrewFinderBackgroundRequest) (*domain.CrewFinderBackgroundState, error) {
	if !validFinderIDs(userID) {
		return nil, domain.ErrCrewFinderNotMember
	}
	tokens, err := finderTokens(userID, req.UWB)
	if err != nil {
		return nil, err
	}
	fix, err := s.finderFix(ports.CrewFinderShareRequest{Latitude: req.Latitude, Longitude: req.Longitude, Accuracy: req.Accuracy, ObservedAt: req.ObservedAt})
	if err != nil {
		var invalid *domain.ValidationError
		if !errors.As(err, &invalid) {
			return nil, err
		}
		// Con el teléfono bloqueado nadie ve el error: una lectura vieja o rota no frena el aviso ni los tokens UWB
		// (la respuesta dice locationSaved false).
		fix = nil
	}
	state, err := s.repo.BackgroundShare(ctx, userID, fix, tokens, domain.CrewFinderPartyLead, domain.CrewFinderPartyTail)
	if err != nil {
		return nil, fmt.Errorf("crew finder background: %w", err)
	}
	if state == nil {
		state = &domain.CrewFinderBackgroundState{}
	}
	state.ServerAt = s.now().UTC()
	if state.Peers == nil {
		state.Peers = []domain.CrewFinderBackgroundPeer{}
	}
	if !state.Active {
		state.Until = nil
		state.LocationSaved = false
		state.Peers = []domain.CrewFinderBackgroundPeer{}
		state.NextPollMs = domain.CrewFinderBackgroundIdlePoll.Milliseconds()
		return state, nil
	}
	// Primero quienes te buscan, después quienes tienen la pantalla abierta; como mucho CrewFinderBackgroundMaxPeers.
	sort.SliceStable(state.Peers, func(i, j int) bool {
		a, b := state.Peers[i], state.Peers[j]
		if a.SearchingYou != b.SearchingYou {
			return a.SearchingYou
		}
		return a.Live && !b.Live
	})
	if len(state.Peers) > domain.CrewFinderBackgroundMaxPeers {
		state.Peers = state.Peers[:domain.CrewFinderBackgroundMaxPeers]
	}
	state.NextPollMs = domain.CrewFinderBackgroundPoll.Milliseconds()
	for _, peer := range state.Peers {
		if peer.SearchingYou {
			state.NextPollMs = domain.CrewFinderBackgroundFastPoll.Milliseconds()
			break
		}
	}
	if req.Nearby {
		nearby, err := s.backgroundNearby(ctx, userID)
		if err != nil {
			return nil, err
		}
		state.Nearby = nearby
	}
	return state, nil
}

// backgroundNearby: tus claves del Bluetooth directo y las de quienes te pueden buscar (nil sin secreto).
func (s *crewFinderService) backgroundNearby(ctx context.Context, userID string) (*domain.CrewFinderBackgroundNearby, error) {
	now := s.now()
	keys := domain.CrewFinderNearbyKeys(s.nearbySecret, userID, now)
	if keys == nil {
		return nil, nil
	}
	ids, err := s.repo.NearbyPeers(ctx, userID, domain.CrewFinderNearbyMaxPeers)
	if err != nil {
		return nil, fmt.Errorf("crew finder nearby peers: %w", err)
	}
	nearby := &domain.CrewFinderBackgroundNearby{Keys: keys, Peers: make([]domain.CrewFinderNearbyPeerKeys, 0, len(ids))}
	for _, id := range ids {
		nearby.Peers = append(nearby.Peers, domain.CrewFinderNearbyPeerKeys{UserID: id, Keys: domain.CrewFinderNearbyKeys(s.nearbySecret, id, now)})
	}
	return nearby, nil
}
