package ports

import (
	"context"

	"root-backend-service/internal/core/domain"
)

// EventRRPPRepository persiste la relación evento ↔ RRPP oficial (tabla event_rrpps).
type EventRRPPRepository interface {
	// ListForEvent devuelve los RRPPs del evento ordenados por position y nombre; nunca nil.
	ListForEvent(ctx context.Context, eventID string) ([]domain.EventRRPP, error)
	// Assign crea o actualiza la asignación. Devuelve domain.ErrEventNotFound, domain.ErrUserNotFound o
	// domain.ErrNotRRPP si el evento no existe, el usuario no existe o no tiene rol RRPP.
	Assign(ctx context.Context, eventID, userID string, position int) error
	// Remove quita la asignación; false si no existía.
	Remove(ctx context.Context, eventID, userID string) (bool, error)
	// ViewerRole devuelve el rol de una cuenta activa; "" si no existe o está borrada.
	ViewerRole(ctx context.Context, userID string) (string, error)
	// ListAssignedEvents: los eventos próximos o en curso (no de prueba) donde userID es RRPP oficial, del más cercano
	// al más lejano, con su link de entradas; nunca nil.
	ListAssignedEvents(ctx context.Context, userID string, limit int) ([]domain.RRPPAssignedEvent, error)
	// ListAllTicketLinks: los eventos próximos o en curso (no de prueba) con al menos un RRPP oficial con rol RRPP, del
	// más cercano al más lejano, cada uno con sus RRPP (por posición y nombre) y el link de cada uno; nunca nil.
	ListAllTicketLinks(ctx context.Context, limit int) ([]domain.RRPPEventTicketLinks, error)
	// SetTicketURL guarda (o borra, con nil) el link de entradas del RRPP en el evento. domain.ErrRRPPNotAssigned si
	// no hay asignación.
	SetTicketURL(ctx context.Context, eventID, userID string, ticketURL *string) error
}

// EventRRPPService valida la entrada y delega en el repositorio. La asignación no se expone por HTTP:
// solo la usa el comando administrativo cmd/event_rrpps. El link de entradas de cada RRPP sí (Ajustes de la app).
type EventRRPPService interface {
	ListForEvent(ctx context.Context, eventID string) ([]domain.EventRRPP, error)
	Assign(ctx context.Context, eventID, userID string, position int) error
	Remove(ctx context.Context, eventID, userID string) (bool, error)
	// MyTicketLinks: los eventos próximos o en curso donde viewerID es RRPP oficial (vacío si no es RRPP).
	MyTicketLinks(ctx context.Context, viewerID string) (*domain.RRPPTicketLinks, error)
	// AllTicketLinks: los links de todos los RRPP oficiales en los eventos próximos o en curso. Solo ADMIN; si no,
	// domain.ErrRRPPTicketLinkForbidden.
	AllTicketLinks(ctx context.Context, viewerID string) (*domain.RRPPAllTicketLinks, error)
	// SetTicketURL valida y guarda el link de rrppID en el evento. Lo puede cambiar el propio RRPP (con rol RRPP) o un
	// ADMIN; si no, domain.ErrRRPPTicketLinkForbidden. domain.ErrRRPPNotAssigned si no es RRPP oficial del evento.
	SetTicketURL(ctx context.Context, viewerID, eventID, rrppID, rawURL string) (*domain.RRPPTicketLink, error)
	// ClearTicketURL borra el link (vuelve a usarse el del evento). Mismos permisos que SetTicketURL.
	ClearTicketURL(ctx context.Context, viewerID, eventID, rrppID string) error
}
