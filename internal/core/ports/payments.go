package ports

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"root-backend-service/internal/core/domain"
)

// PaymentProvider es la pasarela que cobra las transferencias a nombre del vendedor (Mercado Pago Split 1:1): root
// nunca recibe la plata, solo su comisión. Todas las llamadas que mueven plata o la consultan van con el token del
// vendedor que se obtuvo por OAuth (payment_accounts); las de OAuth van con las credenciales de la app de root.
type PaymentProvider interface {
	// AuthorizeURL arma el link para que el vendedor conecte su cuenta, con PKCE S256: codeChallenge es
	// BASE64URL(SHA256(code_verifier)) y quien llama guarda el verifier (sin mostrarlo) para ExchangeCode.
	AuthorizeURL(state, codeChallenge string) (string, error)
	// ExchangeCode canjea el code que vuelve al callback por los tokens del vendedor.
	ExchangeCode(ctx context.Context, code, codeVerifier string) (*PaymentAccountTokens, error)
	// RefreshToken renueva los tokens. El refresh token se usa una sola vez: hay que guardar el nuevo.
	RefreshToken(ctx context.Context, refreshToken string) (*PaymentAccountTokens, error)
	// GetAccountInfo devuelve la cuenta de la pasarela dueña del token (para saber su país y confirmar el id).
	GetAccountInfo(ctx context.Context, accessToken string) (*ProviderAccountInfo, error)
	// CreateCheckout crea el cobro a nombre del vendedor con la comisión de root.
	CreateCheckout(ctx context.Context, sellerToken string, input CheckoutInput) (*Checkout, error)
	// GetPayment consulta un pago tal como lo ve la pasarela (la fuente de verdad, nunca el webhook).
	GetPayment(ctx context.Context, sellerToken, paymentID string) (*ProviderPayment, error)
	// Refund devuelve el pago desde la cuenta del vendedor. amount 0 = total. idempotencyKey evita reembolsar dos veces.
	Refund(ctx context.Context, sellerToken, paymentID string, amount float64, idempotencyKey string) (*ProviderRefund, error)
	// SearchPayments lista los pagos de la cuenta del vendedor con esa external_reference (la conciliación diaria).
	SearchPayments(ctx context.Context, sellerToken, externalReference string) ([]ProviderPaymentSummary, error)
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

type ProviderAccountInfo struct {
	ID        string
	CountryID string // UY, AR...
	SiteID    string // MLU, MLA...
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
	// Metadata vuelve en el pago (ProviderPayment.Metadata): sirve para saber de qué reserva es. Sin datos personales.
	Metadata map[string]string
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

// ProviderPaymentSummary es un pago tal como lo lista la búsqueda: alcanza para saber si falta o cambió de estado. El
// detalle se consulta con GetPayment.
type ProviderPaymentSummary struct {
	ID                string
	Status            string
	ExternalReference string
}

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
	// Metadata es la que se mandó en CheckoutInput.Metadata (Mercado Pago la devuelve con las claves en snake_case).
	Metadata map[string]string
	// Raw es la respuesta de la pasarela sin los datos de quien pagó (payer, card, additional_info).
	Raw json.RawMessage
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

// PaymentAccountRepository guarda las cuentas de cobro conectadas (payment_accounts).
type PaymentAccountRepository interface {
	// SaveConnected crea o reemplaza la cuenta del usuario para ese proveedor y la deja activa. Si esa cuenta de la
	// pasarela está conectada (y no revocada) a otra persona devuelve domain.ErrPaymentAccountInUse.
	SaveConnected(ctx context.Context, account domain.PaymentAccount) (*domain.PaymentAccount, error)
	// GetByUser: domain.ErrPaymentAccountNotFound si no conectó nunca.
	GetByUser(ctx context.Context, userID, provider string) (*domain.PaymentAccount, error)
	// UpdateLocked bloquea la fila, le pasa a fn la cuenta tal como está y guarda lo que fn devuelve (tokens, vencimiento
	// y estado). Así dos renovaciones a la vez no gastan dos veces el mismo refresh token. fn devuelve nil para no tocarla.
	UpdateLocked(ctx context.Context, accountID string, fn func(current domain.PaymentAccount) (*domain.PaymentAccount, error)) (*domain.PaymentAccount, error)
	// Revoke deja la cuenta desconectada y borra los tokens.
	Revoke(ctx context.Context, accountID string) error
	// SellerHasOpenTransfers: el usuario tiene ventas en alguno de domain.OpenTransferStatuses.
	SellerHasOpenTransfers(ctx context.Context, sellerID string) (bool, error)
	// GetByProviderUserID busca la cuenta por el id de la pasarela (el user_id de las notificaciones del webhook).
	// domain.ErrPaymentAccountNotFound si no hay una.
	GetByProviderUserID(ctx context.Context, provider, providerUserID string) (*domain.PaymentAccount, error)
	// ListExpiring: cuentas activas con refresh token cuyo token vence antes de `before` (B9 las renueva).
	ListExpiring(ctx context.Context, provider string, before time.Time, limit int) ([]domain.PaymentAccount, error)
}

// PaymentRepository guarda las notificaciones del webhook, los pagos confirmados y los reembolsos.
type PaymentRepository interface {
	// SaveWebhookEvent guarda la notificación. Si ya había una igual (pago y acción) la deja pendiente de nuevo con la
	// hora de ahora: el procesamiento consulta el estado actual, así que repetirlo no hace daño. Devuelve la fila.
	SaveWebhookEvent(ctx context.Context, n domain.PaymentNotification) (*domain.PaymentWebhookEvent, error)
	GetWebhookEvent(ctx context.Context, id int64) (*domain.PaymentWebhookEvent, error)
	// FinishWebhookEvent anota el resultado de procesar la notificación que se recibió en receivedAt (si llegó otra
	// mientras tanto no la toca). processErr "" es éxito; con retry la deja pendiente para reintentar.
	FinishWebhookEvent(ctx context.Context, id int64, receivedAt time.Time, processErr string, retry bool) error
	// PendingWebhookEvents lista las pendientes recibidas antes de `before` con menos de maxAttempts intentos.
	PendingWebhookEvents(ctx context.Context, before time.Time, maxAttempts, limit int) ([]domain.PaymentWebhookEvent, error)
	// UpsertPayment guarda o actualiza el pago (único por proveedor e id del pago) y devuelve su fila.
	UpsertPayment(ctx context.Context, p domain.Payment) (*domain.Payment, error)
	// HasEarlierApprovedPayment: buyerID tiene otro pago aprobado y no devuelto de la transferencia, anterior a
	// providerPaymentID (aprobado en approvedAt; empate por id). Con approvedAt nil, cualquier otro. Los pagos sin
	// comprador en la metadata cuentan como de cualquiera.
	HasEarlierApprovedPayment(ctx context.Context, transferID, providerPaymentID, buyerID string, approvedAt *time.Time) (bool, error)
	// ListPayments: los pagos guardados de la transferencia.
	ListPayments(ctx context.Context, transferID string) ([]domain.Payment, error)
	// GetKeptPayment es el pago con el que se pagó la entrada: el primero aprobado que no se devolvió por otro motivo
	// (pago tarde o repetido). Su propio reembolso de transferencia (domain.TransferRefundIdempotencyKey) no lo saca:
	// así un reembolso que quedó pendiente (Mercado Pago no respondió) se reintenta con la misma clave.
	// domain.ErrPaymentNotFound si no hay.
	GetKeptPayment(ctx context.Context, transferID string) (*domain.Payment, error)
	// CreateRefund guarda el reembolso si no existe uno con la misma IdempotencyKey; devuelve el que quedó.
	CreateRefund(ctx context.Context, r domain.Refund) (*domain.Refund, error)
	// FinishRefund anota la respuesta de la pasarela.
	FinishRefund(ctx context.Context, id string, providerRefundID *string, status string, errText *string) error
}

// SecretSealer cifra los tokens antes de guardarlos (internal/services/secretbox). aad ata cada valor a su lugar.
type SecretSealer interface {
	Encrypt(plaintext, aad string) (string, error)
	Decrypt(ciphertext, aad string) (string, error)
}
