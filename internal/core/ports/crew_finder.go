package ports

import (
	"context"
	"time"

	"root-backend-service/internal/core/domain"
)

// CrewFinderRepository guarda la ubicación compartida y los tokens UWB de "Buscar a la crew".
// Ver domain/crew_finder.go.
type CrewFinderRepository interface {
	// FinderMembers: integrantes de la crew menos viewerID y menos quienes tienen un bloqueo con él, con su última
	// ubicación (si se actualizó después de locatedAfter) y el token UWB que generaron para viewerID (si se
	// renovó después de tokenAfter). viewerSharing dice si viewerID tiene la ubicación compartida en esa crew.
	// domain.ErrCrewFinderNotMember si viewerID no es parte de la crew.
	FinderMembers(ctx context.Context, crewID, viewerID string, locatedAfter, tokenAfter time.Time) (members []domain.CrewFinderMember, viewerSharing bool, err error)
	// ShareFinder empieza o renueva lo que comparte userID: la lectura (si fix != nil) y los tokens UWB para
	// integrantes de la crew (los que no lo son se ignoran). Borra lo vencido de la crew.
	// domain.ErrCrewFinderNotMember si userID no es parte de la crew.
	ShareFinder(ctx context.Context, crewID, userID string, fix *domain.CrewFinderFix, tokens []domain.CrewFinderToken) error
	// StopFinder deja de compartir: borra la ubicación de userID en la crew y sus tokens.
	StopFinder(ctx context.Context, crewID, userID string) error
	// PingTarget devuelve el nombre de actorID si actorID y targetID son de la crew y no hay bloqueo entre ellos.
	// domain.ErrCrewFinderNotMember si actorID no es parte; domain.ErrCrewFinderPeer si targetID no está disponible.
	PingTarget(ctx context.Context, crewID, actorID, targetID string) (actorName string, err error)
}

// CrewFinderService: casos de uso de /v1/crews/{id}/finder.
type CrewFinderService interface {
	State(ctx context.Context, crewID, userID string) (*domain.CrewFinderState, error)
	// Share guarda lo que manda la pantalla abierta y devuelve el estado (una sola request cada ~4 s).
	Share(ctx context.Context, crewID, userID string, req CrewFinderShareRequest) (*domain.CrewFinderState, error)
	Stop(ctx context.Context, crewID, userID string) error
	// Ping avisa a targetID (push) que userID lo está buscando, como mucho uno por domain.CrewFinderPingWindow.
	Ping(ctx context.Context, crewID, userID, targetID string) error
}

// CrewFinderShareRequest es el body de PUT /v1/crews/{id}/finder. Sin lat/lng/accuracy solo renueva los tokens
// (por ejemplo, adentro de un lugar sin señal de GPS).
type CrewFinderShareRequest struct {
	Latitude   *float64             `json:"lat"`
	Longitude  *float64             `json:"lng"`
	Accuracy   *float64             `json:"accuracy"`
	ObservedAt *time.Time           `json:"observedAt"`
	UWB        []CrewFinderUWBOffer `json:"uwb"`
}

// CrewFinderUWBOffer: el token que la app generó para hablar con UserID.
type CrewFinderUWBOffer struct {
	UserID string `json:"userId"`
	Token  string `json:"token"`
}
