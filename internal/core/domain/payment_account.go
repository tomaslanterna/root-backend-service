package domain

import (
	"errors"
	"time"
)

// Cuenta de cobro que un vendedor conecta por OAuth (tabla payment_accounts, migración 00015). Los tokens se guardan
// cifrados con secretbox; acá solo viajan cifrados.
type PaymentAccount struct {
	ID              string
	UserID          string
	Provider        string
	ProviderUserID  string
	Country         string
	AccessTokenEnc  string
	RefreshTokenEnc *string
	ExpiresAt       *time.Time
	LiveMode        bool
	Status          string
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

const PaymentProviderMercadoPago = "mercadopago"

const (
	PaymentAccountActive  = "active"
	PaymentAccountExpired = "expired"
	PaymentAccountRevoked = "revoked"
)

// Usable: activa y con el token sin vencer.
func (a PaymentAccount) Usable(now time.Time) bool {
	return a.Status == PaymentAccountActive && a.AccessTokenEnc != "" && (a.ExpiresAt == nil || now.Before(*a.ExpiresAt))
}

// PaymentAccountView es lo que ve el vendedor de su propia cuenta conectada (nunca tokens ni ids de la pasarela).
type PaymentAccountView struct {
	Provider    string     `json:"provider"`
	Connected   bool       `json:"connected"`
	Status      string     `json:"status,omitempty"` // active, expired (volver a conectar), revoked
	Country     string     `json:"country,omitempty"`
	LiveMode    bool       `json:"live_mode"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	ConnectedAt *time.Time `json:"connected_at,omitempty"`
}

var (
	ErrPaymentAccountNotFound = errors.New("payment account not found")
	// ErrPaymentAccountInUse: esa cuenta de Mercado Pago ya está conectada a otra persona de root.
	ErrPaymentAccountInUse = errors.New("payment account already connected to another user")
	// ErrPaymentAccountReconnect: la cuenta está vencida o desconectada; el vendedor tiene que volver a conectarla.
	ErrPaymentAccountReconnect = errors.New("payment account must be connected again")
	// ErrPaymentAccountHasOpenTransfers: no se desconecta con ventas en curso (se perderían los reembolsos).
	ErrPaymentAccountHasOpenTransfers = errors.New("payment account has transfers in progress")
	// ErrPaymentConnectInvalidState: el state del callback de OAuth no es válido o venció.
	ErrPaymentConnectInvalidState = errors.New("invalid or expired payment connect state")
)

// OpenTransferStatuses: con la transferencia en alguno de estos estados el vendedor todavía puede tener que cobrar,
// entregar o reembolsar.
var OpenTransferStatuses = []TransferStatus{
	TransferStatusNegotiating, TransferStatusReserved, TransferStatusPaymentPending, TransferStatusPaid,
	TransferStatusTicketSent, TransferStatusDisputed,
}
