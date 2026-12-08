package eventimport

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"google.golang.org/genai"
)

// Classifier tells electronic-music events apart from the rest of what a ticket
// seller lists (plays, football, reggaeton nights).
type Classifier interface {
	Electronic(ctx context.Context, listings []Listing) ([]bool, error)
}

// GeminiClassifier asks Gemini, in batches, which listings are electronic-music
// events. It only sees what the ticket seller publishes about each event.
type GeminiClassifier struct{ D *GeminiDiscoverer }

const classifyBatch = 40

func (g GeminiClassifier) Electronic(ctx context.Context, listings []Listing) ([]bool, error) {
	out := make([]bool, len(listings))
	for start := 0; start < len(listings); start += classifyBatch {
		end := min(start+classifyBatch, len(listings))
		picked, err := g.batch(ctx, listings[start:end])
		if err != nil {
			return nil, err
		}
		for _, n := range picked {
			if n >= 1 && n <= end-start {
				out[start+n-1] = true
			}
		}
	}
	return out, nil
}

func (g GeminiClassifier) batch(ctx context.Context, listings []Listing) ([]int, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var list strings.Builder
	for i, l := range listings {
		fmt.Fprintf(&list, "%d. %s | lugar: %s | categoría: %s | line-up: %s | %s\n", i+1, l.Title, l.VenueName,
			firstNonEmpty(l.Category, "—"), firstNonEmpty(strings.Join(l.Lineup, ", "), "—"), clean(l.Description, 240))
	}
	prompt := `Estos son eventos publicados en ticketeras de Uruguay. Devolvé los números de los que son fiestas o eventos de música electrónica (techno, house, tech house, melodic, progressive, trance, drum and bass, afro house, sets de DJs electrónicos, festivales electrónicos).
No incluyas obras de teatro, deportes, recitales de rock/pop/folklore/tango, ni fiestas solo de reggaetón, cumbia o cachengue. Si una fiesta tiene una pista electrónica además de otra, incluila. Ante la duda, no la incluyas.

` + list.String()
	resp, err := generate(ctx, g.D.Client, g.D.Model, prompt, &genai.GenerateContentConfig{
		ResponseMIMEType: "application/json",
		ResponseSchema:   &genai.Schema{Type: genai.TypeArray, Items: &genai.Schema{Type: genai.TypeInteger}},
		Temperature:      genai.Ptr[float32](0),
	})
	if err != nil {
		return nil, fmt.Errorf("clasificando con Gemini: %w", err)
	}
	var picked []int
	if err := json.Unmarshal([]byte(resp.Text()), &picked); err != nil {
		return nil, fmt.Errorf("JSON inválido de Gemini al clasificar: %w", err)
	}
	return picked, nil
}
