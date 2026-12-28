package domain

import (
	"errors"
	"time"
)

var ErrContentPolicyViolation = errors.New("este mensaje infringe nuestras políticas de violencia")

type TicketTier struct {
	Name string `json:"name"`
	// Price es nil en los lotes que se muestran sin precio (por ejemplo, los canjes de bancos).
	Price        *float64 `json:"price"`
	Currency     string   `json:"currency"`
	SoldOut      bool     `json:"soldOut"`
	FewRemaining bool     `json:"fewRemaining"`
}

type Event struct {
	ID                   string        `json:"id"`
	Title                string        `json:"title"`
	ProducerID           *string       `json:"producerId,omitempty"`
	Date                 time.Time     `json:"date"`
	EndDate              *time.Time    `json:"endDate,omitempty"`
	Location             string        `json:"location"`
	Department           *string       `json:"department,omitempty"`
	Country              *string       `json:"country,omitempty"`
	Latitude             *float64      `json:"latitude,omitempty"`
	Longitude            *float64      `json:"longitude,omitempty"`
	GeofenceRadiusMeters *int          `json:"geofenceRadiusMeters,omitempty"`
	CinematicBannerURL   string        `json:"cinematicBannerUrl"`
	Description          string        `json:"description"`
	Lineup               []string      `json:"lineup"`
	Artists              []EventArtist `json:"artists,omitempty"`
	Genre                *string       `json:"genre,omitempty"`
	Price                *float64      `json:"price,omitempty"`
	IsFree               bool          `json:"isFree"`
	IsFeatured           bool          `json:"isFeatured"`
	// SponsoredPosition: lugar fijo (1 = primero) del evento patrocinado en Destacados. nil = no es patrocinado.
	// Ver ArrangeFeatured (event_sponsored.go).
	SponsoredPosition *int         `json:"sponsoredPosition,omitempty"`
	GoingCount        int          `json:"goingCount"`
	NotGoingCount     int          `json:"notGoingCount"`
	UserRSVP          *string      `json:"userRsvp,omitempty"` // 'going' | 'not_going' | null
	TicketTiers       []TicketTier `json:"ticketTiers,omitempty"`
	TicketSource      *string      `json:"ticketSource,omitempty"`
	TicketURL         *string      `json:"ticketUrl,omitempty"`
	TicketInfoFetched *time.Time   `json:"ticketInfoFetchedAt,omitempty"`
	CreatedAt         time.Time    `json:"createdAt"`
	// Slug para la URL (/events/danzeria-presenta-greggio). Lo arma la base al crear el evento y no cambia.
	Slug string `json:"slug,omitempty"`
	// Afters solo viene en el detalle (GET /v1/events/:id), cargado en la misma consulta del evento.
	Afters *AftersEventSummary `json:"afters,omitempty"`
	// TestOnly: evento de prueba oculto (ver test_event.go). Solo lo ven los testers.
	TestOnly bool `json:"testOnly,omitempty"`
}

type Attendee struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Username      string  `json:"username"`
	AvatarURL     *string `json:"avatarUrl"`
	IsKycVerified bool    `json:"isKycVerified"`
}

type EventComment struct {
	ID             string  `json:"id"`
	TargetID       string  `json:"targetId"`
	AuthorID       string  `json:"authorId"`
	AuthorName     string  `json:"authorName"`
	AuthorUsername string  `json:"authorUsername"`
	AuthorAvatar   *string `json:"authorAvatar"`
	// IsVerified: el autor tiene la identidad verificada (KYC). La web muestra el tick al lado del nombre.
	IsVerified bool      `json:"isVerified"`
	Content    string    `json:"content"`
	Timestamp  time.Time `json:"timestamp"`
}

type EventFilter struct {
	Genre string
	// Location busca el texto suelto dentro del lugar, la zona o el país.
	Location string
	// Country es un país ya normalizado (ver ParseEventCountry). Vacío = todos.
	Country string
	// Zone es una zona exacta de events.department, tal cual la devuelve GET /v1/events/filters. Vacío = todas.
	Zone         string
	MinPrice     *float64
	MaxPrice     *float64
	IsFree       *bool
	StartDate    *time.Time
	EndDate      *time.Time
	FeaturedOnly *bool
	// SponsoredOnly: solo los patrocinados (events.sponsored_position). Lo usa GetFeaturedEvents, no la API.
	SponsoredOnly bool
	Query         string
	Limit         int
	Offset        int
}

// StartsAt es el momento en que empieza el evento. events.date guarda la hora de Montevideo escrita como UTC, así que
// Date no se compara con time.Now(): da tres horas antes.
func (e *Event) StartsAt() time.Time {
	d := e.Date
	return time.Date(d.Year(), d.Month(), d.Day(), d.Hour(), d.Minute(), d.Second(), d.Nanosecond(), montevideo)
}

// EndsAt es el momento en que termina: end_date o el inicio + EventDefaultDuration. end_date tiene la misma convención
// que date (la hora de Montevideo escrita como UTC), así que tampoco se compara con time.Now().
func (e *Event) EndsAt() time.Time {
	start := e.StartsAt()
	if e.EndDate != nil {
		d := e.EndDate.UTC()
		end := time.Date(d.Year(), d.Month(), d.Day(), d.Hour(), d.Minute(), d.Second(), d.Nanosecond(), montevideo)
		if end.After(start) {
			return end
		}
	}
	return start.Add(EventDefaultDuration)
}
