package services

import (
	"context"
	"strings"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type eventRRPPService struct{ repo ports.EventRRPPRepository }

func NewEventRRPPService(repo ports.EventRRPPRepository) ports.EventRRPPService {
	return &eventRRPPService{repo: repo}
}

func (s *eventRRPPService) ListForEvent(ctx context.Context, eventID string) ([]domain.EventRRPP, error) {
	if err := validID(eventID); err != nil {
		return nil, err
	}
	rrpps, err := s.repo.ListForEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}
	if rrpps == nil {
		rrpps = []domain.EventRRPP{}
	}
	return rrpps, nil
}

func (s *eventRRPPService) Assign(ctx context.Context, eventID, userID string, position int) error {
	if err := validID(eventID, userID); err != nil {
		return err
	}
	if position < 0 || position > domain.EventRRPPMaxPosition {
		return domain.ErrInvalidRRPPPosition
	}
	return s.repo.Assign(ctx, eventID, userID, position)
}

func (s *eventRRPPService) Remove(ctx context.Context, eventID, userID string) (bool, error) {
	if err := validID(eventID, userID); err != nil {
		return false, err
	}
	return s.repo.Remove(ctx, eventID, userID)
}

// MyTicketLinks devuelve los eventos próximos o en curso donde la persona es RRPP oficial. A quien no tiene el rol
// RRPP le devuelve la lista vacía (no un error): en el detalle del evento tampoco figura.
func (s *eventRRPPService) MyTicketLinks(ctx context.Context, viewerID string) (*domain.RRPPTicketLinks, error) {
	if err := validID(viewerID); err != nil {
		return nil, err
	}
	links := &domain.RRPPTicketLinks{Events: []domain.RRPPAssignedEvent{}}
	role, err := s.repo.ViewerRole(ctx, viewerID)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(strings.TrimSpace(role), domain.RoleRRPP) {
		return links, nil
	}
	events, err := s.repo.ListAssignedEvents(ctx, viewerID, domain.RRPPAssignedEventLimit)
	if err != nil {
		return nil, err
	}
	if events != nil {
		links.Events = events
	}
	return links, nil
}

func (s *eventRRPPService) AllTicketLinks(ctx context.Context, viewerID string) (*domain.RRPPAllTicketLinks, error) {
	if err := validID(viewerID); err != nil {
		return nil, err
	}
	role, err := s.repo.ViewerRole(ctx, viewerID)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(strings.TrimSpace(role), "ADMIN") {
		return nil, domain.ErrRRPPTicketLinkForbidden
	}
	events, err := s.repo.ListAllTicketLinks(ctx, domain.RRPPAssignedEventLimit)
	if err != nil {
		return nil, err
	}
	if events == nil {
		events = []domain.RRPPEventTicketLinks{}
	}
	return &domain.RRPPAllTicketLinks{Events: events}, nil
}

func (s *eventRRPPService) SetTicketURL(ctx context.Context, viewerID, eventID, rrppID, rawURL string) (*domain.RRPPTicketLink, error) {
	if err := s.checkTicketLinkAccess(ctx, viewerID, eventID, rrppID); err != nil {
		return nil, err
	}
	normalized, err := domain.NormalizeRRPPTicketURL(rawURL)
	if err != nil {
		return nil, err
	}
	if err := s.repo.SetTicketURL(ctx, eventID, rrppID, &normalized); err != nil {
		return nil, err
	}
	return &domain.RRPPTicketLink{EventID: eventID, UserID: rrppID, TicketURL: normalized}, nil
}

func (s *eventRRPPService) ClearTicketURL(ctx context.Context, viewerID, eventID, rrppID string) error {
	if err := s.checkTicketLinkAccess(ctx, viewerID, eventID, rrppID); err != nil {
		return err
	}
	return s.repo.SetTicketURL(ctx, eventID, rrppID, nil)
}

// checkTicketLinkAccess: el link de un RRPP lo cambia él mismo (mientras tenga el rol RRPP) o un ADMIN. El rol se lee
// de la base en cada pedido, no del token.
func (s *eventRRPPService) checkTicketLinkAccess(ctx context.Context, viewerID, eventID, rrppID string) error {
	if err := validID(viewerID, eventID, rrppID); err != nil {
		return err
	}
	role, err := s.repo.ViewerRole(ctx, viewerID)
	if err != nil {
		return err
	}
	role = strings.TrimSpace(role)
	if strings.EqualFold(role, "ADMIN") || (viewerID == rrppID && strings.EqualFold(role, domain.RoleRRPP)) {
		return nil
	}
	return domain.ErrRRPPTicketLinkForbidden
}
