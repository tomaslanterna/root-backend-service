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
	// renovó después de tokenAfter). viewer dice si viewerID comparte ahora y si activó "compartir en las fiestas".
	// domain.ErrCrewFinderNotMember si viewerID no es parte de la crew.
	FinderMembers(ctx context.Context, crewID, viewerID string, locatedAfter, tokenAfter time.Time) (members []domain.CrewFinderMember, viewer domain.CrewFinderViewer, err error)
	// SetAutoShare activa o desactiva "compartir en las fiestas" de userID en la crew. Desactivarlo también borra la
	// ubicación que tenía compartida ahí. domain.ErrCrewFinderNotMember si userID no es parte de la crew.
	SetAutoShare(ctx context.Context, crewID, userID string, enabled bool) error
	// AutoShareFix guarda la lectura en cada crew donde userID activó "compartir en las fiestas", solo si tiene una
	// fiesta con "voy" entre lead antes del inicio y tail después del fin. Devuelve en cuántas crews la guardó.
	AutoShareFix(ctx context.Context, userID string, fix domain.CrewFinderFix, lead, tail time.Duration) (int, error)
	// GlobalAutoShare: si userID activó "que mi crew me encuentre en las fiestas" para todas sus crews.
	GlobalAutoShare(ctx context.Context, userID string) (bool, error)
	// SetGlobalAutoShare lo activa para todas las crews de userID (también las que se sumen después) o lo apaga en
	// todas: apagarlo borra lo que compartía y las crews activadas una por una.
	SetGlobalAutoShare(ctx context.Context, userID string, enabled bool) error
	// ShareFinder empieza o renueva lo que comparte userID: la lectura (si fix != nil) y los tokens UWB para
	// integrantes de la crew (los que no lo son se ignoran). Borra lo vencido de la crew.
	// domain.ErrCrewFinderNotMember si userID no es parte de la crew.
	ShareFinder(ctx context.Context, crewID, userID string, fix *domain.CrewFinderFix, tokens []domain.CrewFinderToken) error
	// StopFinder deja de compartir: borra la ubicación de userID en la crew y sus tokens.
	StopFinder(ctx context.Context, crewID, userID string) error
	// SetSearching anota a quién está localizando userID en la crew (targetID vacío = a nadie). Un targetID que no es
	// de la crew o es userID se ignora.
	SetSearching(ctx context.Context, crewID, userID, targetID string) error
	// BackgroundShare: la app de userID sigue viva (por ejemplo con el teléfono bloqueado). Si tiene una fiesta con
	// "voy" entre lead antes del inicio y tail después del fin y alguna crew con "compartir en las fiestas", lo anota,
	// guarda sus tokens UWB y la lectura de GPS (si fix != nil, marcada como de segundo plano en esas crews) y devuelve
	// con quién puede armar sesiones. Si no, Active false y no guarda nada.
	BackgroundShare(ctx context.Context, userID string, fix *domain.CrewFinderFix, tokens []domain.CrewFinderToken, lead, tail time.Duration) (*domain.CrewFinderBackgroundState, error)
	// NearbyPeers: quiénes de las crews de userID lo pueden buscar por Bluetooth (como mucho limit, ordenados por id):
	// integrantes de las crews donde userID tiene "compartir en las fiestas" que también lo tienen en esa crew o
	// comparten su ubicación ahora. Nunca con un bloqueo en cualquier sentido.
	NearbyPeers(ctx context.Context, userID string, limit int) ([]string, error)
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
	// SetAutoShare activa o desactiva "compartir en las fiestas" en la crew y devuelve el estado.
	SetAutoShare(ctx context.Context, crewID, userID string, enabled bool) (*domain.CrewFinderState, error)
	// AutoShare: la app lo llama al abrirse (y cada tanto con la app abierta). Guarda la lectura en las crews con
	// "compartir en las fiestas" si hay una fiesta con "voy" en curso. Devuelve en cuántas crews se guardó.
	AutoShare(ctx context.Context, userID string, req CrewFinderShareRequest) (int, error)
	// GlobalAutoShare / SetGlobalAutoShare: "compartir en las fiestas" con un solo sí para todas las crews.
	GlobalAutoShare(ctx context.Context, userID string) (bool, error)
	SetGlobalAutoShare(ctx context.Context, userID string, enabled bool) (bool, error)
	// Background: la app nativa avisa que sigue ahí (también con el teléfono bloqueado) y manda sus tokens UWB.
	Background(ctx context.Context, userID string, req CrewFinderBackgroundRequest) (*domain.CrewFinderBackgroundState, error)
}

// CrewFinderBackgroundRequest es el body de POST /v1/finder/background. lat/lng/accuracy/observedAt son opcionales
// (van juntos, como en CrewFinderShareRequest): la última lectura de GPS de la app con el teléfono bloqueado.
type CrewFinderBackgroundRequest struct {
	Latitude   *float64             `json:"lat"`
	Longitude  *float64             `json:"lng"`
	Accuracy   *float64             `json:"accuracy"`
	ObservedAt *time.Time           `json:"observedAt"`
	UWB        []CrewFinderUWBOffer `json:"uwb"`
	// Nearby: la app quiere las claves del Bluetooth directo (no las tiene o son de hace más de ~10 min).
	Nearby bool `json:"nearby"`
}

// CrewFinderShareRequest es el body de PUT /v1/crews/{id}/finder. Sin lat/lng/accuracy solo renueva los tokens
// (por ejemplo, adentro de un lugar sin señal de GPS).
type CrewFinderShareRequest struct {
	Latitude   *float64             `json:"lat"`
	Longitude  *float64             `json:"lng"`
	Accuracy   *float64             `json:"accuracy"`
	ObservedAt *time.Time           `json:"observedAt"`
	UWB        []CrewFinderUWBOffer `json:"uwb"`
	// Searching: a quién está localizando la pantalla (vacío o null = a nadie). Al buscado le llega "searchingYou".
	Searching *string `json:"searching"`
}

// CrewFinderUWBOffer: el token que la app generó para hablar con UserID.
type CrewFinderUWBOffer struct {
	UserID string `json:"userId"`
	Token  string `json:"token"`
}
