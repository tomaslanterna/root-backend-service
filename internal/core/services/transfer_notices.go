package services

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"root-backend-service/internal/core/domain"
)

// Textos de los avisos de transferencias (B11), todos juntos para revisarlos de una vez. Llevan el nombre del evento
// cuando se conoce y las horas en hora de Uruguay (Argentina tiene la misma). Los tipos (transfer.*) los abre la app
// en /transfers/{transfer_id}.

type transferNotice struct{ Title, Body string }

// noticeEvent arma " para «Fiesta»" (o nada si no hay nombre). Nombres muy largos se cortan.
func noticeEvent(title string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return ""
	}
	if utf8.RuneCountInString(title) > 60 {
		title = strings.TrimSpace(string([]rune(title)[:57])) + "…"
	}
	return " para «" + title + "»"
}

var noticeWeekdays = [...]string{"domingo", "lunes", "martes", "miércoles", "jueves", "viernes", "sábado"}

// noticeDeadline: "las 21:30 del viernes 19/12", en hora de Montevideo.
func noticeDeadline(t time.Time) string {
	local := t.In(montevideoLocation)
	return fmt.Sprintf("las %s del %s %s", local.Format("15:04"), noticeWeekdays[local.Weekday()], local.Format("02/01"))
}

func noticeReserved(event string) transferNotice {
	return transferNotice{"Reservaron tu entrada",
		"Alguien reservó tu entrada" + noticeEvent(event) + " y está por pagarla. Si no paga a tiempo, vuelve a estar a la venta."}
}

// Por qué la entrada vuelve a estar a la venta.
const (
	releaseExpired   = "expired"
	releaseBuyerLeft = "buyer_left"
	releaseCash      = "cash"
)

func noticeReleased(event, why string) transferNotice {
	body := "Venció la reserva de tu entrada" + noticeEvent(event) + " sin que la pagaran."
	switch why {
	case releaseBuyerLeft:
		body = "Quien había reservado tu entrada" + noticeEvent(event) + " decidió no comprarla."
	case releaseCash:
		body = "El pago en efectivo de tu entrada" + noticeEvent(event) + " no se completó."
	}
	return transferNotice{"Tu entrada sigue a la venta", body + " Ya la puede comprar otra persona."}
}

func noticePaidSeller(event string, due time.Time) transferNotice {
	return transferNotice{"Te pagaron tu entrada",
		"Entregá la entrada" + noticeEvent(event) + " desde root antes de " + noticeDeadline(due) +
			". Si no, le devolvemos el pago a quien la compró."}
}

func noticePaidBuyer(event string, due time.Time) transferNotice {
	return transferNotice{"Pago confirmado",
		"Pagaste la entrada" + noticeEvent(event) + ". El vendedor tiene hasta " + noticeDeadline(due) +
			" para mandártela; si no, te devolvemos la plata."}
}

func noticeDeliverReminder(event string, due time.Time) transferNotice {
	return transferNotice{"Entregá tu entrada",
		"Quien compró tu entrada" + noticeEvent(event) + " la está esperando. Tenés hasta " + noticeDeadline(due) +
			"; después le devolvemos el pago."}
}

func noticeTicketSent(event string, withFile bool) transferNotice {
	if withFile {
		return transferNotice{"Te mandaron tu entrada",
			"Ya podés ver tu entrada" + noticeEvent(event) + " en root. Cuando entres al evento, confirmá que salió todo bien."}
	}
	return transferNotice{"Te mandaron tu entrada",
		"El vendedor dice que te transfirió la entrada" + noticeEvent(event) + " en la ticketera. Fijate en tu cuenta y confirmá cuando la tengas."}
}

func noticeCompleted(event string, byBuyer bool) transferNotice {
	if byBuyer {
		return transferNotice{"Venta completada",
			"Quien compró tu entrada" + noticeEvent(event) + " confirmó que salió todo bien. ¡Gracias por vender en root!"}
	}
	return transferNotice{"Venta completada",
		"Pasó el plazo para reclamos de tu entrada" + noticeEvent(event) + " y la venta quedó completada. ¡Gracias por vender en root!"}
}

// Reembolsos, para el comprador y el vendedor según el motivo.
func noticeRefundedBuyer(event, reason string) transferNotice {
	body := "Te devolvimos el pago de la entrada" + noticeEvent(event) + "."
	switch reason {
	case domain.RefundReasonNotDelivered:
		body = "El vendedor no te mandó la entrada" + noticeEvent(event) + " a tiempo. Te devolvimos el pago."
	case domain.RefundReasonDispute:
		body = "Revisamos tu reclamo por la entrada" + noticeEvent(event) + " y te devolvimos el pago."
	case domain.RefundReasonLatePayment:
		body = "La entrada" + noticeEvent(event) + " ya no estaba reservada para vos cuando se aprobó el pago. Te devolvimos la plata."
	case domain.RefundReasonDuplicatePayment:
		body = "Pagaste dos veces la entrada" + noticeEvent(event) + ". Te devolvimos el pago repetido."
	case refundExternal:
		body = "Se devolvió el pago de la entrada" + noticeEvent(event) + " desde Mercado Pago."
	}
	return transferNotice{"Te devolvimos el pago", body}
}

// refundExternal: el reembolso se hizo fuera de root (el vendedor desde Mercado Pago, o Mercado Pago mismo).
const refundExternal = "external"

func noticeRefundedSeller(event, reason string) transferNotice {
	body := "Le devolvimos el pago a quien compró tu entrada" + noticeEvent(event) + "."
	switch reason {
	case domain.RefundReasonNotDelivered:
		body = "No mandaste la entrada" + noticeEvent(event) + " a tiempo y le devolvimos el pago a quien la compró."
	case domain.RefundReasonDispute:
		body = "Revisamos el reclamo por tu entrada" + noticeEvent(event) + " y le devolvimos el pago a quien la compró."
	case refundExternal:
		body = "Se devolvió el pago de tu entrada" + noticeEvent(event) + " desde Mercado Pago. La venta quedó sin efecto."
	}
	return transferNotice{"Pago devuelto", body}
}

func noticeChargeback(event string) transferNotice {
	return transferNotice{"Desconocieron un pago",
		"Quien compró tu entrada" + noticeEvent(event) + " desconoció el pago con su tarjeta. Revisá el reclamo en tu cuenta de Mercado Pago."}
}

func noticeDisputed(event string, due time.Time) transferNotice {
	return transferNotice{"Reclamaron una entrada que vendiste",
		"Quien compró tu entrada" + noticeEvent(event) + " dice que hubo un problema. Respondé con tu versión y pruebas antes de " +
			noticeDeadline(due) + "."}
}

func noticeDisputeReply(event string) transferNotice {
	return transferNotice{"El vendedor respondió tu reclamo",
		"El vendedor respondió tu reclamo por la entrada" + noticeEvent(event) + ". El equipo de root revisa las dos versiones y te avisa lo que decide."}
}

func noticeDisputeReleasedSeller(event string) transferNotice {
	return transferNotice{"Se resolvió el reclamo",
		"Revisamos el reclamo por tu entrada" + noticeEvent(event) + " y la venta quedó completada."}
}

func noticeDisputeReleasedBuyer(event string) transferNotice {
	return transferNotice{"Se resolvió tu reclamo",
		"Revisamos las dos versiones sobre la entrada" + noticeEvent(event) + " y decidimos no devolver el pago."}
}

func noticeCancelled(event string, bySeller bool) transferNotice {
	if bySeller {
		return transferNotice{"Se canceló la venta", "El vendedor canceló la venta de la entrada" + noticeEvent(event) + "."}
	}
	return transferNotice{"Se canceló el trato", "Quien iba a comprar tu entrada" + noticeEvent(event) + " canceló el trato."}
}

// noticeEventTitle: el nombre del evento de la transferencia, o "" si no se puede leer (el aviso sale igual).
func (s *transferService) noticeEventTitle(ctx context.Context, t *domain.Transfer) string {
	if t == nil {
		return ""
	}
	viewer := t.SellerID
	if t.BuyerID != nil {
		viewer = *t.BuyerID
	}
	event, err := s.transferEvent(ctx, t.EventID, viewer)
	if err != nil || event == nil {
		return ""
	}
	return event.Title
}
