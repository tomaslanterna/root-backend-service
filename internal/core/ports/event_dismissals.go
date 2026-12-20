package ports

import (
	"context"

	"root-backend-service/internal/core/domain"
)

// EventDismissalRepository guarda los "No me interesa" (migración 00018).
type EventDismissalRepository interface {
	// Dismiss guarda el descarte (si ya estaba, actualiza origen y fecha). domain.ErrDismissEventNotFound si el evento no existe.
	Dismiss(ctx context.Context, userID, eventID, source string) error
	// Undo borra el descarte ("Deshacer"). Sin descarte no es error.
	Undo(ctx context.Context, userID, eventID string) error
	// ListUpcoming: ids de los eventos descartados que todavía no terminaron, del más reciente al más viejo.
	ListUpcoming(ctx context.Context, userID string, limit int) ([]string, error)
	// Signals: descartes recientes (domain.EventDismissalSignalWindow) con sus géneros, para ordenar destacados.
	Signals(ctx context.Context, userID string) (domain.DismissalSignals, error)
}
