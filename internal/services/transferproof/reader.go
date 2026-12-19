package transferproof

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/generative-ai-go/genai"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/services/ai"
)

// geminiProofModel lee la compra del comprobante.
const geminiProofModel = "gemini-2.5-flash"

// Verifier revisa el comprobante al publicar: primero otra vez la autenticidad (los comprobantes subidos antes de
// estas reglas no pasaron por ella) y después lee la compra con Gemini. Cumple services.TransferProofReader.
type Verifier struct {
	checker *Checker
	gemini  *ai.GeminiClient
}

// NewVerifier arma el lector. Con gemini sin configurar, ReadProof devuelve ai.ErrGeminiNotConfigured (y publicar
// responde proof_check_unavailable: falla cerrado).
func NewVerifier(checker *Checker, gemini *ai.GeminiClient) *Verifier {
	return &Verifier{checker: checker, gemini: gemini}
}

// ReadProof devuelve lo que dice el comprobante. Los rechazos del archivo vienen como *domain.TransferPublishError;
// cualquier otro error es que no se pudo leer ahora.
func (v *Verifier) ReadProof(ctx context.Context, proof domain.TransferProofDocument, expected domain.TransferProofExpectation) (*domain.TransferProofReading, error) {
	format, _, err := v.checker.Check(ctx, proof.Data)
	if err != nil {
		return nil, err
	}
	if format != proof.Format {
		return nil, domain.ProofScreenshotError()
	}
	if !v.gemini.Configured() {
		return nil, ai.ErrGeminiNotConfigured
	}
	var content genai.Part
	switch format {
	case domain.TransferProofPDF:
		content = genai.Blob{MIMEType: "application/pdf", Data: proof.Data}
	case domain.TransferProofEML:
		text, err := MailText(proof.Data)
		if err != nil {
			return nil, fmt.Errorf("reading proof mail: %w", err)
		}
		content = genai.Text("Mail de la compra:\n\n" + text)
	default:
		return nil, domain.ProofScreenshotError()
	}

	model, err := v.gemini.Model(geminiProofModel)
	if err != nil {
		return nil, err
	}
	model.SetTemperature(0)
	model.ResponseMIMEType = "application/json"
	model.ResponseSchema = proofSchema()
	model.SystemInstruction = &genai.Content{Parts: []genai.Part{genai.Text(proofPrompt(expected))}}

	resp, err := model.GenerateContent(ctx, content, genai.Text("Leé el comprobante y devolvé el JSON."))
	if err != nil {
		return nil, fmt.Errorf("gemini proof reading: %w", err)
	}
	return parseProofResponse(resp)
}

func parseProofResponse(resp *genai.GenerateContentResponse) (*domain.TransferProofReading, error) {
	if resp == nil || len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil {
		return nil, errors.New("gemini proof reading: respuesta vacía")
	}
	var text strings.Builder
	for _, part := range resp.Candidates[0].Content.Parts {
		if t, ok := part.(genai.Text); ok {
			text.WriteString(string(t))
		}
	}
	return decodeProofReading(text.String())
}

// decodeProofReading interpreta el JSON de Gemini (tolera que venga envuelto en texto).
func decodeProofReading(raw string) (*domain.TransferProofReading, error) {
	start, end := strings.Index(raw, "{"), strings.LastIndex(raw, "}")
	if start < 0 || end < start {
		return nil, errors.New("gemini proof reading: sin JSON")
	}
	var reading domain.TransferProofReading
	if err := json.Unmarshal([]byte(raw[start:end+1]), &reading); err != nil {
		return nil, fmt.Errorf("gemini proof reading: JSON inválido: %w", err)
	}
	return &reading, nil
}

func proofSchema() *genai.Schema {
	return &genai.Schema{
		Type: genai.TypeObject,
		Properties: map[string]*genai.Schema{
			"is_purchase_proof": {Type: genai.TypeBoolean, Description: "true si es un comprobante o entrada de una compra hecha en una ticketera"},
			"event_matches":     {Type: genai.TypeBoolean, Description: "true si la compra es del evento esperado (nombre y fecha)"},
			"tier_name":         {Type: genai.TypeString, Description: "nombre de la tanda, lote o tipo de entrada tal como figura"},
			"tier_matches":      {Type: genai.TypeBoolean, Description: "true si la tanda comprada es la tanda esperada"},
			"unit_price":        {Type: genai.TypeNumber, Description: "precio de UNA entrada, sin cargos de servicio ni de la ticketera"},
			"currency":          {Type: genai.TypeString, Description: "UYU, USD u otro código ISO 4217"},
			"quantity":          {Type: genai.TypeInteger, Description: "cantidad de entradas compradas"},
			"order_id":          {Type: genai.TypeString, Description: "número de orden o de compra; vacío si no figura"},
		},
		Required: []string{"is_purchase_proof", "event_matches", "tier_name", "tier_matches", "unit_price", "currency", "quantity", "order_id"},
	}
}

// proofPrompt arma las instrucciones con el evento y la tanda esperados.
func proofPrompt(expected domain.TransferProofExpectation) string {
	date := "sin fecha"
	if !expected.EventDate.IsZero() {
		date = expected.EventDate.In(montevideo()).Format("2006-01-02 15:04") + " (hora de Uruguay)"
	}
	return fmt.Sprintf(`Sos un verificador de comprobantes de compra de entradas para eventos en Uruguay.
Te paso el comprobante original que mandó una ticketera (PDF o el texto del mail de la compra).

Datos esperados:
- Evento: %q
- Fecha del evento: %s
- Tanda (tipo de entrada) elegida: %q
- Moneda de la tanda: %s

Reglas:
1. is_purchase_proof: true solo si es un comprobante, ticket o confirmación de una compra en una ticketera. Una captura de una página, una lista de precios, una reserva sin pagar o un documento que no es de compra es false.
2. event_matches: true si el comprobante es de ese evento (el nombre puede variar un poco: mayúsculas, abreviaturas, el nombre del lugar o del artista). Si es de otra fecha u otro evento, false.
3. tier_name: el nombre de la tanda, lote o tipo de entrada tal como figura. tier_matches: true si es la tanda esperada (aceptá variaciones como "Lote 2" y "General - Lote 2"; no aceptes otra tanda, VIP por General ni al revés).
4. unit_price: el precio de UNA entrada de esa tanda, SIN cargos de servicio, de la ticketera ni de envío. Si el comprobante solo muestra el total de varias entradas iguales, dividilo por la cantidad. Número sin símbolos ni separadores de miles. 0 si no figura.
5. currency: "UYU" para pesos uruguayos ($, $U, UYU), "USD" para dólares (US$, U$S, USD); otro código ISO si es otra moneda.
6. quantity: cuántas entradas se compraron (1 si no figura). order_id: el número de orden o compra, vacío si no figura.
7. No inventes datos: si algo no figura, poné false, 0 o "".`, expected.EventTitle, date, expected.TierName, expected.Currency)
}

func montevideo() *time.Location {
	if loc, err := time.LoadLocation("America/Montevideo"); err == nil {
		return loc
	}
	return time.FixedZone("UYT", -3*3600)
}
