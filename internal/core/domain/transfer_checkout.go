package domain

import (
	"errors"
	"math"
	"time"
)

// Reservar y cobrar una transferencia (B6 del plan de transferencias con Mercado Pago Split). El cobro se crea con el
// token del vendedor: la plata va a su cuenta y root se lleva solo marketplace_fee.

// DefaultTransferReservationTTL: cuánto dura una reserva. Mientras tanto nadie más puede comprar la entrada y el
// checkout de Mercado Pago vence a la misma hora.
const DefaultTransferReservationTTL = 15 * time.Minute

// DefaultTransferProviderFeePercent es la comisión de Mercado Pago que se estima sobre el total, IVA incluido. Es la
// tarifa "en el momento" de Uruguay (5,99 % + 22 % de IVA): la más alta, así el vendedor nunca recibe menos que su
// precio. La comisión real se guarda al confirmar el pago (B7) y la conciliación (B9) marca la diferencia.
const DefaultTransferProviderFeePercent = 7.31

// TransferCheckoutRules son las reglas configurables del cobro (decisiones de producto pendientes, N7).
type TransferCheckoutRules struct {
	ReservationTTL     time.Duration
	ProviderFeePercent float64
	// AllowCash deja pagar con Abitab o RedPagos. Apagado por defecto: esos pagos se aprueban horas después, cuando la
	// reserva de 15 minutos ya venció.
	AllowCash bool
}

func DefaultTransferCheckoutRules() TransferCheckoutRules {
	return TransferCheckoutRules{
		ReservationTTL:     DefaultTransferReservationTTL,
		ProviderFeePercent: DefaultTransferProviderFeePercent,
	}
}

// TransferCheckoutSplit es cómo se reparte lo que paga el comprador.
type TransferCheckoutSplit struct {
	// Total es lo que paga el comprador: el precio de la entrada más el cargo de servicio.
	Total float64
	// ProviderFee es la comisión estimada de Mercado Pago sobre el total.
	ProviderFee float64
	// MarketplaceFee es lo que recibe root: el cargo de servicio menos la comisión de Mercado Pago. Así el vendedor
	// recibe su precio: Total − ProviderFee − MarketplaceFee = precio. Nunca es negativo; si la comisión supera al
	// cargo, root no cobra y la diferencia la absorbe el vendedor.
	MarketplaceFee float64
}

// SplitTransferCheckout calcula el reparto. La comisión se redondea hacia arriba al centésimo (para el lado del
// vendedor) y todo queda en centésimos.
func SplitTransferCheckout(price, serviceFee, providerFeePercent float64) TransferCheckoutSplit {
	price = RoundMoney(math.Max(price, 0))
	serviceFee = RoundMoney(math.Max(serviceFee, 0))
	total := RoundMoney(price + serviceFee)
	providerFee := 0.0
	if providerFeePercent > 0 {
		// El -1e-9 evita que un 2.80 que llega como 2.8000000001 suba a 2.81.
		providerFee = math.Ceil(total*providerFeePercent-1e-9) / 100
	}
	marketplaceFee := RoundMoney(serviceFee - providerFee)
	if marketplaceFee < 0 {
		marketplaceFee = 0
	}
	return TransferCheckoutSplit{Total: total, ProviderFee: RoundMoney(providerFee), MarketplaceFee: marketplaceFee}
}

// Códigos de error de reservar y pagar (campo "code" de la respuesta).
const (
	CheckoutErrNotFound           = "transfer_not_found"
	CheckoutErrOwnTransfer        = "own_transfer"
	CheckoutErrNotAvailable       = "not_available"
	CheckoutErrNotPayable         = "not_payable"
	CheckoutErrEventStarted       = "event_started"
	CheckoutErrNotBuyer           = "not_buyer"
	CheckoutErrReservationExpired = "reservation_expired"
	CheckoutErrPaymentPending     = "payment_pending"
	CheckoutErrAlreadyPaid        = "already_paid"
	// CheckoutErrSellerUnavailable: la cuenta de Mercado Pago del vendedor no puede cobrar (desconectada, vencida o
	// rechazada). La reserva se libera.
	CheckoutErrSellerUnavailable = "seller_unavailable"
	// CheckoutErrPaymentsUnavailable: pagos sin configurar o Mercado Pago no responde. La reserva sigue.
	CheckoutErrPaymentsUnavailable = "payments_unavailable"
)

// TransferCheckoutError es un rechazo de reservar o pagar con su código. Kind es el error genérico equivalente
// (ErrTransferNotFound, ErrTransferForbidden…), así errors.Is sigue andando con los manejos de error de antes.
type TransferCheckoutError struct {
	Code    string
	Message string
	Kind    error
}

func (e *TransferCheckoutError) Error() string { return e.Message }

func (e *TransferCheckoutError) Unwrap() error { return e.Kind }

func checkoutError(kind error, code, message string) error {
	return &TransferCheckoutError{Code: code, Message: message, Kind: kind}
}

// CheckoutErrorCode devuelve el código de un rechazo de reservar o pagar, o "" si err no es uno.
func CheckoutErrorCode(err error) string {
	var checkoutErr *TransferCheckoutError
	if errors.As(err, &checkoutErr) {
		return checkoutErr.Code
	}
	return ""
}

// Rechazos de reservar y pagar (todos *TransferCheckoutError).
var (
	ErrCheckoutNotFound     = checkoutError(ErrTransferNotFound, CheckoutErrNotFound, "La entrada no existe")
	ErrCheckoutOwn          = checkoutError(ErrTransferInvalidInput, CheckoutErrOwnTransfer, "No podés comprar tu propia entrada")
	ErrCheckoutNotAvailable = checkoutError(ErrTransferInvalidTransition, CheckoutErrNotAvailable, "Esta entrada ya no está disponible")
	ErrCheckoutNotPayable   = checkoutError(ErrTransferInvalidTransition, CheckoutErrNotPayable, "Esta entrada no se puede comprar con Mercado Pago")
	ErrCheckoutEventStarted = checkoutError(ErrTransferInvalidTransition, CheckoutErrEventStarted, "El evento ya empezó")
	ErrCheckoutNotBuyer     = checkoutError(ErrTransferForbidden, CheckoutErrNotBuyer, "Esta entrada está reservada para otra persona")
	ErrCheckoutExpired      = checkoutError(ErrTransferInvalidTransition, CheckoutErrReservationExpired, "Tu reserva venció. Volvé a reservar la entrada")
	ErrCheckoutPending      = checkoutError(ErrTransferInvalidTransition, CheckoutErrPaymentPending, "Ya hay un pago en proceso para esta entrada")
	ErrCheckoutPaid         = checkoutError(ErrTransferInvalidTransition, CheckoutErrAlreadyPaid, "Esta entrada ya está paga")
)

// CheckoutSellerUnavailableError: la cuenta del vendedor no puede cobrar. La reserva se libera.
func CheckoutSellerUnavailableError() error {
	return checkoutError(ErrTransferInvalidTransition, CheckoutErrSellerUnavailable,
		"El vendedor no puede cobrar en este momento. Liberamos la reserva")
}

// CheckoutPaymentsUnavailableError: pagos sin configurar (cause es ErrPaymentsNotConfigured) o Mercado Pago caído.
func CheckoutPaymentsUnavailableError() error {
	return checkoutError(ErrPaymentsNotConfigured, CheckoutErrPaymentsUnavailable,
		"Los pagos no están disponibles en este momento. Probá de nuevo en unos minutos")
}

// TransferPayable dice si la transferencia tiene lo que hace falta para cobrar con split: las publicadas antes de B5
// no tienen moneda ni cargo de servicio.
func TransferPayable(t *Transfer) bool {
	return t != nil && t.Currency != nil && t.ServiceFee != nil && t.PriceAgreed > 0 &&
		(*t.Currency == TransferCurrencyUYU || *t.Currency == TransferCurrencyUSD)
}

// ReservationActive: la transferencia está reservada y la reserva no venció.
func ReservationActive(t *Transfer, now time.Time) bool {
	return t != nil && t.Status == TransferStatusReserved && t.ReservedUntil != nil && now.Before(*t.ReservedUntil)
}

// CheckReserve valida que buyerID pueda reservar la transferencia ahora. Devuelve (true, nil) si ya la tiene
// reservada él (reservar de nuevo no hace nada).
func CheckReserve(t *Transfer, buyerID string, now time.Time) (alreadyMine bool, err error) {
	if t == nil {
		return false, ErrCheckoutNotFound
	}
	if t.SellerID == buyerID {
		return false, ErrCheckoutOwn
	}
	if ReservationActive(t, now) {
		if t.BuyerID != nil && *t.BuyerID == buyerID {
			return true, nil
		}
		return false, ErrCheckoutNotAvailable
	}
	// Disponible, o reservada con la reserva vencida (todavía no la liberó el trabajo de B9).
	if t.Status != TransferStatusAvailable && t.Status != TransferStatusReserved {
		return false, ErrCheckoutNotAvailable
	}
	if !TransferPayable(t) {
		return false, ErrCheckoutNotPayable
	}
	return false, nil
}

// CheckReserveEvent: no se reserva una entrada de un evento que ya empezó (evento nil = no se pudo leer, no se frena).
func CheckReserveEvent(event *Event, now time.Time) error {
	if event != nil && !event.StartsAt().After(now) {
		return ErrCheckoutEventStarted
	}
	return nil
}

// CheckPay valida que buyerID pueda pagar la transferencia ahora: reservada por él y sin vencer.
func CheckPay(t *Transfer, buyerID string, now time.Time) error {
	if t == nil {
		return ErrCheckoutNotFound
	}
	isBuyer := t.BuyerID != nil && *t.BuyerID == buyerID
	switch t.Status {
	case TransferStatusReserved:
		if !isBuyer {
			return ErrCheckoutNotBuyer
		}
		if !ReservationActive(t, now) {
			return ErrCheckoutExpired
		}
	case TransferStatusAvailable:
		if t.SellerID == buyerID {
			return ErrCheckoutOwn
		}
		// Sin reserva (o la liberó el trabajo de B9): hay que reservar primero.
		return ErrCheckoutExpired
	case TransferStatusPaymentPending:
		if !isBuyer {
			return ErrCheckoutNotBuyer
		}
		return ErrCheckoutPending
	case TransferStatusPaid, TransferStatusTicketSent, TransferStatusCompleted, TransferStatusDisputed:
		if !isBuyer {
			return ErrCheckoutNotBuyer
		}
		return ErrCheckoutPaid
	default:
		if !isBuyer {
			return ErrCheckoutNotBuyer
		}
		return ErrCheckoutNotAvailable
	}
	if !TransferPayable(t) {
		return ErrCheckoutNotPayable
	}
	return nil
}

// TransferCheckoutIdempotencyKey: un intento de pago por reserva. Tocar "Pagar" dos veces en la misma reserva
// devuelve el mismo checkout; una reserva nueva crea otro.
func TransferCheckoutIdempotencyKey(t *Transfer) string {
	key := "transfer-checkout:" + t.ID
	if t.ReservedUntil != nil {
		key += ":" + t.ReservedUntil.UTC().Format("20060102T150405.000000000Z")
	}
	return key
}

// TransferCheckoutResult es la respuesta de pagar: la página de pago de Mercado Pago (se abre fuera de la WebView),
// hasta cuándo sirve y cuánto paga el comprador.
type TransferCheckoutResult struct {
	InitPoint string    `json:"init_point"`
	ExpiresAt time.Time `json:"expires_at"`
	Total     float64   `json:"total"`
	Currency  string    `json:"currency"`
}
