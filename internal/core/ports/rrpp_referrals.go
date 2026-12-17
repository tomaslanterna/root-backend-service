package ports

import (
	"context"
	"time"

	"root-backend-service/internal/core/domain"
)

// RRPPReferralRepository persiste los links de RRPP (rrpp_event_referrals, rrpp_signup_referrals) y arma el panel.
type RRPPReferralRepository interface {
	// ViewerRole devuelve el rol de una cuenta activa; "" si no existe o está borrada.
	ViewerRole(ctx context.Context, userID string) (string, error)
	// FindRRPPByAlias busca por alias (sin distinguir mayúsculas) una cuenta activa con rol RRPP o ADMIN; "" si no hay.
	FindRRPPByAlias(ctx context.Context, alias string) (string, error)
	// RecordEventReferral guarda que rrppID trajo el "voy" de userID al evento (id o slug), solo si hoy tiene "voy" y
	// el evento no es de prueba. No pisa una atribución anterior. true si guardó algo.
	RecordEventReferral(ctx context.Context, eventIdentifier, userID, rrppID string) (bool, error)
	// RecordSignupReferral guarda que rrppID trajo la cuenta userID si se creó después de createdAfter y no tenía RRPP.
	// eventIdentifier es opcional (el evento por el que entró). true si guardó algo.
	RecordSignupReferral(ctx context.Context, userID, rrppID, eventIdentifier string, createdAfter time.Time) (bool, error)
	// Panel: los eventos donde el RRPP trajo gente o es RRPP oficial (event_rrpps), del más nuevo al más viejo.
	Panel(ctx context.Context, rrppID string, limit int) (*domain.RRPPPanel, error)
	// EventRanking: los RRPP de un evento (id o slug) con sus números. domain.ErrEventNotFound si no existe.
	EventRanking(ctx context.Context, eventIdentifier string) (*domain.RRPPRanking, error)
}

// RRPPReferralService valida permisos y le cuenta a cada RRPP lo que trajo.
type RRPPReferralService interface {
	Claim(ctx context.Context, userID string, claim domain.RRPPReferralClaim) (domain.RRPPReferralResult, error)
	Panel(ctx context.Context, userID string) (*domain.RRPPPanel, error)
	EventRanking(ctx context.Context, userID, eventIdentifier string) (*domain.RRPPRanking, error)
}
