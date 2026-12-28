package services

import (
	"context"
	"log"
	"net/url"
	"strings"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

type ticketClickService struct{ repo ports.TicketClickRepository }

func NewTicketClickService(repo ports.TicketClickRepository) ports.TicketClickService {
	return &ticketClickService{repo: repo}
}

// Click elige el link (el propio del RRPP si es oficial del evento y cargó uno; si no, el general) y suma el clic. Un
// problema con el RRPP o al guardar no frena la compra: se registra en el log y se devuelve el link igual.
func (s *ticketClickService) Click(ctx context.Context, eventIdentifier string, click domain.TicketClick) (domain.TicketTarget, error) {
	rrppID := ""
	if alias := NormalizeRRPPAlias(click.RRPP); alias != "" {
		id, err := s.repo.FindRRPP(ctx, alias)
		if err != nil {
			log.Printf("ticket clicks: finding rrpp: %v", err)
		}
		rrppID = id
	}
	eventID, eventURL, rrppURL, err := s.repo.TicketURLs(ctx, eventIdentifier, rrppID)
	if err != nil {
		return domain.TicketTarget{}, err
	}
	target := webURL(eventURL)
	if own := webURL(rrppURL); own != "" && (!click.EventLink || target == "") {
		target = own
	}
	if target == "" {
		return domain.TicketTarget{}, domain.ErrNoTicketURL
	}
	if err := s.repo.Record(ctx, eventID, rrppID); err != nil {
		log.Printf("ticket clicks: event %s: %v", eventID, err)
	}
	return domain.TicketTarget{URL: target}, nil
}

// webURL deja pasar solo http(s) con dominio: a cualquier otra cosa no se redirige.
func webURL(raw string) string {
	raw = strings.TrimSpace(raw)
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return ""
	}
	return raw
}
