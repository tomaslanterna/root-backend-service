package domain

import (
	"errors"
	"time"
)

type TransferStatus string

const (
	TransferStatusAvailable   TransferStatus = "AVAILABLE"
	TransferStatusNegotiating TransferStatus = "NEGOTIATING"
	TransferStatusPaid        TransferStatus = "PAID"
	TransferStatusTicketSent  TransferStatus = "TICKET_SENT"
	TransferStatusCompleted   TransferStatus = "COMPLETED"
	TransferStatusDisputed    TransferStatus = "DISPUTED"
	TransferStatusCancelled   TransferStatus = "CANCELLED"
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

// PayableTransferStatuses son los estados desde los que un pago aprobado de MercadoPago pasa la
// transferencia a PAID. Se puede pagar con la entrada ya enviada (así lo permite la app); nunca después
// de cerrada (COMPLETED, DISPUTED, CANCELLED) ni dos veces.
var PayableTransferStatuses = []TransferStatus{TransferStatusNegotiating, TransferStatusTicketSent}

// TransferStatusChangeAllowed dice si la persona (vendedor o comprador) puede pasar la transferencia al estado
// pedido desde el estado actual. PAID no se puede pedir a mano: solo lo pone el webhook de MercadoPago.
//
//	vendedor:  NEGOTIATING/PAID -> TICKET_SENT; AVAILABLE/NEGOTIATING -> CANCELLED (antes de cobrar)
//	comprador: TICKET_SENT -> COMPLETED o DISPUTED; NEGOTIATING -> CANCELLED (antes de pagar)
func TransferStatusChangeAllowed(current TransferStatus, isSeller bool, to TransferStatus) bool {
	if isSeller {
		switch to {
		case TransferStatusTicketSent:
			return current == TransferStatusNegotiating || current == TransferStatusPaid
		case TransferStatusCancelled:
			return current == TransferStatusAvailable || current == TransferStatusNegotiating
		}
		return false
	}
	switch to {
	case TransferStatusCompleted, TransferStatusDisputed:
		return current == TransferStatusTicketSent
	case TransferStatusCancelled:
		return current == TransferStatusNegotiating
	}
	return false
}
