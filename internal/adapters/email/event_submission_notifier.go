package email

import (
	"context"
	"html"
	"strings"
	"time"

	"root-backend-service/internal/core/domain"
)

// submissionsPanelPath es la pantalla de la web donde un ADMIN publica o rechaza los envíos.
const submissionsPanelPath = "/settings/event-submissions"

var submitterRoleLabels = map[string]string{
	domain.SubmitterOrganizer: "Organiza el evento",
	domain.SubmitterRRPP:      "RRPP",
	domain.SubmitterFan:       "Lo vio y quiere que esté",
}

// montevideo es la hora en la que se leen los eventos (Argentina tiene la misma).
var montevideo = func() *time.Location {
	if location, err := time.LoadLocation("America/Montevideo"); err == nil {
		return location
	}
	return time.FixedZone("UYT", -3*60*60)
}()

// SetPanelURL recibe FRONTEND_URL: con él, el aviso de un evento enviado lleva el link a la pantalla de revisión.
func (n *ReportNotifier) SetPanelURL(frontendURL string) {
	if base := strings.TrimRight(strings.TrimSpace(frontendURL), "/"); base != "" {
		n.submissionsURL = base + submissionsPanelPath
	}
}

// SendEventSubmissionNotification avisa al equipo que alguien mandó un evento desde "Publicar evento".
func (n *ReportNotifier) SendEventSubmissionNotification(ctx context.Context, s domain.AdminEventSubmission) error {
	optional := func(value *string) string {
		if value == nil || *value == "" {
			return "-"
		}
		return *value
	}
	role := submitterRoleLabels[s.SubmitterRole]
	if role == "" {
		role = s.SubmitterRole
	}
	lines := [][2]string{
		{"Evento", s.Name},
		{"Fecha", s.StartsAt.In(montevideo).Format("02/01/2006 15:04")},
		{"Lugar", s.VenueName + ", " + s.VenueAddress},
		{"País", optional(s.Country)},
		{"Entradas", optional(s.TicketURL)},
		{"Line-up", optional(s.Lineup)},
		{"Lo mandó", s.Submitter.Name + " (@" + s.Submitter.Username + ")"},
		{"Rol", role},
		{"Contacto", s.Contact},
	}
	const intro = "Alguien mandó un evento para publicar en root. Prometimos revisarlo en 24 a 48 h."
	const where = "Publicalo o rechazalo en Configuración → Eventos enviados (solo ADMIN)."
	var text, markup strings.Builder
	text.WriteString(intro + "\n\n")
	markup.WriteString("<h1>Evento nuevo para revisar</h1><p>" + intro + "</p><table>")
	for _, line := range lines {
		text.WriteString(line[0] + ": " + line[1] + "\n")
		markup.WriteString("<tr><th align=\"left\">" + html.EscapeString(line[0]) + "</th><td>" + html.EscapeString(line[1]) + "</td></tr>")
	}
	text.WriteString("\n" + where + "\n")
	markup.WriteString("</table><p>" + where + "</p>")
	if n.submissionsURL != "" {
		text.WriteString(n.submissionsURL + "\n")
		markup.WriteString(`<p><a href="` + html.EscapeString(n.submissionsURL) + `">Revisar evento</a></p>`)
	}
	// El nombre lo escribe la persona: sin saltos de línea en el asunto.
	subject := "Evento para revisar: " + strings.Join(strings.Fields(s.Name), " ")
	return n.sender.send(ctx, n.recipient, subject, text.String(), markup.String(), "event-submission-"+s.ID)
}
