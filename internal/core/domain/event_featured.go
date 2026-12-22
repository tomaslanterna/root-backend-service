package domain

import "sort"

// RankFeatured ordena los destacados para una persona por sus intereses: cada coincidencia de género +3, mención en
// el texto +1. Con el mismo puntaje se mantiene el orden original (por fecha). Nunca saca un evento.
func RankFeatured(events []Event, interests []string) []Event {
	ranked := append([]Event(nil), events...)
	if len(ranked) < 2 || len(interests) == 0 {
		return ranked
	}
	scores := make(map[string]int, len(ranked))
	for _, event := range ranked {
		scores[event.ID] = interestScore(event, interests)
	}
	sort.SliceStable(ranked, func(i, j int) bool { return scores[ranked[i].ID] > scores[ranked[j].ID] })
	return ranked
}
