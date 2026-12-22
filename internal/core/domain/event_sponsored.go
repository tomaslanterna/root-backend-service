package domain

import "sort"

// Posiciones patrocinadas en Destacados (dic 2026). Un evento con events.sponsored_position ocupa siempre ese lugar
// del carrusel (1 = primero), para todos y sin importar el orden por intereses ni "No me interesa": es lo que se
// vende. El resto de los destacados se ordena como siempre (RankFeatured) y llena los huecos.
//
// Si dos patrocinados piden el mismo lugar, va primero el que empieza antes y el otro queda justo después. Un lugar
// más allá del final de la lista queda al final.

// IsSponsored dice si el evento tiene un lugar patrocinado.
func (e Event) IsSponsored() bool {
	return e.SponsoredPosition != nil && *e.SponsoredPosition >= 1
}

// ArrangeFeatured arma Destacados para una persona: los no patrocinados pasan por RankFeatured (sin los que descartó,
// ordenados por intereses) y los patrocinados se ubican en su lugar fijo. Sin sesión, interests y signals van vacíos.
func ArrangeFeatured(events []Event, interests []string, signals DismissalSignals) []Event {
	organic := make([]Event, 0, len(events))
	sponsored := make([]Event, 0)
	for _, event := range events {
		if event.IsSponsored() {
			sponsored = append(sponsored, event)
		} else {
			organic = append(organic, event)
		}
	}
	organic = RankFeatured(organic, interests, signals)
	if len(sponsored) == 0 {
		return organic
	}
	sort.SliceStable(sponsored, func(i, j int) bool {
		if *sponsored[i].SponsoredPosition != *sponsored[j].SponsoredPosition {
			return *sponsored[i].SponsoredPosition < *sponsored[j].SponsoredPosition
		}
		if !sponsored[i].Date.Equal(sponsored[j].Date) {
			return sponsored[i].Date.Before(sponsored[j].Date)
		}
		return sponsored[i].ID < sponsored[j].ID
	})

	out := make([]Event, 0, len(organic)+len(sponsored))
	next := 0 // próximo no patrocinado
	for _, event := range sponsored {
		// Rellenar con no patrocinados hasta llegar a su lugar (o hasta que se acaben).
		for len(out) < *event.SponsoredPosition-1 && next < len(organic) {
			out = append(out, organic[next])
			next++
		}
		out = append(out, event)
	}
	return append(out, organic[next:]...)
}
