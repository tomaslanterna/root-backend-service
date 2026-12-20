package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"
)

// Confirmación de pagos por el webhook de Mercado Pago (B7 del plan de transferencias con Mercado Pago Split). El
// webhook solo avisa que algo cambió: el estado se consulta siempre a la API con el token del vendedor.

// PaymentMetadataBuyerID es la clave de la metadata del checkout con el comprador de la reserva.
const PaymentMetadataBuyerID = "buyer_id"

// PaymentNotification es lo que trae una notificación del webhook (ya con la firma validada).
type PaymentNotification struct {
	Provider       string
	Topic          string // "payment"
	ResourceID     string // id del pago
	Action         string // "payment.created", "payment.updated"…
	ProviderUserID string // cuenta de Mercado Pago a la que corresponde (la del vendedor)
	RequestID      string
}

// PaymentWebhookEvent es una notificación guardada (tabla payment_webhook_events). Se guarda una fila por pago y
// acción: si llega otra igual mientras está pendiente se junta con esa, y si ya se procesó se vuelve a procesar.
type PaymentWebhookEvent struct {
	ID             int64
	Provider       string
	Topic          string
	ResourceID     string
	Action         string
	ProviderUserID string
	RequestID      string
	ReceivedAt     time.Time
	ProcessedAt    *time.Time
	Attempts       int
	LastError      *string
}

// Payment es un pago de una transferencia tal como lo confirmó la API (tabla payments).
type Payment struct {
	ID                string
	TransferID        string
	Provider          string
	ProviderPaymentID string
	SellerAccountID   *string
	ProviderUserID    string
	Status            string
	StatusDetail      string
	Amount            float64
	Currency          string
	ProviderFee       *float64
	MarketplaceFee    *float64
	Raw               json.RawMessage
	// BuyerID es el comprador de la metadata del checkout. No tiene columna: se lee de raw.
	BuyerID    string
	ApprovedAt *time.Time
}

// Refund es un reembolso pedido a la pasarela (tabla refunds). IdempotencyKey hace que pedirlo dos veces no
// devuelva dos veces.
type Refund struct {
	ID               string
	PaymentID        string
	ProviderRefundID *string
	Amount           float64
	Reason           string
	RequestedBy      *string
	IdempotencyKey   string
	Status           string
	Error            *string
}

const (
	RefundStatusPending  = "pending"
	RefundStatusApproved = "approved"
	RefundStatusFailed   = "failed"
)

// Motivos de reembolso.
const (
	// RefundReasonLatePayment: el pago se aprobó cuando la entrada ya no estaba reservada para ese comprador.
	RefundReasonLatePayment = "late_payment"
	// RefundReasonDuplicatePayment: el mismo comprador pagó dos veces la misma entrada.
	RefundReasonDuplicatePayment = "duplicate_payment"
)

// RefundIdempotencyKey: un reembolso por pago y motivo (los del webhook: pago tardío o repetido).
func RefundIdempotencyKey(reason, providerPaymentID string) string {
	return "refund:" + reason + ":" + providerPaymentID
}

// TransferRefundIdempotencyKey: el reembolso del pago con el que se pagó la entrada (no entregó, disputa) es uno solo,
// sea cual sea el motivo: dos pedidos a la vez no lo devuelven dos veces.
func TransferRefundIdempotencyKey(providerPaymentID string) string {
	return "refund:transfer:" + providerPaymentID
}

// Plazos de entrega después del pago. Decisión de producto pendiente (N7): 24 h, o hasta 6 h antes del evento.
const (
	DefaultTransferDeliveryWindow      = 24 * time.Hour
	DefaultTransferDeliveryBeforeEvent = 6 * time.Hour
	// MinTransferDeliveryWindow: aunque el evento esté muy cerca, el vendedor tiene al menos este tiempo.
	MinTransferDeliveryWindow = time.Hour
)

// TransferDeliveryDue es hasta cuándo tiene el vendedor para entregar una entrada pagada en paidAt.
func TransferDeliveryDue(paidAt time.Time, eventStart *time.Time) time.Time {
	due := paidAt.Add(DefaultTransferDeliveryWindow)
	if eventStart != nil {
		if beforeEvent := eventStart.Add(-DefaultTransferDeliveryBeforeEvent); beforeEvent.Before(due) {
			due = beforeEvent
		}
	}
	if minimum := paidAt.Add(MinTransferDeliveryWindow); due.Before(minimum) {
		due = minimum
	}
	return due
}

// PaymentFacts es lo que importa de un pago consultado a la API para decidir qué hacer con la transferencia.
type PaymentFacts struct {
	Status            string // los de ports.PaymentStatus*
	ExternalReference string
	Amount            float64
	Currency          string
	// CollectorID es la cuenta que recibió el pago; SellerProviderUserID, la cuenta conectada del vendedor.
	CollectorID          string
	SellerProviderUserID string
	// BuyerID sale de la metadata del checkout ("" en pagos sin metadata).
	BuyerID string
	// EarlierApprovedPayment: el mismo comprador tiene otro pago aprobado (y no devuelto) de la transferencia, anterior
	// a este: este es el pago doble. Se compara por orden de aprobación, así de dos pagos aprobados a la vez se devuelve
	// uno solo, siempre el mismo. Un pago tardío de otro comprador no cuenta.
	EarlierApprovedPayment bool
}

// ErrPaymentMismatch: el pago no corresponde a la transferencia (otra referencia, monto, moneda o cuenta). No se
// toca la transferencia y queda en el log para revisarlo a mano.
var ErrPaymentMismatch = errors.New("payment does not match the transfer")

// CheckPaymentMatches verifica que el pago sea el de la transferencia: misma referencia, la cuenta del vendedor, la
// moneda de la entrada y el total que se cobró (precio + cargo de servicio).
func CheckPaymentMatches(t *Transfer, p PaymentFacts) error {
	switch {
	case t == nil || p.ExternalReference != t.ID:
		return fmt.Errorf("%w: external reference %q", ErrPaymentMismatch, p.ExternalReference)
	case p.CollectorID != "" && p.CollectorID != p.SellerProviderUserID:
		return fmt.Errorf("%w: collected by another account", ErrPaymentMismatch)
	case !TransferPayable(t):
		return fmt.Errorf("%w: transfer has no split amounts", ErrPaymentMismatch)
	case p.Currency != *t.Currency:
		return fmt.Errorf("%w: currency %s, expected %s", ErrPaymentMismatch, p.Currency, *t.Currency)
	}
	total := SplitTransferCheckout(t.PriceAgreed, *t.ServiceFee, 0).Total
	if math.Abs(RoundMoney(p.Amount)-total) > 0.009 {
		return fmt.Errorf("%w: amount %.2f, expected %.2f", ErrPaymentMismatch, p.Amount, total)
	}
	return nil
}

// PaymentAction es lo que hay que hacerle a la transferencia por un pago.
type PaymentAction string

const (
	PaymentActionNone PaymentAction = ""
	// PaymentActionMarkPaid: aprobado para la reserva de ese comprador → PAID.
	PaymentActionMarkPaid PaymentAction = "mark_paid"
	// PaymentActionMarkPending: pago en efectivo iniciado → PAYMENT_PENDING (ya no vence con la reserva).
	PaymentActionMarkPending PaymentAction = "mark_pending"
	// PaymentActionRelease: el pago en efectivo pendiente se rechazó o venció → la entrada vuelve a la venta.
	PaymentActionRelease PaymentAction = "release"
	// PaymentActionRefundLate: aprobado, pero la entrada ya no era de ese comprador → se devuelve.
	PaymentActionRefundLate PaymentAction = "refund_late"
	// PaymentActionRefundDuplicate: aprobado, pero el comprador ya la había pagado → se devuelve.
	PaymentActionRefundDuplicate PaymentAction = "refund_duplicate"
	PaymentActionMarkRefunded    PaymentAction = "mark_refunded"
	PaymentActionMarkChargeback  PaymentAction = "mark_chargeback"
)

// Estados en los que el comprador ya pagó (para reembolsos y contracargos).
var (
	transferPaidStatuses       = []TransferStatus{TransferStatusPaid, TransferStatusTicketSent, TransferStatusCompleted, TransferStatusDisputed}
	TransferRefundableStatuses = transferPaidStatuses
	TransferChargebackStatuses = append(append([]TransferStatus{}, transferPaidStatuses...), TransferStatusRefunded)
)

func statusIn(status TransferStatus, list []TransferStatus) bool {
	for _, s := range list {
		if s == status {
			return true
		}
	}
	return false
}

// DecidePaymentAction dice qué hacer con la transferencia según el estado del pago en la pasarela. Es idempotente:
// el mismo pago procesado dos veces no hace nada la segunda.
//
//	approved          reservada o pendiente para ese comprador → PAID; ya paga por él con otro pago → devolver
//	                  (pago doble); de otro comprador, liberada o cerrada → devolver (llegó tarde)
//	pending…          reservada para ese comprador → PAYMENT_PENDING
//	rejected/cancelled pendiente en efectivo de ese comprador → vuelve a la venta. Reservada no: puede reintentar
//	                  con otra tarjeta hasta que venza la reserva.
//	refunded          paga por ese comprador → REFUNDED
//	charged_back      paga (o devuelta) por ese comprador → CHARGEBACK
func DecidePaymentAction(t *Transfer, p PaymentFacts) PaymentAction {
	buyer := p.BuyerID
	if buyer == "" && t.BuyerID != nil {
		buyer = *t.BuyerID
	}
	isBuyer := t.BuyerID != nil && *t.BuyerID == buyer
	switch p.Status {
	case "approved":
		switch {
		case isBuyer && (t.Status == TransferStatusReserved || t.Status == TransferStatusPaymentPending):
			return PaymentActionMarkPaid
		case isBuyer && statusIn(t.Status, transferPaidStatuses):
			if p.EarlierApprovedPayment {
				return PaymentActionRefundDuplicate
			}
			return PaymentActionNone // el mismo pago, procesado otra vez
		default:
			return PaymentActionRefundLate
		}
	case "pending", "in_process", "authorized":
		if isBuyer && t.Status == TransferStatusReserved {
			return PaymentActionMarkPending
		}
	case "rejected", "cancelled":
		if isBuyer && t.Status == TransferStatusPaymentPending {
			return PaymentActionRelease
		}
	case "refunded":
		if isBuyer && !p.EarlierApprovedPayment && statusIn(t.Status, TransferRefundableStatuses) {
			return PaymentActionMarkRefunded
		}
	case "charged_back":
		if isBuyer && !p.EarlierApprovedPayment && statusIn(t.Status, TransferChargebackStatuses) {
			return PaymentActionMarkChargeback
		}
	}
	return PaymentActionNone
}
