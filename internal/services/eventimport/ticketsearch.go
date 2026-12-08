package eventimport

// A Gemini search aimed at the page where one event's tickets are sold, used
// by the ticket backfill (cmd/backfill_events).

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/genai"
)

// TicketPageFinder is a PageFinder whose search is aimed at ticket sale pages.
type TicketPageFinder struct{ D *GeminiDiscoverer }

func (f TicketPageFinder) FindPages(ctx context.Context, ev Event) ([]string, error) {
	prompt := fmt.Sprintf(`Necesito la página donde se venden las entradas de este evento puntual en Uruguay:
- Evento: "%s"
- Lugar: %s
- Fecha: %s

Dame la URL exacta de la página de ese evento en la ticketera, no un listado ni una nota. Ticketeras posibles: Entraste (app.entraste.com/events/...), Passline, Redtickets, Venti (venti.live/evento/...), MiEntrada (mientrada.com.uy/evento/...), Cobra Ticket (cobraticket.uy/e/...), Vamos Eventos, Get-in, Tickantel. Las fiestas de Key y las de Open Park suelen venderse por Entraste.
Si no encontrás la página de ese evento exacto y de esa fecha, decilo; no devuelvas la de otra edición ni la de otro evento.`,
		ev.Title, ev.VenueName, ev.StartsAt.Format("2006-01-02"))

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		cctx, cancel := context.WithTimeout(ctx, 100*time.Second)
		resp, err := generate(cctx, f.D.Client, f.D.Model, prompt, &genai.GenerateContentConfig{
			Tools:       []*genai.Tool{{GoogleSearch: &genai.GoogleSearch{}}},
			Temperature: genai.Ptr[float32](0),
		})
		if err != nil {
			cancel()
			lastErr = err
			continue
		}
		urls := f.D.sources(cctx, resp)
		cache := map[string]string{}
		for _, raw := range urlInText.FindAllString(resp.Text(), 12) {
			if real := f.D.realURL(cctx, trimFoundURL(raw), cache); real != "" {
				urls = append(urls, real)
			}
		}
		cancel()
		return uniqueURLs(urls...), nil
	}
	return nil, fmt.Errorf("búsqueda con Gemini: %w", lastErr)
}
