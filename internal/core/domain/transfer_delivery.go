package domain

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

// Entrega, confirmación y reembolsos (B8 del plan de transferencias con Mercado Pago Split).

// Formas de entrega (columna delivery_method, la elige el vendedor al publicar).
const (
	// DeliveryMethodNominal: la entrada se transfiere a nombre del comprador en la ticketera.
	DeliveryMethodNominal = "nominal"
	// DeliveryMethodFile: la entrada es un archivo (PDF o imagen con el QR) que se sube a root.
	DeliveryMethodFile = "file"
)

// TransferBuyerConfirmWindow: después del fin del evento el comprador tiene 24 h para avisar un problema; pasado eso
// la transferencia se completa sola (B9).
const TransferBuyerConfirmWindow = 24 * time.Hour

// TransferTicketPrefix es la carpeta privada (S3) de la entrada entregada en una transferencia. La columna
// ticket_file_url guarda la clave; a las partes se les muestra con una URL firmada.
func TransferTicketPrefix(transferID string) string {
	return "transfers/tickets/" + transferID + "/"
}

var ticketKeyName = regexp.MustCompile(`^[0-9a-f-]{36}\.(pdf|jpg|png|webp)$`)

// IsTransferTicketKey: el valor es una clave de entrada de esa transferencia (y no un link de las transferencias
// viejas, que se cargaba a mano).
func IsTransferTicketKey(transferID, value string) bool {
	prefix := TransferTicketPrefix(transferID)
	return strings.HasPrefix(value, prefix) && ticketKeyName.MatchString(strings.TrimPrefix(value, prefix))
}

// TicketUpload es el archivo de la entrada, ya validado por tipo y tamaño.
type TicketUpload struct {
	Data        []byte
	ContentType string
	Ext         string
}

// TransferAutoCompleteAt es cuándo se completa sola una entrada enviada: 24 h después del fin del evento (sin fin,
// el inicio + EventDefaultDuration), y nunca antes de 24 h desde la entrega.
func TransferAutoCompleteAt(sentAt time.Time, eventStart, eventEnd *time.Time) time.Time {
	at := sentAt.Add(TransferBuyerConfirmWindow)
	end := eventEnd
	if end == nil && eventStart != nil && !eventStart.IsZero() {
		e := eventStart.Add(EventDefaultDuration)
		end = &e
	}
	if end != nil {
		if fromEvent := end.Add(TransferBuyerConfirmWindow); fromEvent.After(at) {
			at = fromEvent
		}
	}
	return at
}

// Errores de entrega.
var (
	// ErrTicketRequired: la entrega es por archivo y no se adjuntó.
	ErrTicketRequired = errors.New("ticket file required")
	// ErrTicketStorageUnavailable: no se pueden guardar archivos (S3 sin configurar).
	ErrTicketStorageUnavailable = errors.New("ticket storage unavailable")
	// ErrPaymentNotFound: la transferencia no tiene un pago aprobado para devolver.
	ErrPaymentNotFound = errors.New("approved payment not found")
	// ErrRefundAccountChanged: el vendedor conectó otra cuenta de Mercado Pago después del pago; el reembolso tiene
	// que salir de la cuenta que cobró y se hace a mano.
	ErrRefundAccountChanged = errors.New("seller payment account changed since the payment")
)

// CheckDelivery valida la entrega del vendedor: la entrada tiene que estar paga y, si la forma de entrega es por
// archivo, tiene que venir el archivo.
func CheckDelivery(t *Transfer, sellerID string, hasFile bool) error {
	switch {
	case t.SellerID != sellerID:
		return ErrTransferForbidden
	case t.Status != TransferStatusPaid:
		return ErrTransferInvalidTransition
	case !hasFile && t.DeliveryMethod != nil && *t.DeliveryMethod == DeliveryMethodFile:
		return ErrTicketRequired
	}
	return nil
}

// TransferRootRefundableStatuses son los estados desde los que root devuelve el pago (no entregó, disputa): antes de
// que se complete. Una completada solo pasa a REFUNDED si el reembolso lo hace Mercado Pago (aviso del webhook).
var TransferRootRefundableStatuses = []TransferStatus{TransferStatusPaid, TransferStatusTicketSent, TransferStatusDisputed}

// Motivos de reembolso de B8–B10 (además de los del webhook).
const (
	// RefundReasonNotDelivered: el vendedor no entregó a tiempo (B9).
	RefundReasonNotDelivered = "not_delivered"
	// RefundReasonDispute: una disputa resuelta a favor del comprador (B10).
	RefundReasonDispute = "dispute"
)
