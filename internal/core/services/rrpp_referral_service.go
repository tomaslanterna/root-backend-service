package services

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// rrppStatsTTL: el panel y el ranking se recalculan como mucho una vez por minuto por RRPP o evento. Con una sola EC2
// y miles de teléfonos en una fiesta, abrir el panel no puede costar una consulta agrupada cada vez.
const rrppStatsTTL = time.Minute

const rrppPanelEventLimit = 60

var rrppAliasPattern = regexp.MustCompile(`^[a-z0-9._-]{1,40}$`)

// NormalizeRRPPAlias saca el @ y los espacios y pasa a minúsculas; "" si no es un alias válido.
func NormalizeRRPPAlias(alias string) string {
	alias = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(alias), "@"))
	if !rrppAliasPattern.MatchString(alias) {
		return ""
	}
	return alias
}

type rrppStatsEntry[T any] struct {
	value   T
	expires time.Time
}

type rrppStatsCache[T any] struct {
	mu      sync.Mutex
	entries map[string]rrppStatsEntry[T]
}

func (c *rrppStatsCache[T]) get(key string, now time.Time) (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || now.After(entry.expires) {
		var zero T
		return zero, false
	}
	return entry.value, true
}

func (c *rrppStatsCache[T]) put(key string, value T, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= 2000 {
		c.entries = map[string]rrppStatsEntry[T]{}
	}
	c.entries[key] = rrppStatsEntry[T]{value: value, expires: now.Add(rrppStatsTTL)}
}

type rrppReferralService struct {
	repo    ports.RRPPReferralRepository
	now     func() time.Time
	panels  *rrppStatsCache[*domain.RRPPPanel]
	ranking *rrppStatsCache[*domain.RRPPRanking]
}

func NewRRPPReferralService(repo ports.RRPPReferralRepository) ports.RRPPReferralService {
	return &rrppReferralService{
		repo:    repo,
		now:     time.Now,
		panels:  &rrppStatsCache[*domain.RRPPPanel]{entries: map[string]rrppStatsEntry[*domain.RRPPPanel]{}},
		ranking: &rrppStatsCache[*domain.RRPPRanking]{entries: map[string]rrppStatsEntry[*domain.RRPPRanking]{}},
	}
}

// Claim le cuenta al RRPP del link el "voy" (si vino eventId) y la cuenta nueva (si se creó hace menos de
// RRPPReferralSignupWindow). Un alias que no es de un RRPP, o el propio, no cuenta y no es un error: la app lo manda
// sin saber nada de roles.
func (s *rrppReferralService) Claim(ctx context.Context, userID string, claim domain.RRPPReferralClaim) (domain.RRPPReferralResult, error) {
	var result domain.RRPPReferralResult
	alias := NormalizeRRPPAlias(claim.Alias)
	if alias == "" {
		return result, &domain.ValidationError{Message: "rp inválido"}
	}
	rrppID, err := s.repo.FindRRPPByAlias(ctx, alias)
	if err != nil || rrppID == "" || rrppID == userID {
		return result, err
	}
	eventID := strings.TrimSpace(claim.EventID)
	if eventID != "" {
		if result.Event, err = s.repo.RecordEventReferral(ctx, eventID, userID, rrppID); err != nil {
			return result, err
		}
	}
	result.Signup, err = s.repo.RecordSignupReferral(ctx, userID, rrppID, eventID, s.now().Add(-domain.RRPPReferralSignupWindow))
	return result, err
}

func (s *rrppReferralService) Panel(ctx context.Context, userID string) (*domain.RRPPPanel, error) {
	role, err := s.repo.ViewerRole(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !domain.IsRRPPOrAdmin(role) {
		return nil, domain.ErrRRPPPanelForbidden
	}
	now := s.now()
	if panel, ok := s.panels.get(userID, now); ok {
		return panel, nil
	}
	panel, err := s.repo.Panel(ctx, userID, rrppPanelEventLimit)
	if err != nil {
		return nil, err
	}
	s.panels.put(userID, panel, now)
	return panel, nil
}

// EventRanking lo ven ADMIN y los RRPP que figuran en él (trajeron gente al evento o son RRPP oficiales).
func (s *rrppReferralService) EventRanking(ctx context.Context, userID, eventIdentifier string) (*domain.RRPPRanking, error) {
	role, err := s.repo.ViewerRole(ctx, userID)
	if err != nil {
		return nil, err
	}
	if !domain.IsRRPPOrAdmin(role) {
		return nil, domain.ErrRRPPRankingForbidden
	}
	key := strings.ToLower(strings.TrimSpace(eventIdentifier))
	now := s.now()
	ranking, ok := s.ranking.get(key, now)
	if !ok {
		if ranking, err = s.repo.EventRanking(ctx, eventIdentifier); err != nil {
			return nil, err
		}
		s.ranking.put(key, ranking, now)
	}
	if strings.EqualFold(strings.TrimSpace(role), "ADMIN") {
		return ranking, nil
	}
	for _, entry := range ranking.RRPPs {
		if entry.UserID == userID {
			return ranking, nil
		}
	}
	return nil, domain.ErrRRPPRankingForbidden
}
