package domain

import (
	"errors"
	"sort"
	"strings"
	"time"
)

// "No me interesa" (migración 00018). Quien descarta un evento deja de verlo en la home de todos sus dispositivos
// (la app pide la lista y lo saca) y los destacados usan los descartes como señal negativa: los eventos del mismo
// género bajan.

// Orígenes válidos de un descarte: deslizar o la X de un destacado, o el menú de mantener apretado.
const (
	DismissSourceFeatured = "featured"
	DismissSourceMenu     = "menu"
)

var (
	// ErrInvalidDismissSource: el origen no es "featured" ni "menu".
	ErrInvalidDismissSource = errors.New("invalid dismiss source")
	// ErrDismissEventNotFound: el evento no existe (o es de prueba).
	ErrDismissEventNotFound = errors.New("dismissed event not found")
)

// EventDismissalSignalWindow: solo los descartes de los últimos 90 días pesan en el orden.
const EventDismissalSignalWindow = 90 * 24 * time.Hour

// MaxDismissalSignals topea cuántos descartes recientes se leen para ordenar.
const MaxDismissalSignals = 200

// MaxDismissedEventIDs topea la lista que se devuelve a la app (solo eventos que todavía no terminaron).
const MaxDismissedEventIDs = 300

// NormalizeDismissSource: vacío vale "menu" (apps viejas o el menú).
func NormalizeDismissSource(source string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "", DismissSourceMenu:
		return DismissSourceMenu, nil
	case DismissSourceFeatured:
		return DismissSourceFeatured, nil
	default:
		return "", ErrInvalidDismissSource
	}
}

// DismissalSignals: lo que se sabe de los descartes recientes de una persona para ordenar.
type DismissalSignals struct {
	// EventIDs descartados (no se muestran).
	EventIDs map[string]bool
	// Genres: cuántas veces se descartó un evento de cada género (en minúscula).
	Genres map[string]int
}

// NewDismissalSignals arma las señales a partir de los ids y los géneros (tal como están en events.genre, que puede
// traer varios separados por coma o barra) de los eventos descartados.
func NewDismissalSignals(eventIDs []string, genres []string) DismissalSignals {
	signals := DismissalSignals{EventIDs: make(map[string]bool, len(eventIDs)), Genres: map[string]int{}}
	for _, id := range eventIDs {
		signals.EventIDs[id] = true
	}
	for _, raw := range genres {
		for _, genre := range splitGenres(raw) {
			signals.Genres[genre]++
		}
	}
	return signals
}

func splitGenres(raw string) []string {
	parts := strings.FieldsFunc(strings.ToLower(raw), func(r rune) bool { return r == ',' || r == '/' || r == '|' })
	out := make([]string, 0, len(parts))
	seen := map[string]bool{}
	for _, part := range parts {
		genre := strings.TrimSpace(part)
		if genre != "" && !seen[genre] {
			seen[genre] = true
			out = append(out, genre)
		}
	}
	return out
}

// dislikeScore: cuánto se parece un evento a lo descartado. Cada género del evento suma las veces que se descartó
// ese género, con tope de 3 por género (un género descartado mil veces no tiene que esconder todo lo demás).
func dislikeScore(event Event, signals DismissalSignals) int {
	if event.Genre == nil || len(signals.Genres) == 0 {
		return 0
	}
	score := 0
	for _, genre := range splitGenres(*event.Genre) {
		count := signals.Genres[genre]
		if count > 3 {
			count = 3
		}
		score += count
	}
	return score
}

// RankFeatured ordena los destacados para una persona: saca los que descartó y ordena por intereses (cada
// coincidencia de género +3, mención en el texto +1) menos lo que se parecen a lo descartado (2 por cada descarte
// del mismo género, hasta 3 por género). Con el mismo puntaje se mantiene el orden original (por fecha).
func RankFeatured(events []Event, interests []string, signals DismissalSignals) []Event {
	ranked := make([]Event, 0, len(events))
	for _, event := range events {
		if !signals.EventIDs[event.ID] {
			ranked = append(ranked, event)
		}
	}
	if len(ranked) < 2 || (len(interests) == 0 && len(signals.Genres) == 0) {
		return ranked
	}
	scores := make(map[string]int, len(ranked))
	for _, event := range ranked {
		scores[event.ID] = interestScore(event, interests) - 2*dislikeScore(event, signals)
	}
	sort.SliceStable(ranked, func(i, j int) bool { return scores[ranked[i].ID] > scores[ranked[j].ID] })
	return ranked
}
