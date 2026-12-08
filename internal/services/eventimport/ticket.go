package eventimport

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// TicketResult is the page where an event's tickets are sold.
type TicketResult struct {
	URL      string
	Verified bool   // the page was read and is about this event
	Evidence string // why it was accepted
}

var yearInURL = regexp.MustCompile(`20[0-9]{2}`)

// yearConflict is true when the URL carries a year that can't be this event's
// (a past edition): the event's year or the next one are fine ("NYE 2027" is
// held on 31 December 2026).
func yearConflict(raw string, ev Event) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return true
	}
	years := yearInURL.FindAllString(u.Path+"?"+u.RawQuery, -1)
	if len(years) == 0 {
		return false
	}
	for _, y := range years {
		n, _ := strconv.Atoi(y)
		if n == ev.StartsAt.Year() || n == ev.StartsAt.Year()+1 {
			return false
		}
	}
	return true
}

// salePageShape rejects home pages and listings: a sale page's path has a
// slug that names one event.
func salePageShape(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	for _, seg := range strings.Split(strings.Trim(u.Path, "/"), "/") {
		if strings.Contains(seg, "-") && len(seg) >= 8 {
			return true
		}
	}
	return false
}

// FindTicketPage looks for the page where this specific event's tickets are
// sold. The page must be on a known ticket seller, its URL must name the
// event, and it must not belong to another year. When the page can be read it
// must also be about this event and mention its venue or date; pages that
// can't be read (blocked by robots.txt, or drawn by JavaScript) are returned
// as unverified.
func (i *Importer) FindTicketPage(ctx context.Context, ev Event) (*TicketResult, error) {
	if i.Finder == nil {
		return nil, fmt.Errorf("sin buscador de páginas")
	}
	found, err := i.Finder.FindPages(ctx, ev)
	if err != nil {
		return nil, err
	}
	var candidates []string
	for _, raw := range found {
		u, err := url.Parse(raw)
		if err != nil || !isTicketHost(u.Hostname()) {
			continue
		}
		if !salePageShape(raw) || !namesEvent(ev.Title, raw) || yearConflict(raw, ev) {
			continue
		}
		candidates = append(candidates, cleanURL(raw))
	}
	candidates = firstN(uniqueURLs(candidates...), 4)
	if len(candidates) == 0 {
		return nil, fmt.Errorf("ninguna página de ticketera nombra este evento")
	}

	var fallback *TicketResult
	for _, raw := range candidates {
		page, err := i.Pages.Fetch(ctx, raw)
		if err != nil || len(page.Text) < 200 {
			reason := "la página se arma con JavaScript"
			if err != nil {
				reason = err.Error()
			}
			log.Printf("%q: %s sin verificar (%s)", ev.Title, raw, reason)
			if fallback == nil {
				fallback = &TicketResult{URL: raw, Evidence: "la URL nombra el evento; la página no se puede leer: " + reason}
			}
			continue
		}
		if page.Article || !page.Matches(ev.Title) || !page.MentionsVenueOrDate(ev.VenueName, ev.StartsAt) || dateConflict(page, ev) != "" {
			log.Printf("%q: %s se leyó pero no coincide con el evento (%q)", ev.Title, raw, page.Title)
			continue
		}
		return &TicketResult{URL: raw, Verified: true, Evidence: fmt.Sprintf("página leída: %q", page.Title)}, nil
	}
	if fallback != nil {
		return fallback, nil
	}
	return nil, fmt.Errorf("las páginas encontradas no coinciden con el evento")
}
