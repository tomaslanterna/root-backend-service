package domain

import (
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// RoleRRPP es el valor de users.role (comparado sin distinguir mayúsculas) de quien puede ser RRPP oficial.
const RoleRRPP = "RRPP"

// EventRRPPMaxPosition es el máximo que admite la columna event_rrpps.position (SMALLINT).
const EventRRPPMaxPosition = 32767

var (
	ErrNotRRPP             = errors.New("user does not have the RRPP role")
	ErrInvalidRRPPPosition = errors.New("invalid RRPP position")
	// ErrRRPPNotAssigned: la persona no es RRPP oficial de ese evento (o el evento no existe).
	ErrRRPPNotAssigned = errors.New("user is not an official RRPP of the event")
	// ErrRRPPTicketLinkForbidden: el link de un RRPP lo cambia ese RRPP o un ADMIN; el listado de todos, solo un ADMIN.
	ErrRRPPTicketLinkForbidden = errors.New("rrpp ticket link forbidden")
)

// EventRRPP es un RRPP oficial de un evento, tal como lo devuelve GET /v1/events/:id en `rrpps`.
// Solo lleva datos públicos del perfil: nunca email, teléfono ni datos de KYC.
type EventRRPP struct {
	UserID    string  `json:"userId"`
	Name      string  `json:"name"`
	Username  string  `json:"username"`
	AvatarURL *string `json:"avatarUrl"`
	Position  int     `json:"position"`
	// TicketURL es el link de entradas propio del RRPP para este evento; sin él la app usa el ticketUrl del evento.
	TicketURL *string `json:"ticketUrl,omitempty"`
}

// RRPPTicketURLMaxLength es el largo máximo de un link de entradas de RRPP (igual que el CHECK de la migración 00019).
const RRPPTicketURLMaxLength = 2048

// RRPPAssignedEventLimit: como mucho se listan estos eventos próximos o en curso de un RRPP.
const RRPPAssignedEventLimit = 100

// RRPPAssignedEvent es un evento próximo o en curso donde la persona es RRPP oficial, con su link de entradas.
// GET /v1/rrpp/me/ticket-links.
type RRPPAssignedEvent struct {
	EventID  string     `json:"eventId"`
	Title    string     `json:"title"`
	Slug     string     `json:"slug,omitempty"`
	Date     time.Time  `json:"date"`
	EndDate  *time.Time `json:"endDate,omitempty"`
	Location string     `json:"location,omitempty"`
	FlyerURL string     `json:"flyerUrl,omitempty"`
	// EventTicketURL es el link general del evento: el que se usa si el RRPP no cargó el suyo.
	EventTicketURL *string `json:"eventTicketUrl,omitempty"`
	TicketURL      *string `json:"ticketUrl,omitempty"`
}

// RRPPTicketLinks: GET /v1/rrpp/me/ticket-links.
type RRPPTicketLinks struct {
	Events []RRPPAssignedEvent `json:"events"`
}

// RRPPTicketLinkRRPP: un RRPP oficial con su link, en el listado de ADMIN.
type RRPPTicketLinkRRPP struct {
	UserID    string  `json:"userId"`
	Name      string  `json:"name"`
	Username  string  `json:"username"`
	AvatarURL *string `json:"avatarUrl,omitempty"`
	TicketURL *string `json:"ticketUrl,omitempty"`
}

// RRPPEventTicketLinks: un evento próximo o en curso con sus RRPP oficiales y el link de cada uno (listado de ADMIN).
type RRPPEventTicketLinks struct {
	RRPPAssignedEvent
	RRPPs []RRPPTicketLinkRRPP `json:"rrpps"`
}

// RRPPAllTicketLinks: GET /v1/rrpp/ticket-links (solo ADMIN).
type RRPPAllTicketLinks struct {
	Events []RRPPEventTicketLinks `json:"events"`
}

// RRPPTicketLink: lo que devuelve PUT /v1/events/{id}/rrpps/{userId}/ticket-url.
type RRPPTicketLink struct {
	EventID   string `json:"eventId"`
	UserID    string `json:"userId"`
	TicketURL string `json:"ticketUrl"`
}

var rrppTicketHostPattern = regexp.MustCompile(`^[a-z0-9-]+(\.[a-z0-9-]+)+$`)

// NormalizeRRPPTicketURL valida el link de entradas que pega un RRPP y lo devuelve normalizado (esquema y dominio en
// minúsculas). Solo https://, con dominio (al menos un punto), sin usuario ni contraseña, sin espacios ni caracteres
// de control y de hasta RRPPTicketURLMaxLength caracteres. No exige el dominio de la ticketera del evento. La app
// (src/lib/rrppTicketLink.ts) valida lo mismo: si cambia una, cambiar la otra.
func NormalizeRRPPTicketURL(raw string) (string, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", &ValidationError{Message: "Pegá el link de tus entradas"}
	}
	if len(value) > RRPPTicketURLMaxLength {
		return "", &ValidationError{Message: "El link es demasiado largo"}
	}
	for _, r := range value {
		if r <= 0x20 || r == 0x7f || r == 0x85 || r == 0xa0 || r == 0x2028 || r == 0x2029 {
			return "", &ValidationError{Message: "El link no puede tener espacios"}
		}
	}
	if !strings.HasPrefix(strings.ToLower(value), "https://") {
		return "", &ValidationError{Message: "El link tiene que empezar con https://"}
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Opaque != "" {
		return "", &ValidationError{Message: "El link no es válido"}
	}
	if parsed.User != nil {
		return "", &ValidationError{Message: "El link no puede llevar usuario ni contraseña"}
	}
	host := strings.ToLower(parsed.Hostname())
	if !rrppTicketHostPattern.MatchString(host) {
		return "", &ValidationError{Message: "El link no es válido"}
	}
	parsed.Scheme = "https"
	parsed.Host = strings.ToLower(parsed.Host)
	normalized := parsed.String()
	if len(normalized) > RRPPTicketURLMaxLength {
		return "", &ValidationError{Message: "El link es demasiado largo"}
	}
	return normalized, nil
}
