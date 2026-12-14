package ports

import (
	"context"
	"time"

	"root-backend-service/internal/core/domain"
)

// EventVisibilityChecker dice si alguien puede ver un evento por id. Los eventos de prueba (events.test_only) solo los
// ven los testers; el resto, todos. userID vacío = sin sesión. Un evento que no existe cuenta como visible: el handler
// de cada ruta responde su propio 404.
type EventVisibilityChecker interface {
	EventVisibleTo(ctx context.Context, eventID, userID string) (bool, error)
}

// TestEventRepository guarda los eventos de prueba ocultos y quiénes son testers (event_testers).
type TestEventRepository interface {
	EventVisibilityChecker
	IsEventTester(ctx context.Context, userID string) (bool, error)
	// ListTestEvents: eventos de prueba en curso, futuros o terminados después de endedAfter (hora local de
	// Montevideo en forma UTC, como events.date), del más nuevo al más viejo, máx. domain.TestEventListLimit.
	// Trae el "voy" de userID.
	ListTestEvents(ctx context.Context, userID string, endedAfter time.Time) ([]domain.Event, error)
	// CreateTestEvent crea el evento (test_only, Uruguay, sin flyer) y marca "voy" de creatorID en la misma transacción.
	CreateTestEvent(ctx context.Context, creatorID string, event domain.NewTestEvent) (*domain.Event, error)
	// DeleteTestEvent borra el evento y lo que cuelga de él. domain.ErrEventNotFound si no existe o no es de prueba.
	DeleteTestEvent(ctx context.Context, eventID string) error
}

// TestEventService: casos de uso de GET/POST/DELETE /v1/test-events. Todos devuelven domain.ErrNotEventTester si
// userID no es tester y *domain.ValidationError si el pedido es inválido.
type TestEventService interface {
	RequireTester(ctx context.Context, userID string) error
	List(ctx context.Context, userID string) ([]domain.Event, error)
	Create(ctx context.Context, userID string, req CreateTestEventRequest) (*domain.Event, error)
	Delete(ctx context.Context, userID, eventID string) error
}

// CreateTestEventRequest es el body de POST /v1/test-events. startsAt/endsAt son hora local de Montevideo sin zona
// ("2026-12-14T21:00", también con segundos). Los punteros distinguen "no vino" de cero.
type CreateTestEventRequest struct {
	Title                string   `json:"title"`
	StartsAt             string   `json:"startsAt"`
	EndsAt               string   `json:"endsAt"`
	Latitude             *float64 `json:"latitude"`
	Longitude            *float64 `json:"longitude"`
	GeofenceRadiusMeters *int     `json:"geofenceRadiusMeters"`
	Location             *string  `json:"location"`
}
