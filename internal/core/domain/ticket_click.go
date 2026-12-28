package domain

import "errors"

// Clics al link de entradas: el botón de entradas de la app sale por https://www.estoesroot.com/r/<evento>, que cuenta
// el clic con POST /v1/events/{id}/ticket-clicks y redirige al link que devuelve. Solo cantidades: nunca se guarda quién
// hizo el clic.

// ErrNoTicketURL: el evento no tiene link de entradas (y el RRPP tampoco cargó el suyo). No se cuenta nada.
var ErrNoTicketURL = errors.New("event has no ticket url")

// TicketClick es lo que manda la web.
type TicketClick struct {
	// RRPP es quien trajo a la persona: su alias (el mismo de ?rp=) o su id. Uno que no es de RRPP se ignora sin error.
	RRPP string `json:"rp,omitempty"`
	// EventLink: ir al link general del evento aunque el RRPP tenga uno propio. Lo manda el botón oficial del evento,
	// que igual le cuenta el clic al RRPP que trajo a la persona.
	EventLink bool `json:"eventLink,omitempty"`
}

// TicketTarget es a dónde redirigir.
type TicketTarget struct {
	URL string `json:"url"`
}
