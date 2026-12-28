package domain

import (
	"errors"
	"strings"
	"time"
)

// Links de RRPP: un RRPP (o ADMIN) comparte un evento o su perfil con ?rp=<su alias>. La app guarda quién la trajo
// (7 días, gana el primero) y, cuando la persona marca "voy" o crea la cuenta, se lo cuenta con
// POST /v1/rrpp/referrals. El RRPP ve cantidades en su panel, nunca quién es cada persona.

// RRPPReferralSignupWindow: una cuenta solo se le atribuye a un RRPP si se creó hace menos de esto. Evita que alguien
// con una cuenta vieja "se regale" a un RRPP.
const RRPPReferralSignupWindow = 24 * time.Hour

var (
	// ErrRRPPPanelForbidden: quien pide el panel no es RRPP ni ADMIN.
	ErrRRPPPanelForbidden = errors.New("rrpp panel forbidden")
	// ErrRRPPRankingForbidden: el ranking de un evento lo ven ADMIN y los RRPP que tienen algo que ver con ese evento.
	ErrRRPPRankingForbidden = errors.New("rrpp ranking forbidden")
)

// IsRRPPOrAdmin: los roles que pueden tener link propio y panel.
func IsRRPPOrAdmin(role string) bool {
	switch strings.ToUpper(strings.TrimSpace(role)) {
	case "RRPP", "ADMIN":
		return true
	}
	return false
}

// RRPPReferralClaim es lo que manda la app: el alias del link y, si fue al marcar "voy", el evento (id o slug).
type RRPPReferralClaim struct {
	Alias   string `json:"rp"`
	EventID string `json:"eventId,omitempty"`
}

// RRPPReferralResult dice qué se le contó al RRPP en este pedido (false si ya estaba contado o no correspondía).
type RRPPReferralResult struct {
	Event  bool `json:"event"`
	Signup bool `json:"signup"`
}

// RRPPFunnel son los números de un RRPP en un evento. Referred: todos los que trajo (aunque después hayan sacado el
// "voy"); Going: los que hoy tienen "voy"; Arrived: los que llegaron (geocerca, event_attendance). TicketClicks: clics al link
// de entradas que llegaron por él (event_ticket_clicks, ver ticket_click.go); son clics, no personas.
type RRPPFunnel struct {
	Referred     int `json:"referred"`
	Going        int `json:"going"`
	Arrived      int `json:"arrived"`
	TicketClicks int `json:"ticketClicks"`
}

// RRPPPanelEvent es una fila del panel: un evento donde el RRPP trajo gente o figura como RRPP oficial.
type RRPPPanelEvent struct {
	EventID  string     `json:"eventId"`
	Title    string     `json:"title"`
	Slug     string     `json:"slug,omitempty"`
	Date     time.Time  `json:"date"`
	EndDate  *time.Time `json:"endDate,omitempty"`
	Location string     `json:"location,omitempty"`
	Official bool       `json:"official"`
	RRPPFunnel
}

// RRPPPanel: GET /v1/rrpp/me.
type RRPPPanel struct {
	Username string           `json:"username"`
	Signups  int              `json:"signups"`
	Events   []RRPPPanelEvent `json:"events"`
}

// RRPPRankingEntry: un RRPP en el ranking de un evento.
type RRPPRankingEntry struct {
	UserID    string  `json:"userId"`
	Name      string  `json:"name"`
	Username  string  `json:"username"`
	AvatarURL *string `json:"avatarUrl,omitempty"`
	Official  bool    `json:"official"`
	RRPPFunnel
}

// RRPPRanking: GET /v1/events/{id}/rrpp-ranking.
type RRPPRanking struct {
	EventID string `json:"eventId"`
	Title   string `json:"title"`
	// TicketClicks: todos los clics al link de entradas del evento, con y sin RRPP.
	TicketClicks int                `json:"ticketClicks"`
	RRPPs        []RRPPRankingEntry `json:"rrpps"`
}
