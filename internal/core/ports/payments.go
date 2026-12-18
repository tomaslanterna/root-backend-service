package ports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// PaymentProvider es la pasarela que cobra las transferencias a nombre del vendedor (Mercado Pago Split 1:1): root
// nunca recibe la plata, solo su comisión. Todas las llamadas que mueven plata o la consultan van con el token del
// vendedor que se obtuvo por OAuth (payment_accounts); las de OAuth van con las credenciales de la app de root.
type PaymentProvider interface {
	// AuthorizeURL arma el link para que el vendedor conecte su cuenta. Devuelve también el code_verifier de PKCE,
	// que quien llama tiene que guardar (sin mostrarlo) y pasar a ExchangeCode.
	AuthorizeURL(state string) (authURL, codeVerifier string, err error)
	// ExchangeCode canjea el code que vuelve al callback por los tokens del vendedor.
	ExchangeCode(ctx context.Context, code, codeVerifier string) (*PaymentAccountTokens, error)
	// RefreshToken renueva los tokens. El refresh token se usa una sola vez: hay que guardar el nuevo.
	RefreshToken(ctx context.Context, refreshToken string) (*PaymentAccountTokens, error)
	// CreateCheckout crea el cobro a nombre del vendedor con la comisión de root.
	CreateCheckout(ctx context.Context, sellerToken string, input CheckoutInput) (*Checkout, error)
	// GetPayment consulta un pago tal como lo ve la pasarela (la fuente de verdad, nunca el webhook).
	GetPayment(ctx context.Context, sellerToken, paymentID string) (*ProviderPayment, error)
	// Refund devuelve el pago desde la cuenta del vendedor. amount 0 = total. idempotencyKey evita reembolsar dos veces.
	Refund(ctx context.Context, sellerToken, paymentID string, amount float64, idempotencyKey string) (*ProviderRefund, error)
}

// PaymentAccountTokens es lo que devuelve OAuth al conectar o renovar la cuenta de un vendedor.
type PaymentAccountTokens struct {
	AccessToken    string
	RefreshToken   string
	ExpiresAt      time.Time
	ProviderUserID string
	Scope          string
	LiveMode       bool
}

// CheckoutInput describe un cobro. MarketplaceFee es un monto fijo en la moneda del cobro (no un porcentaje).
type CheckoutInput struct {
	ExternalReference string // id de la transferencia
	Title             string
	Description       string
	UnitPrice         float64
	Currency          string // UYU o USD
	MarketplaceFee    float64
	NotificationURL   string
	SuccessURL        string
	FailureURL        string
	PendingURL        string
	// ExpiresAt corta el cobro cuando vence la reserva: después de esa hora no se puede pagar.
	ExpiresAt time.Time
	// ExcludeCash saca los medios en efectivo (Abitab, RedPagos), que se aprueban horas después.
	ExcludeCash    bool
	IdempotencyKey string
}

// Checkout es el cobro creado: InitPoint es la página de pago (fuera de la WebView).
type Checkout struct {
	PreferenceID string
	InitPoint    string
}

// Estados de un pago en la pasarela (los de Mercado Pago).
const (
	PaymentStatusApproved    = "approved"
	PaymentStatusPending     = "pending"
	PaymentStatusInProcess   = "in_process"
	PaymentStatusAuthorized  = "authorized"
	PaymentStatusRejected    = "rejected"
	PaymentStatusCancelled   = "cancelled"
	PaymentStatusRefunded    = "refunded"
	PaymentStatusChargedBack = "charged_back"
	PaymentStatusInMediation = "in_mediation"
)

type ProviderPayment struct {
	ID                string
	Status            string
	StatusDetail      string
	ExternalReference string
	Amount            float64
	AmountRefunded    float64
	Currency          string
	// ProviderFee es lo que cobró la pasarela y MarketplaceFee lo que se llevó root (0 si la respuesta no lo trae).
	ProviderFee    float64
	MarketplaceFee float64
	// CollectorID es la cuenta que recibió la plata: tiene que ser la del vendedor.
	CollectorID string
	LiveMode    bool
	ApprovedAt  *time.Time
	Raw         json.RawMessage
}

type ProviderRefund struct {
	ID     string
	Amount float64
	Status string
}

// Tipos de error de la pasarela. Se comparan con errors.Is sobre un *PaymentProviderError.
var (
	// ErrPaymentProviderUnauthorized: el token del vendedor no sirve (vencido, revocado): hay que renovarlo o
	// pedirle que vuelva a conectar la cuenta.
	ErrPaymentProviderUnauthorized = errors.New("payment provider: unauthorized")
	// ErrPaymentProviderNotFound: el pago o el recurso no existe para esa cuenta.
	ErrPaymentProviderNotFound = errors.New("payment provider: not found")
	// ErrPaymentProviderRejected: la pasarela rechazó el pedido (datos inválidos, estado que no lo permite). No se
	// reintenta igual.
	ErrPaymentProviderRejected = errors.New("payment provider: request rejected")
	// ErrPaymentProviderUnavailable: caída, timeout, 5xx o límite de pedidos. Se puede reintentar más tarde.
	ErrPaymentProviderUnavailable = errors.New("payment provider: unavailable")
)

// PaymentProviderError lleva el detalle de la pasarela sin datos sensibles (nunca tokens).
type PaymentProviderError struct {
	Kind       error
	Op         string
	StatusCode int
	Code       string
	Message    string
}

func (e *PaymentProviderError) Error() string {
	msg := fmt.Sprintf("%s: %v", e.Op, e.Kind)
	if e.StatusCode != 0 {
		msg += fmt.Sprintf(" (status %d)", e.StatusCode)
	}
	if e.Code != "" {
		msg += " " + e.Code
	}
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

func (e *PaymentProviderError) Unwrap() error { return e.Kind }
