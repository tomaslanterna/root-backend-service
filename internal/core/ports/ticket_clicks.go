package ports

import (
	"context"

	"root-backend-service/internal/core/domain"
)

// TicketClickRepository guarda los clics al link de entradas (event_ticket_clicks, migración 00023).
type TicketClickRepository interface {
	// FindRRPP busca por alias o por id una cuenta activa con rol RRPP o ADMIN; "" si no hay.
	FindRRPP(ctx context.Context, aliasOrID string) (string, error)
	// TicketURLs devuelve el id del evento (se busca por id o slug), su link general y el propio de rrppID si es RRPP
	// oficial y cargó uno. domain.ErrEventNotFound si no existe o es de prueba.
	TicketURLs(ctx context.Context, eventIdentifier, rrppID string) (eventID, eventURL, rrppURL string, err error)
	// Record suma un clic. rrppID vacío: sin RRPP.
	Record(ctx context.Context, eventID, rrppID string) error
}

// TicketClickService cuenta el clic y dice a dónde ir.
type TicketClickService interface {
	Click(ctx context.Context, eventIdentifier string, click domain.TicketClick) (domain.TicketTarget, error)
}
