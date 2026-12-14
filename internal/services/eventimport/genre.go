package eventimport

import (
	"fmt"
	"sort"
	"strings"
)

// The genre filter. root only lists electronic music, so every event goes
// through it, whatever site or search it came from. It is explicit and
// testable: words of the title, the genre the site gives, the description and
// the site's category add or subtract points, and so do artists already known
// from root's events. The points decide:
//
//   - a non-electronic word in the title, the genre or the site's category
//     (cumbia, reggaetón, rock, teatro, stand up…) discards the event. On a
//     site that only lists electronic music a word in the title subtracts
//     ElectronicSiteTitlePenalty instead, so the event goes to Gemini: there a
//     title like "Ciclo Rock a Buen Puerto" is a pun, not a rock show;
//   - GenreAcceptScore points or more: electronic;
//   - GenreRejectScore points or less: discarded;
//   - in between, Gemini is asked, and only a "yes" with at least
//     MinGeminiConfidence counts. Without an answer the event is discarded:
//     when in doubt, out.
//
// A site that only lists electronic music (agendaelectronica.uy, Bombo, Sold
// Out; not Eleven Flow, whose agendas mix other parties) adds ElectronicSiteBonus, enough to
// accept an event with a plain name, but not to overrule a non-electronic word.
//
// In the description a genre name (weight 3: "techno", "música electrónica")
// adds 2 and any other term 1, at most 3 in all: descriptions are long and
// mention things in passing.
const (
	GenreAcceptScore           = 3
	GenreRejectScore           = -2
	ElectronicSiteBonus        = 3
	ElectronicSiteTitlePenalty = 4
	MinGeminiConfidence        = 70
)

// electronicTerms are genres and DJ-culture words, normalized (no accents,
// lowercase, punctuation as spaces: "drum & bass" is "drum bass").
var electronicTerms = map[string]int{
	"techno": 3, "tech house": 3, "techhouse": 3, "house": 3, "deep house": 3, "afro house": 3, "afrohouse": 3,
	"melodic techno": 3, "melodic house": 3, "melodic": 2, "progressive": 3, "progressive house": 3, "progresivo": 3,
	"trance": 3, "psytrance": 3, "psy trance": 3, "psy": 2, "minimal": 3, "hard techno": 3, "acid techno": 3,
	"acid": 2, "drum bass": 3, "drum n bass": 3, "drumnbass": 3, "dnb": 3, "jungle": 2, "breakbeat": 3, "breaks": 2,
	"electronica": 3, "electronic": 3, "electronic music": 3, "musica electronica": 3, "rave": 3, "edm": 3,
	"downtempo": 3, "organic house": 3, "indie dance": 3, "hard groove": 3, "hardgroove": 3, "electro": 2,
	"hardstyle": 3, "dubstep": 3, "garage": 1, "uk garage": 3, "nu disco": 2, "deep": 1, "groove": 1,
	"boiler room": 3, "b2b": 2, "open to close": 2, "all night long": 2, "extended set": 2, "dj set": 1,
	"vinyl": 1, "vinilo": 1, "underground": 1, "warehouse": 1, "afterhours": 1, "after hours": 1,
}

// nonElectronicTerms are other genres and other kinds of event.
var nonElectronicTerms = []string{
	"cumbia", "cumbiero", "cumbia villera", "reggaeton", "regueton", "reggaetton", "perreo", "cachengue", "cuarteto",
	"rkt", "trap", "rock", "rock nacional", "pop", "folklore", "folclore", "tango", "milonga", "jazz", "blues", "salsa",
	"bachata", "merengue", "karaoke", "stand up", "standup", "teatro", "obra de teatro", "comedia", "humor",
	"tributo", "tributos", "covers", "80s", "90s", "2000s", "ochentosa", "noventosa", "retro", "metal", "punk",
	"hip hop", "rap", "freestyle", "kpop", "k pop", "infantil", "ninos", "circo", "murga", "candombe",
	"pena folklorica", "pena folclorica", "egresados", "casamiento", "conferencia", "charla", "taller", "curso", "feria", "expo", "futbol",
	"partido", "maraton", "opera", "orquesta", "coro", "recital", "banda en vivo", "cantante", "baladas", "boliche latino",
}

// notGenreWords are phrases that contain a non-electronic word without being
// that genre ("pop up", "rock & roll" stays out on purpose).
var notGenreWords = []string{"pop up", "popup", "pop-up"}

// nonElectronicCategories are site categories that are never parties.
var nonElectronicCategories = []string{"teatro", "deportes", "deporte", "stand up", "humor", "infantil", "gastronomia",
	"conferencias", "conferencia", "cursos", "talleres", "danza", "musicales", "familia", "cine", "arte", "exposiciones"}

// GenreInput is what the filter reads about one event.
type GenreInput struct {
	Title       string
	Genre       string
	Description string
	Lineup      []string
	Category    string // the site's own category ("Fiestas", "Teatro")
	Venue       string
	Country     string
	// ElectronicSite is true when a site that only lists electronic music lists it.
	ElectronicSite bool
}

// GenreCheck is the filter's verdict on one event.
type GenreCheck struct {
	Score int
	// Decided is true when the words decide; otherwise Gemini must be asked.
	Decided    bool
	Electronic bool
	Reason     string // what was found, for the log and the dry-run report
}

// CheckGenre scores an event. known reports artists already seen in root's
// events (all electronic); it may be nil.
func CheckGenre(in GenreInput, known func(name string) bool) GenreCheck {
	title, genre := " "+normalize(in.Title)+" ", " "+normalize(in.Genre)+" "
	desc, category := " "+normalize(in.Description)+" ", " "+normalize(in.Category)+" "
	for _, w := range notGenreWords {
		title = strings.ReplaceAll(title, " "+normalize(w)+" ", " ")
		desc = strings.ReplaceAll(desc, " "+normalize(w)+" ", " ")
	}
	var why []string
	// A non-electronic word where it names the event: out, whatever else it
	// says. On an electronic-only site a word in the title only subtracts.
	var titleWords []string
	for _, w := range nonElectronicTerms {
		if strings.Contains(genre, " "+w+" ") {
			return GenreCheck{Score: -10, Decided: true, Reason: fmt.Sprintf("%q en el género", w)}
		}
		if strings.Contains(title, " "+w+" ") {
			if !in.ElectronicSite {
				return GenreCheck{Score: -10, Decided: true, Reason: fmt.Sprintf("%q en el título", w)}
			}
			titleWords = append(titleWords, w)
		}
	}
	for _, c := range nonElectronicCategories {
		if strings.Contains(category, " "+c+" ") {
			return GenreCheck{Score: -10, Decided: true, Reason: fmt.Sprintf("categoría %q del sitio", strings.TrimSpace(in.Category))}
		}
	}

	score := 0
	add := func(points int, format string, args ...any) {
		score += points
		why = append(why, fmt.Sprintf("%+d ", points)+fmt.Sprintf(format, args...))
	}
	for _, w := range titleWords {
		add(-ElectronicSiteTitlePenalty, "%q en el título", w)
	}
	inTitle := termsIn(title)
	for _, t := range inTitle {
		add(electronicTerms[t], "%q en el título", t)
	}
	for _, t := range termsIn(genre) {
		if !contains(inTitle, t) {
			add(electronicTerms[t], "%q en el género", t)
		}
	}
	descPoints := 0
	for _, t := range termsIn(desc) {
		if descPoints >= 3 || contains(inTitle, t) {
			continue
		}
		points := 1
		if electronicTerms[t] >= 3 {
			points = 2
		}
		points = min(points, 3-descPoints)
		descPoints += points
		add(points, "%q en la descripción", t)
	}
	for _, w := range nonElectronicTerms {
		if strings.Contains(desc, " "+w+" ") {
			add(-2, "%q en la descripción", w)
		}
	}
	artists := 0
	for _, name := range in.Lineup {
		if known != nil && artists < 2 && known(name) {
			artists++
			add(2, "%s ya tocó en fiestas de root", name)
		}
	}
	if in.ElectronicSite {
		add(ElectronicSiteBonus, "lo publica un sitio solo de electrónica")
	}
	check := GenreCheck{Score: score, Reason: strings.Join(why, ", ")}
	if check.Reason == "" {
		check.Reason = "sin ninguna señal de género"
	}
	switch {
	case score >= GenreAcceptScore:
		check.Decided, check.Electronic = true, true
	case score <= GenreRejectScore:
		check.Decided = true
	}
	return check
}

// termsIn lists the electronic terms in text (padded with spaces), longest
// first, without the shorter ones they contain ("tech house" not also "house").
func termsIn(text string) []string {
	var found []string
	for t := range electronicTerms {
		if strings.Contains(text, " "+t+" ") {
			found = append(found, t)
		}
	}
	sort.Slice(found, func(a, b int) bool {
		if len(found[a]) != len(found[b]) {
			return len(found[a]) > len(found[b])
		}
		return found[a] < found[b]
	})
	var out []string
	for _, t := range found {
		inside := false
		for _, longer := range out {
			if strings.Contains(" "+longer+" ", " "+t+" ") {
				inside = true
				break
			}
		}
		if !inside {
			out = append(out, t)
		}
	}
	return out
}

// GenreVerdict is Gemini's answer for one doubtful event.
type GenreVerdict struct {
	Electronic bool
	Confidence int // 0-100
	Reason     string
}

// accepted applies the threshold to Gemini's answer.
func (v GenreVerdict) accepted() bool { return v.Electronic && v.Confidence >= MinGeminiConfidence }
