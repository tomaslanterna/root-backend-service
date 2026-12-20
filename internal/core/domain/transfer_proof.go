package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Comprobante de compra de una entrada que se publica para transferir. Solo se acepta el original de la ticketera:
// el PDF tal cual lo mandó o el mail de la compra (.eml, con su firma DKIM). La autenticidad del archivo se revisa al
// subirlo (y otra vez al publicar); al publicar además se lee la compra (evento, tanda, precio) y se compara con la
// tanda elegida. Las reglas de la comparación viven acá, sin Gemini, para probarlas con tablas.

// Formatos (extensión guardada en S3) del comprobante. Las imágenes solo valen para las ticketeras de
// TransferScreenshotTicketeras y quedan "sin verificar".
const (
	TransferProofPDF  = "pdf"
	TransferProofEML  = "eml"
	TransferProofJPG  = "jpg"
	TransferProofPNG  = "png"
	TransferProofWEBP = "webp"
)

// IsTransferProofImage dice si el formato es una captura.
func IsTransferProofImage(format string) bool {
	return format == TransferProofJPG || format == TransferProofPNG || format == TransferProofWEBP
}

// DefaultTransferScreenshotTicketeras son las ticketeras que no dan comprobante, solo una captura de su app
// (Entraste). Se cambian con TRANSFER_PROOF_SCREENSHOT_TICKETERAS.
var DefaultTransferScreenshotTicketeras = []string{"entraste"}

// TransferScreenshotTicketeras interpreta TRANSFER_PROOF_SCREENSHOT_TICKETERAS (slugs separados por coma). Vacío deja
// la lista por defecto.
func TransferScreenshotTicketeras(raw string) []string {
	var list []string
	for _, item := range strings.Split(raw, ",") {
		if item = strings.ToLower(strings.TrimSpace(item)); item != "" {
			list = append(list, item)
		}
	}
	if len(list) == 0 {
		return append([]string(nil), DefaultTransferScreenshotTicketeras...)
	}
	return list
}

// AcceptsScreenshotProof dice si la ticketera está en la lista de las que solo dan una captura.
func AcceptsScreenshotProof(list []string, ticketera string) bool {
	ticketera = strings.ToLower(strings.TrimSpace(ticketera))
	return ticketera != "" && containsFold(list, ticketera)
}

// ticketeraNames son los nombres con los que aparecen las ticketeras conocidas en sus comprobantes.
var ticketeraNames = map[string]string{
	"tickantel": "Tickantel", "redtickets": "RedTickets", "passline": "Passline", "venti": "Venti", "entraste": "Entraste",
}

// TicketeraDisplayName da el nombre de la ticketera a partir de su slug ("redtickets" → "RedTickets").
func TicketeraDisplayName(slug string) string {
	slug = strings.ToLower(strings.TrimSpace(slug))
	if name, ok := ticketeraNames[slug]; ok {
		return name
	}
	return slug
}

// TransferProofVerified dice si el comprobante guardado es un original verificado (PDF o mail) o una captura sin
// verificar. nil si no hay comprobante.
func TransferProofVerified(key *string) *bool {
	if key == nil || strings.TrimSpace(*key) == "" {
		return nil
	}
	format := TransferProofFormatFromKey(*key)
	verified := format == TransferProofPDF || format == TransferProofEML
	return &verified
}

// FillProofVerified completa ProofVerified a partir de la clave del comprobante.
func (t *Transfer) FillProofVerified() {
	if t != nil {
		t.ProofVerified = TransferProofVerified(t.ProofFileKey)
	}
}

// MaxTransferProofBytes es lo máximo que pesa un comprobante.
const MaxTransferProofBytes = 10 << 20

// Códigos de los rechazos del comprobante (se suman a los de transfer_publish.go).
const (
	PublishErrProofNotOriginal       = "proof_not_original"
	PublishErrProofTicketeraMismatch = "proof_ticketera_mismatch"
	PublishErrProofUnreadable        = "proof_unreadable"
	PublishErrProofEventMismatch     = "proof_event_mismatch"
	PublishErrProofTierMismatch      = "proof_tier_mismatch"
	PublishErrProofPriceMismatch     = "proof_price_mismatch"
	PublishErrProofCheckUnavailable  = "proof_check_unavailable"
	proofScreenshotMessage           = "Subí el PDF o el mail original de la ticketera: capturas y fotos no sirven"
	proofEditedPDFMessage            = "Ese PDF fue editado o no es el original de la ticketera. Subí el PDF tal cual te llegó, sin abrirlo en otro programa"
	proofUnverifiedMailMessage       = "No pudimos comprobar que ese mail sea el original de la ticketera. Descargalo como .eml desde tu correo, sin reenviarlo, y subilo"
	proofPersonalMailMessage         = "Ese mail no lo mandó la ticketera: subí el mail original de la compra, no uno reenviado"
	proofSenderNotAllowedMailMessage = "Ese mail no viene de una ticketera que aceptemos por ahora"
	proofCheckUnavailableMessage     = "No pudimos revisar el comprobante ahora. Probá de nuevo en un rato."
)

// ProofScreenshotError: llegó una foto, una captura o un archivo que no es PDF ni mail.
func ProofScreenshotError() error {
	return publishError(PublishErrProofNotOriginal, proofScreenshotMessage)
}

// ProofEditedPDFError: el PDF pasó por un editor, se imprimió de nuevo o tiene cambios agregados.
func ProofEditedPDFError() error {
	return publishError(PublishErrProofNotOriginal, proofEditedPDFMessage)
}

// ProofUnverifiedMailError: el mail no tiene una firma DKIM válida del dominio que lo manda.
func ProofUnverifiedMailError() error {
	return publishError(PublishErrProofNotOriginal, proofUnverifiedMailMessage)
}

// ProofPersonalMailError: el mail viene de un correo personal (un reenvío o un mail armado a mano).
func ProofPersonalMailError() error {
	return publishError(PublishErrProofNotOriginal, proofPersonalMailMessage)
}

// ProofSenderNotAllowedError: el mail está firmado pero no es de una ticketera de TRANSFER_PROOF_SENDER_DOMAINS.
func ProofSenderNotAllowedError() error {
	return publishError(PublishErrProofNotOriginal, proofSenderNotAllowedMailMessage)
}

// ProofCheckUnavailableError: no se pudo revisar (Gemini o DNS caídos, sin configurar, timeout). Falla cerrado: no
// se publica, y el handler responde 503.
func ProofCheckUnavailableError() error {
	return publishError(PublishErrProofCheckUnavailable, proofCheckUnavailableMessage)
}

// TransferProofFormatFromKey devuelve el formato ("pdf", "eml", "jpg", "png" o "webp") según la clave guardada, o ""
// si no es ninguno.
func TransferProofFormatFromKey(key string) string {
	for _, format := range []string{TransferProofPDF, TransferProofEML, TransferProofJPG, TransferProofPNG, TransferProofWEBP} {
		if strings.HasSuffix(key, "."+format) {
			return format
		}
	}
	return ""
}

// TransferProofDocument es el comprobante bajado del almacenamiento.
type TransferProofDocument struct {
	Format string // TransferProofPDF, TransferProofEML o una imagen (TransferProofJPG/PNG/WEBP)
	Data   []byte
}

// TransferProofExpectation es lo que tiene que decir el comprobante: el evento y la tanda que eligió el vendedor.
type TransferProofExpectation struct {
	EventTitle string
	EventDate  time.Time
	TierName   string
	FaceValue  float64
	Currency   string // UYU o USD
	Ticketera  string // slug de la ticketera elegida
}

// TransferProofReading es lo que se leyó del comprobante (salida estructurada de Gemini). No se guarda.
type TransferProofReading struct {
	IsPurchaseProof bool `json:"is_purchase_proof"`
	// TicketeraMatches es false solo si el comprobante es claramente de otra ticketera (si no lo dice, true).
	TicketeraMatches bool    `json:"ticketera_matches"`
	EventMatches     bool    `json:"event_matches"`
	TierName         string  `json:"tier_name"`
	TierMatches      bool    `json:"tier_matches"`
	UnitPrice        float64 `json:"unit_price"`
	Currency         string  `json:"currency"`
	Quantity         int     `json:"quantity"`
	OrderID          string  `json:"order_id"`
}

// ProofPriceTolerance es lo que puede diferir el precio leído del de la tanda: max(1 unidad, 1 %).
func ProofPriceTolerance(faceValue float64) float64 {
	return math.Max(1, math.Abs(faceValue)*0.01)
}

// CheckProofReading compara lo leído con la tanda elegida. nil si coincide.
func CheckProofReading(reading TransferProofReading, expected TransferProofExpectation) error {
	if !reading.IsPurchaseProof {
		return publishError(PublishErrProofUnreadable, "No pudimos leer la compra en ese archivo. Subí el comprobante de la ticketera donde se vea el evento, la tanda y el precio")
	}
	if !reading.TicketeraMatches {
		return publishError(PublishErrProofTicketeraMismatch, "El comprobante es de otra ticketera: elegí la ticketera donde compraste")
	}
	if !reading.EventMatches {
		return publishError(PublishErrProofEventMismatch, "El comprobante es de otro evento: subí el de "+strings.TrimSpace(expected.EventTitle))
	}
	if !reading.TierMatches {
		return publishError(PublishErrProofTierMismatch, "El comprobante es de otra tanda: elegí la tanda que dice tu entrada")
	}
	readCurrency := TicketCurrencyCode(reading.Currency)
	price := RoundMoney(reading.UnitPrice)
	if readCurrency != expected.Currency || math.IsNaN(price) || price <= 0 ||
		math.Abs(price-expected.FaceValue) > ProofPriceTolerance(expected.FaceValue) {
		readText := "un precio que no pudimos leer"
		if price > 0 && !math.IsNaN(price) && !math.IsInf(price, 0) {
			currency := readCurrency
			if currency == "" {
				currency = strings.ToUpper(strings.TrimSpace(reading.Currency))
			}
			readText = FormatMoney(price, currency)
		}
		return publishError(PublishErrProofPriceMismatch, fmt.Sprintf(
			"El comprobante dice %s por entrada y la tanda sale %s: tienen que coincidir",
			readText, FormatMoney(expected.FaceValue, expected.Currency)))
	}
	return nil
}

// FormatMoney escribe un monto como se lee en Uruguay: "$U 1.500", "US$ 45,50".
func FormatMoney(amount float64, currency string) string {
	symbol := currency
	switch currency {
	case TransferCurrencyUYU:
		symbol = "$U"
	case TransferCurrencyUSD:
		symbol = "US$"
	case "":
		symbol = "$"
	}
	amount = RoundMoney(amount)
	sign := ""
	if amount < 0 {
		sign, amount = "-", -amount
	}
	whole := int64(amount)
	cents := int64(math.Round((amount - float64(whole)) * 100))
	digits := strconv.FormatInt(whole, 10)
	var grouped strings.Builder
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			grouped.WriteByte('.')
		}
		grouped.WriteRune(d)
	}
	text := sign + grouped.String()
	if cents != 0 {
		text += fmt.Sprintf(",%02d", cents)
	}
	return strings.TrimSpace(symbol + " " + text)
}

// Tope por comprobante: cada publicación es una entrada, y con una misma compra no se pueden publicar más entradas de
// las que dice para esa tanda, sumando todas las cuentas (si otra persona sube el mismo comprobante, también cuenta).

// PublishErrProofQuantityUsed: ya se publicaron todas las entradas de esa compra en esa tanda.
const PublishErrProofQuantityUsed = "proof_quantity_used"

// ProofOrderKey identifica la compra: "order:<order_id normalizado>" si se leyó el número de orden, o
// "sha256:<hash del archivo>" si no. No lleva la ticketera: la elige el vendedor, y con elegir otra el mismo
// comprobante daba otra clave y pasaba el tope (19/12). Que dos ticketeras repitan un número de orden es raro, y en
// el peor caso frena una publicación legítima con un mensaje claro.
func ProofOrderKey(orderID string, file []byte) string {
	if order := normalizeOrderID(orderID); order != "" {
		return "order:" + order
	}
	sum := sha256.Sum256(file)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// normalizeOrderID: mayúsculas, sin espacios, guiones ni "#" ("ORD-86UGLEVB" → "ORD86UGLEVB").
func normalizeOrderID(orderID string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(orderID) {
		if unicode.IsSpace(r) || r == '-' || r == '#' || r == '‐' || r == '–' || r == '—' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ProofTierQuantity: cuántas entradas de la tanda tiene la compra; nunca menos de 1.
func ProofTierQuantity(quantity int) int {
	if quantity < 1 {
		return 1
	}
	return quantity
}

// ProofOrderSlotReleased dice si una transferencia ya no ocupa su lugar en la compra. Solo una cancelada (el vendedor
// la sacó, o se canceló antes de pagarse: CANCELLED solo se alcanza antes del pago) lo libera. Vendida, pagada,
// entregada, completada, en reclamo, reembolsada o con contracargo NO: la entrada ya se usó.
func ProofOrderSlotReleased(status TransferStatus) bool {
	return status == TransferStatusCancelled
}

// ProofOrderUse es una transferencia ya guardada con el mismo comprobante y la misma tanda.
type ProofOrderUse struct {
	SellerID string
	Status   TransferStatus
}

// CheckProofQuantity decide si se puede publicar otra entrada de la compra. quantity es lo que dice la compra para
// esa tanda (ProofTierQuantity).
func CheckProofQuantity(uses []ProofOrderUse, sellerID string, quantity int) error {
	quantity = ProofTierQuantity(quantity)
	counted, onlyOwn := 0, true
	for _, use := range uses {
		if ProofOrderSlotReleased(use.Status) {
			continue
		}
		counted++
		if use.SellerID != sellerID {
			onlyOwn = false
		}
	}
	if counted < quantity {
		return nil
	}
	return ProofQuantityUsedError(quantity, onlyOwn)
}

// ProofQuantityUsedError arma el rechazo. Si alguna de las publicadas es de otra cuenta no se dice de quién.
func ProofQuantityUsedError(quantity int, onlyOwn bool) error {
	if !onlyOwn {
		return publishError(PublishErrProofQuantityUsed, "Las entradas de esa compra ya están publicadas")
	}
	if quantity <= 1 {
		return publishError(PublishErrProofQuantityUsed, "Ya publicaste la entrada de esa compra")
	}
	return publishError(PublishErrProofQuantityUsed, fmt.Sprintf("Ya publicaste las %d entradas de esa compra", quantity))
}
