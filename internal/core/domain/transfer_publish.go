package domain

import (
	"errors"
	"math"
	"regexp"
	"strings"
	"time"
)

// Publicar una entrada para transferir (B5 del plan de transferencias con Mercado Pago Split). Las reglas viven
// acá, sin base ni HTTP, para probarlas con tablas: el servicio solo junta el evento, la cuenta de cobro y el tope.

// Valores por defecto mientras no estén las decisiones de producto (N7 del plan). Se cambian con variables de
// entorno (ver services.TransferPublishRulesFromEnv).
const (
	DefaultTransferServiceFeePercent = 15.0
	DefaultTransferMaxOpenPerEvent   = 4
)

// TransferPublishRules son las reglas configurables de publicación.
type TransferPublishRules struct {
	// ServiceFeePercent: cargo de servicio que paga el comprador, en % del precio de la entrada.
	ServiceFeePercent float64
	// MaxOpenPerEvent: cuántas transferencias sin cerrar puede tener una persona en un mismo evento.
	MaxOpenPerEvent int
	// Ticketeras: si no está vacía, solo se aceptan estas (slugs). Vacía acepta cualquier slug válido.
	Ticketeras []string
	// ScreenshotTicketeras: ticketeras que no dan comprobante, solo una captura de su app. Para estas se acepta una
	// imagen como comprobante (sin verificar). Ver TransferScreenshotTicketeras.
	ScreenshotTicketeras []string
}

// DefaultTransferPublishRules son las reglas sin configurar.
func DefaultTransferPublishRules() TransferPublishRules {
	return TransferPublishRules{
		ServiceFeePercent:    DefaultTransferServiceFeePercent,
		MaxOpenPerEvent:      DefaultTransferMaxOpenPerEvent,
		ScreenshotTicketeras: TransferScreenshotTicketeras(""),
	}
}

// PublishTransferInput es lo que manda el vendedor. La identidad sale de la sesión.
type PublishTransferInput struct {
	EventID        string  `json:"event_id"`
	TicketTierName string  `json:"ticket_tier_name"`
	Price          float64 `json:"price"`
	Ticketera      string  `json:"ticketera"`
	DeliveryMethod string  `json:"delivery_method"`
	ProofFileKey   string  `json:"proof_file_key"`
}

// Códigos estables de los rechazos al publicar; la web arma el texto con el código.
const (
	PublishErrInvalidRequest       = "invalid_request"
	PublishErrPaymentAccount       = "payment_account_required"
	PublishErrPaymentReconnect     = "payment_account_reconnect"
	PublishErrPaymentCountry       = "payment_account_country"
	PublishErrEventNotFound        = "event_not_found"
	PublishErrEventStarted         = "event_started"
	PublishErrEventCountry         = "event_not_uruguay"
	PublishErrTierNotFound         = "tier_not_found"
	PublishErrTierWithoutPrice     = "tier_without_price"
	PublishErrCurrencyUnsupported  = "currency_unsupported"
	PublishErrPriceAboveFaceValue  = "price_above_face_value"
	PublishErrTicketeraUnsupported = "ticketera_unsupported"
	PublishErrProofRequired        = "proof_required"
	PublishErrLimitReached         = "publish_limit"
)

// TransferPublishError es un rechazo de la publicación con su código. errors.Is(err, ErrTransferInvalidInput) da
// true, así los manejos de error viejos lo siguen tratando como dato inválido.
type TransferPublishError struct {
	Code    string
	Message string
}

func (e *TransferPublishError) Error() string { return e.Message }

func (e *TransferPublishError) Is(target error) bool { return target == ErrTransferInvalidInput }

func publishError(code, message string) error {
	return &TransferPublishError{Code: code, Message: message}
}

// PublishErrorCode devuelve el código de un rechazo de publicación, o "" si err no es uno.
func PublishErrorCode(err error) string {
	var publishErr *TransferPublishError
	if errors.As(err, &publishErr) {
		return publishErr.Code
	}
	return ""
}

var (
	ticketeraSlug  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)
	uuidLike       = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	proofExtension = regexp.MustCompile(`^[0-9a-f-]{36}\.(pdf|eml|jpg|png|webp)$`)
)

// TransferProofPrefix es la carpeta privada (S3) de los comprobantes de un vendedor. Un comprobante de otra
// persona no se puede usar para publicar.
func TransferProofPrefix(sellerID string) string {
	return "transfers/proofs/" + sellerID + "/"
}

// NormalizePublishInput limpia el pedido y valida su forma (sin mirar el evento ni la cuenta).
func NormalizePublishInput(in PublishTransferInput, sellerID string, rules TransferPublishRules) (PublishTransferInput, error) {
	in.EventID = strings.TrimSpace(in.EventID)
	in.TicketTierName = strings.TrimSpace(in.TicketTierName)
	in.Ticketera = strings.ToLower(strings.TrimSpace(in.Ticketera))
	in.DeliveryMethod = strings.ToLower(strings.TrimSpace(in.DeliveryMethod))
	in.ProofFileKey = strings.TrimLeft(strings.TrimSpace(in.ProofFileKey), "/")

	switch {
	case !uuidLike.MatchString(in.EventID):
		return in, publishError(PublishErrInvalidRequest, "Elegí el evento")
	case in.TicketTierName == "" || len(in.TicketTierName) > 200:
		return in, publishError(PublishErrInvalidRequest, "Elegí la tanda de tu entrada")
	case math.IsNaN(in.Price) || math.IsInf(in.Price, 0) || in.Price <= 0:
		return in, publishError(PublishErrInvalidRequest, "Poné un precio mayor que cero")
	case in.DeliveryMethod != TransferDeliveryNominal && in.DeliveryMethod != TransferDeliveryFile:
		return in, publishError(PublishErrInvalidRequest, "Elegí cómo vas a entregar la entrada")
	case !ticketeraSlug.MatchString(in.Ticketera):
		return in, publishError(PublishErrInvalidRequest, "Elegí la ticketera")
	}
	if len(rules.Ticketeras) > 0 && !containsFold(rules.Ticketeras, in.Ticketera) {
		return in, publishError(PublishErrTicketeraUnsupported, "Por ahora no se pueden transferir entradas de esa ticketera")
	}
	prefix := TransferProofPrefix(sellerID)
	if in.ProofFileKey == "" || !strings.HasPrefix(in.ProofFileKey, prefix) ||
		!proofExtension.MatchString(strings.TrimPrefix(in.ProofFileKey, prefix)) {
		return in, publishError(PublishErrProofRequired, "Subí el comprobante de compra de la entrada")
	}
	// Una captura solo vale para las ticketeras que no dan otro comprobante.
	if IsTransferProofImage(TransferProofFormatFromKey(in.ProofFileKey)) && !containsFold(rules.ScreenshotTicketeras, in.Ticketera) {
		return in, ProofScreenshotError()
	}
	in.Price = RoundMoney(in.Price)
	return in, nil
}

// PublishedTicket es lo que se toma del evento para la transferencia.
type PublishedTicket struct {
	TierName  string
	FaceValue float64
	Currency  string
}

// CheckPublishEvent aplica las reglas del evento: existe, no empezó, es de Uruguay, la tanda existe con precio en
// UYU o USD y el precio pedido no la supera.
func CheckPublishEvent(event *Event, in PublishTransferInput, now time.Time) (PublishedTicket, error) {
	if event == nil {
		return PublishedTicket{}, publishError(PublishErrEventNotFound, "El evento no existe")
	}
	if !event.StartsAt().After(now) {
		return PublishedTicket{}, publishError(PublishErrEventStarted, "El evento ya empezó: no se pueden publicar entradas")
	}
	country := DefaultEventCountry
	if event.Country != nil && strings.TrimSpace(*event.Country) != "" {
		country = strings.ToUpper(strings.TrimSpace(*event.Country))
	}
	if country != CountryUruguay {
		return PublishedTicket{}, publishError(PublishErrEventCountry, "Por ahora solo se pueden transferir entradas de eventos en Uruguay")
	}

	var tier *TicketTier
	for i := range event.TicketTiers {
		if strings.EqualFold(strings.TrimSpace(event.TicketTiers[i].Name), in.TicketTierName) {
			tier = &event.TicketTiers[i]
			break
		}
	}
	if tier == nil || IsCourtesyTier(tier.Name) {
		return PublishedTicket{}, publishError(PublishErrTierNotFound, "Esa tanda no está en el evento")
	}
	if tier.Price == nil || *tier.Price <= 0 || IsExchangeTier(tier.Name) {
		return PublishedTicket{}, publishError(PublishErrTierWithoutPrice, "Esa tanda no tiene un precio publicado: no se puede transferir")
	}
	currency := TicketCurrencyCode(tier.Currency)
	if raw := strings.TrimSpace(tier.Currency); currency == "" && (raw == "" || raw == "$") {
		currency = CountryCurrency(country) // "$" (o nada) en un evento de Uruguay son pesos uruguayos
	}
	if currency != TransferCurrencyUYU && currency != TransferCurrencyUSD {
		return PublishedTicket{}, publishError(PublishErrCurrencyUnsupported, "La tanda no está en pesos uruguayos ni en dólares")
	}
	faceValue := RoundMoney(*tier.Price)
	if in.Price > faceValue {
		return PublishedTicket{}, publishError(PublishErrPriceAboveFaceValue, "El precio no puede superar lo que salió la entrada")
	}
	return PublishedTicket{TierName: strings.TrimSpace(tier.Name), FaceValue: faceValue, Currency: currency}, nil
}

// CheckPublishAccount: el vendedor tiene que tener conectada una cuenta de Mercado Pago de Uruguay. Una cuenta
// vencida se puede volver a conectar; el token que vence se renueva al cobrar (B6), no acá.
func CheckPublishAccount(account *PaymentAccount) error {
	if account == nil || account.Status == PaymentAccountRevoked {
		return publishError(PublishErrPaymentAccount, "Conectá tu cuenta de Mercado Pago para vender")
	}
	if account.Status != PaymentAccountActive {
		return publishError(PublishErrPaymentReconnect, "Volvé a conectar tu cuenta de Mercado Pago")
	}
	if !strings.EqualFold(strings.TrimSpace(account.Country), CountryUruguay) {
		return publishError(PublishErrPaymentCountry, "Tu cuenta de Mercado Pago tiene que ser de Uruguay")
	}
	return nil
}

// PublishLimitError es el rechazo por llegar al tope de publicaciones en el evento.
func PublishLimitError() error {
	return publishError(PublishErrLimitReached, "Ya tenés el máximo de entradas publicadas para este evento")
}

// TransferServiceFee es el cargo de servicio que paga el comprador sobre el precio, redondeado al centésimo.
func TransferServiceFee(price, percent float64) float64 {
	if price <= 0 || percent <= 0 {
		return 0
	}
	return RoundMoney(price * percent / 100)
}

// RoundMoney redondea al centésimo (los montos de Mercado Pago van con dos decimales).
func RoundMoney(v float64) float64 {
	return math.Round(v*100) / 100
}

func containsFold(list []string, value string) bool {
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item), value) {
			return true
		}
	}
	return false
}
