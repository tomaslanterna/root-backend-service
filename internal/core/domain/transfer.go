package domain

import (
	"errors"
	"time"
)

type TransferStatus string

// Estados de una transferencia (constraint transfers_status_check, migración 00015). El camino feliz es
// AVAILABLE → NEGOTIATING (reservada para un comprador) → PAID → TICKET_SENT → COMPLETED. NEGOTIATING es el
// "reservada" del flujo viejo (start-deal) y lo reemplaza RESERVED cuando llegue la reserva con vencimiento.
const (
	TransferStatusAvailable   TransferStatus = "AVAILABLE"
	TransferStatusNegotiating TransferStatus = "NEGOTIATING"
	// RESERVED: reservada para un comprador hasta reserved_until; nadie más la puede comprar.
	TransferStatusReserved TransferStatus = "RESERVED"
	// PAYMENT_PENDING: pago iniciado en efectivo (Abitab, RedPagos) que Mercado Pago todavía no aprobó.
	TransferStatusPaymentPending TransferStatus = "PAYMENT_PENDING"
	TransferStatusPaid           TransferStatus = "PAID"
	TransferStatusTicketSent     TransferStatus = "TICKET_SENT"
	TransferStatusCompleted      TransferStatus = "COMPLETED"
	TransferStatusDisputed       TransferStatus = "DISPUTED"
	// REFUNDED: el pago se devolvió desde la cuenta del vendedor (no entregó, disputa, pago tardío).
	TransferStatusRefunded TransferStatus = "REFUNDED"
	// CHARGEBACK: el comprador desconoció el pago con su tarjeta.
	TransferStatusChargeback TransferStatus = "CHARGEBACK"
	TransferStatusCancelled  TransferStatus = "CANCELLED"
)

// Monedas en las que se puede vender una entrada (las de las tandas de Uruguay).
const (
	TransferCurrencyUYU = "UYU"
	TransferCurrencyUSD = "USD"
)

// Cómo entrega el vendedor la entrada.
const (
	TransferDeliveryNominal = "nominal" // la transfiere a nombre del comprador en la ticketera
	TransferDeliveryFile    = "file"    // sube el archivo o el QR
)

type Transfer struct {
	ID            string         `json:"id"`
	EventID       string         `json:"event_id"`
	SellerID      string         `json:"seller_id"`
	BuyerID       *string        `json:"buyer_id,omitempty"`
	ChatID        *string        `json:"chat_id,omitempty"`
	TicketFileURL *string        `json:"ticket_file_url,omitempty"`
	Status        TransferStatus `json:"status"`
	PriceAgreed   float64        `json:"price_agreed"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`

	// Cobro con Mercado Pago Split (migración 00015). Las transferencias viejas no los tienen.
	Currency       *string  `json:"currency,omitempty"`
	FaceValue      *float64 `json:"face_value,omitempty"`
	TicketTierName *string  `json:"ticket_tier_name,omitempty"`
	ServiceFee     *float64 `json:"service_fee,omitempty"`
	MarketplaceFee *float64 `json:"-"` // interno: lo que root se lleva en Mercado Pago, después de su comisión
	DeliveryMethod *string  `json:"delivery_method,omitempty"`
	Ticketera      *string  `json:"ticketera,omitempty"`
	ProofFileKey   *string  `json:"-"` // clave S3 del comprobante de compra; se muestra con URL firmada
	// ProofVerified: true si el comprobante es el original de la ticketera (PDF o mail), false si es una captura sin
	// verificar (ticketeras que solo dan captura). No se guarda: sale de ProofFileKey (FillProofVerified). Sin
	// comprobante no va en el JSON.
	ProofVerified *bool `json:"proof_verified,omitempty"`
	// ProofOrderKey y ProofQuantity (migración 00016): la compra del comprobante (domain.ProofOrderKey) y cuántas
	// entradas de la tanda tiene. Sirven para el tope por comprobante; no salen en el JSON. Solo se escriben al publicar.
	ProofOrderKey   *string    `json:"-"`
	ProofQuantity   *int       `json:"-"`
	ReservedUntil   *time.Time `json:"reserved_until,omitempty"`
	DeliveryDueAt   *time.Time `json:"delivery_due_at,omitempty"`
	AutoCompleteAt  *time.Time `json:"auto_complete_at,omitempty"`
	SellerAccountID *string    `json:"-"`
}

// Errores de transferencias. Los handlers los usan para elegir el código HTTP.
var (
	ErrTransferNotFound          = errors.New("transfer not found")
	ErrTransferForbidden         = errors.New("unauthorized: user is not part of this transfer")
	ErrTransferInvalidTransition = errors.New("transfer status change not allowed")
	ErrTransferInvalidInput      = errors.New("invalid transfer data")
	// ErrPaymentsNotConfigured: faltan MERCADOPAGO_ACCESS_TOKEN, PUBLIC_API_URL o MERCADOPAGO_WEBHOOK_SECRET.
	ErrPaymentsNotConfigured = errors.New("mercadopago integration is not configured")
)

// PayableTransferStatuses son los estados desde los que un pago aprobado de MercadoPago pasa la transferencia a PAID:
// reservada para el comprador, o con un pago en efectivo pendiente. Nunca con la entrada ya enviada (primero se paga y
// después se entrega), ni después de cerrada, ni dos veces.
var PayableTransferStatuses = []TransferStatus{TransferStatusNegotiating, TransferStatusReserved, TransferStatusPaymentPending}

// TransferStatusChangeAllowed dice si la persona (vendedor o comprador) puede pasar la transferencia al estado
// pedido desde el estado actual. PAID, PAYMENT_PENDING, REFUNDED y CHARGEBACK no se pueden pedir a mano: los pone el
// sistema con lo que confirma Mercado Pago.
//
//	vendedor:  PAID -> TICKET_SENT; AVAILABLE/NEGOTIATING/RESERVED -> CANCELLED (antes de cobrar)
//	comprador: TICKET_SENT -> COMPLETED o DISPUTED; NEGOTIATING/RESERVED -> CANCELLED (antes de pagar)
func TransferStatusChangeAllowed(current TransferStatus, isSeller bool, to TransferStatus) bool {
	beforePayment := current == TransferStatusNegotiating || current == TransferStatusReserved
	if isSeller {
		switch to {
		case TransferStatusTicketSent:
			return current == TransferStatusPaid
		case TransferStatusCancelled:
			return current == TransferStatusAvailable || beforePayment
		}
		return false
	}
	switch to {
	case TransferStatusCompleted, TransferStatusDisputed:
		return current == TransferStatusTicketSent
	case TransferStatusCancelled:
		return beforePayment
	}
	return false
}

// ClosedTransferStatuses son los estados finales (ver TransferIsClosed).
var ClosedTransferStatuses = []TransferStatus{
	TransferStatusCompleted, TransferStatusRefunded, TransferStatusChargeback, TransferStatusCancelled,
}

// TransferIsClosed: la transferencia terminó y no cambia más (salvo un contracargo que avise Mercado Pago).
func TransferIsClosed(status TransferStatus) bool {
	switch status {
	case TransferStatusCompleted, TransferStatusRefunded, TransferStatusChargeback, TransferStatusCancelled:
		return true
	}
	return false
}
