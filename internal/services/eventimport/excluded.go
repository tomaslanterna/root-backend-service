package eventimport

import (
	"fmt"
	"time"
)

// Exclusion is an event that was deleted on purpose: the importer must not
// create it again. Deleting the row alone isn't enough, because that row was
// what made the importer see it as a duplicate.
type Exclusion struct {
	Title string // the word(s) that identify it: "Midnight", not the whole title
	Date  string // night of the event in Uruguay, 2006-01-02
	// Pages of the event (ticket seller, agenda), as cleanURL leaves them.
	URLs []string
}

// DefaultExcluded are the events the importer never creates. To add one: its
// Title and Date, plus its ticket page if known. Past dates can be removed.
var DefaultExcluded = []Exclusion{
	{Title: "Midnight", Date: "2026-12-12", URLs: []string{"https://www.passline.com/eventos/midnight-despedida-del-ano"}},
	{Title: "Croqueta", Date: "2027-01-15", URLs: []string{"https://cobraticket.uy/e/croqueta-join-the-experience-590567"}},
}

// exclusionFor returns the exclusion that covers an event, or nil: one of its
// pages is listed, or it is the same night (give or take a day, for parties
// listed after midnight) and its title has every identifying word of the
// exclusion. pageURLs must be pages known to be about the event.
func exclusionFor(list []Exclusion, ev Event, pageURLs ...string) *Exclusion {
	for n := range list {
		x := &list[n]
		for _, u := range pageURLs {
			if u = cleanURL(u); u != "" && contains(x.URLs, u) {
				return x
			}
		}
		date, err := time.Parse("2006-01-02", x.Date)
		words := distinctive(x.Title)
		if err != nil || len(words) == 0 || !subset(words, tokens(ev.Title)) {
			continue
		}
		day := time.Date(ev.StartsAt.Year(), ev.StartsAt.Month(), ev.StartsAt.Day(), 0, 0, 0, 0, time.UTC)
		if gap := day.Sub(date); gap >= -24*time.Hour && gap <= 24*time.Hour {
			return x
		}
	}
	return nil
}

func (x *Exclusion) reason() string {
	return fmt.Sprintf("en la lista de excluidos: %s (%s)", x.Title, x.Date)
}
