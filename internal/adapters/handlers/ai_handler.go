package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

type AIHandler struct{}

// maxEnhanceTextRunes es el largo máximo del texto a corregir (un post o una descripción).
const maxEnhanceTextRunes = 2000

// aiHTTPClient corta la llamada a Gemini si tarda: http.Post no tiene timeout.
var aiHTTPClient = &http.Client{Timeout: 20 * time.Second}

func NewAIHandler() *AIHandler {
	return &AIHandler{}
}

func (h *AIHandler) EnhanceText(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Text string `json:"text"`
	}

	// Sin tope, cualquier cuenta podía mandar megas de texto a Gemini (con nuestra clave) en cada pedido.
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondWithError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}
	if strings.TrimSpace(req.Text) == "" || utf8.RuneCountInString(req.Text) > maxEnhanceTextRunes {
		respondWithError(w, http.StatusBadRequest, "El texto tiene que tener entre 1 y 2000 caracteres")
		return
	}

	apiKey := os.Getenv("GEMINI_API_KEY")
	if apiKey == "" {
		respondWithError(w, http.StatusInternalServerError, "AI service not configured")
		return
	}

	// Prompt estricto para ortografía y gramática
	prompt := fmt.Sprintf(`Eres un asistente experto en redacción. 
Tu única tarea es corregir los errores ortográficos y gramaticales del siguiente texto, manteniendo exactamente el mismo tono, intención y estilo. 
NO agregues información extra, NO respondas a preguntas del texto, SOLO devuelve el texto corregido. Si el texto está perfecto, devuélvelo tal cual.

Texto a corregir:
"%s"`, req.Text)

	// Payload para Gemini API
	payloadBody := map[string]interface{}{
		"contents": []map[string]interface{}{
			{
				"parts": []map[string]interface{}{
					{"text": prompt},
				},
			},
		},
		"generationConfig": map[string]interface{}{
			"temperature": 0.2, // Baja temperatura para que no sea creativo
		},
	}

	jsonData, err := json.Marshal(payloadBody)
	if err != nil {
		respondWithError(w, http.StatusInternalServerError, "Error preparing AI request")
		return
	}

	apiURL := "https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:generateContent?key=" + apiKey
	resp, err := aiHTTPClient.Post(apiURL, "application/json", bytes.NewBuffer(jsonData))
	if err != nil {
		// El error de net/http incluye la URL, que lleva la API key: no se loguea entero.
		log.Printf("EnhanceText: no se pudo conectar con Gemini")
		respondWithError(w, http.StatusInternalServerError, "Error connecting to AI service")
		return
	}
	// Cerrar siempre el body, también cuando Gemini responde error (antes quedaba abierto).
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		log.Printf("EnhanceText: Gemini respondió %d: %s", resp.StatusCode, string(b))
		respondWithError(w, http.StatusInternalServerError, "Error from AI service")
		return
	}

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		respondWithInternalError(w, r, "Error reading AI response", err)
		return
	}
	var geminiResp struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}

	if err := json.Unmarshal(bodyBytes, &geminiResp); err != nil {
		respondWithError(w, http.StatusInternalServerError, "Error parsing AI response")
		return
	}

	enhanced := req.Text
	if len(geminiResp.Candidates) > 0 && len(geminiResp.Candidates[0].Content.Parts) > 0 {
		enhanced = strings.TrimSpace(geminiResp.Candidates[0].Content.Parts[0].Text)
		// Quitar comillas si la IA las agregó
		enhanced = strings.TrimPrefix(enhanced, "\"")
		enhanced = strings.TrimSuffix(enhanced, "\"")
	}

	respondWithJSON(w, http.StatusOK, map[string]string{
		"enhanced_text": enhanced,
	})
}
