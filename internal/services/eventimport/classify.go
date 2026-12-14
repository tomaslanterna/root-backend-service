package eventimport

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"google.golang.org/genai"
)

// Classifier settles the events the genre filter can't decide by their words
// (genre.go). It answers, for each one, whether it is an electronic-music
// event and how sure it is; only answers at or above MinGeminiConfidence count.
type Classifier interface {
	Classify(ctx context.Context, events []GenreInput) ([]GenreVerdict, error)
}

// GeminiClassifier asks Gemini, in batches. It only sees what the site or the
// search published about each event.
type GeminiClassifier struct{ D *GeminiDiscoverer }

const classifyBatch = 40

func (g GeminiClassifier) Classify(ctx context.Context, events []GenreInput) ([]GenreVerdict, error) {
	out := make([]GenreVerdict, len(events))
	for start := 0; start < len(events); start += classifyBatch {
		end := min(start+classifyBatch, len(events))
		answers, err := g.batch(ctx, events[start:end])
		if err != nil {
			return nil, err
		}
		for _, a := range answers {
			if a.N >= 1 && a.N <= end-start {
				out[start+a.N-1] = GenreVerdict{Electronic: a.Electronic, Confidence: a.Confidence, Reason: clean(a.Reason, 160)}
			}
		}
	}
	return out, nil
}

type classifyAnswer struct {
	N          int    `json:"n"`
	Electronic bool   `json:"electronic"`
	Confidence int    `json:"confidence"`
	Reason     string `json:"reason"`
}

func (g GeminiClassifier) batch(ctx context.Context, events []GenreInput) ([]classifyAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	var list strings.Builder
	for i, e := range events {
		fmt.Fprintf(&list, "%d. %s | país: %s | lugar: %s | categoría: %s | género: %s | line-up: %s | %s\n", i+1, e.Title, e.Country,
			e.Venue, firstNonEmpty(e.Category, "—"), firstNonEmpty(e.Genre, "—"), firstNonEmpty(strings.Join(e.Lineup, ", "), "—"), clean(e.Description, 240))
	}
	prompt := `Estos eventos se publicaron en ticketeras y agendas de Uruguay y Argentina. Para cada uno decidí si es una fiesta o evento de música electrónica: techno, house, tech house, deep house, melodic techno, progressive, trance, minimal, afro house, drum and bass, hard techno, sets de DJs de electrónica, festivales electrónicos.
NO son electrónica: cumbia, reggaetón, cachengue, cuarteto, trap, rock, pop, folklore, tango, jazz, fiestas de los 80/90/2000, fiestas temáticas o latinas, recitales de bandas, stand-up, teatro, deportes, ferias, cursos. Una fiesta que mezcla electrónica con cachengue o reggaetón tampoco cuenta.
Respondé con "confidence" de 0 a 100: qué tan seguro estás de tu respuesta según lo que dice el texto (no adivines por el nombre del lugar). Si el texto no alcanza para saberlo, poné electronic=false.
Devolvé un elemento por evento, con su número en "n" y el motivo en una frase en "reason".

` + list.String()
	resp, err := generate(ctx, g.D.Client, g.D.Model, prompt, &genai.GenerateContentConfig{
		ResponseMIMEType: "application/json",
		ResponseSchema: &genai.Schema{Type: genai.TypeArray, Items: &genai.Schema{
			Type: genai.TypeObject,
			Properties: map[string]*genai.Schema{
				"n":          {Type: genai.TypeInteger},
				"electronic": {Type: genai.TypeBoolean},
				"confidence": {Type: genai.TypeInteger},
				"reason":     {Type: genai.TypeString},
			},
			Required: []string{"n", "electronic", "confidence"},
		}},
		Temperature: genai.Ptr[float32](0),
	})
	if err != nil {
		return nil, fmt.Errorf("clasificando con Gemini: %w", err)
	}
	var answers []classifyAnswer
	if err := json.Unmarshal([]byte(resp.Text()), &answers); err != nil {
		return nil, fmt.Errorf("JSON inválido de Gemini al clasificar: %w", err)
	}
	return answers, nil
}
