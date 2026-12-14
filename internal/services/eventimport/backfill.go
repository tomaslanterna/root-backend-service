package eventimport

// Helpers of the backfill (cmd/backfill_events): flyers and ticket pages for
// events already stored. They are not part of the weekly import.

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Slug builds a short filename-safe version of s.
func Slug(s string) string { return slug(s) }

// MentionsVenueOrDate reports whether the page also talks about where or when
// the event happens, which rules out a page that only shares the title.
func (p *Page) MentionsVenueOrDate(venue string, d time.Time) bool {
	haystack := " " + p.Text + " "
	for w := range distinctive(venue) {
		if strings.Contains(haystack, " "+w+" ") {
			return true
		}
	}
	month := normalize(spanishMonths[d.Month()-1])
	for _, form := range []string{
		fmt.Sprintf(" %d de %s ", d.Day(), month),
		fmt.Sprintf(" %02d %s ", d.Day(), month),
		fmt.Sprintf(" %d %s ", d.Day(), month),
		fmt.Sprintf(" %s ", d.Format("2006 01 02")),
	} {
		if strings.Contains(haystack, form) {
			return true
		}
	}
	return false
}

// Body downloads a text resource (HTML, XML), if robots.txt allows it.
func (w *Web) Body(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	if !w.Allowed(ctx, rawURL) {
		return nil, fmt.Errorf("robots.txt no permite leer %s", rawURL)
	}
	resp, err := w.get(ctx, rawURL, "text/html,application/xml,text/xml")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s respondió %d", rawURL, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

// FlyerTarget is a stored event that has no flyer, with the pages stored for
// it (its ticket page and source page), where the flyer usually is.
type FlyerTarget struct {
	ID string
	Event
	Known []string
}

// noFlyer matches a banner that is not a real flyer: empty, the shared
// placeholder (placeholder/...) or the old generic Unsplash photo.
const noFlyer = `(COALESCE(trim(cinematic_banner_url), '') = '' OR cinematic_banner_url LIKE 'placeholder/%' OR cinematic_banner_url LIKE 'https://images.unsplash.com/%')`

// WithoutFlyer lists the upcoming events with no real flyer. Test events
// (events.test_only) never get one.
func (s *SQLStore) WithoutFlyer(ctx context.Context) ([]FlyerTarget, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id::text, title, date, location, COALESCE(ticket_url, ''), COALESCE(ticket_source, ''), COALESCE(source_url, '')
		FROM events
		WHERE `+noFlyer+` AND date > (now() AT TIME ZONE 'America/Montevideo') - interval '1 day' AND NOT test_only
		ORDER BY date`)
	if err != nil {
		return nil, fmt.Errorf("leyendo eventos sin flyer: %w", err)
	}
	defer rows.Close()
	var out []FlyerTarget
	for rows.Next() {
		var t FlyerTarget
		var ticketURL, ticketSource, sourceURL string
		if err := rows.Scan(&t.ID, &t.Title, &t.StartsAt, &t.VenueName, &ticketURL, &ticketSource, &sourceURL); err != nil {
			return nil, err
		}
		for _, u := range []string{ticketURL, ticketSource, sourceURL} {
			if u = cleanURL(u); u != "" {
				t.Known = append(t.Known, u)
			}
		}
		t.Known = uniqueURLs(t.Known...)
		out = append(out, t)
	}
	return out, rows.Err()
}

// SetBanner stores a flyer key, only if the event still has no real flyer
// (a flyer set by hand in the meantime is never replaced).
func (s *SQLStore) SetBanner(ctx context.Context, id, key string) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `
		UPDATE events SET cinematic_banner_url = $2
		WHERE id::text = $1 AND `+noFlyer, id, key)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// TicketTarget is a future event with no ticket page.
type TicketTarget struct {
	ID string
	Event
}

// WithoutTicket lists the events that haven't happened yet and have neither a
// ticket_url nor a ticket_source. Test events (events.test_only) are left out:
// their title would end up in a ticket search.
func (s *SQLStore) WithoutTicket(ctx context.Context) ([]TicketTarget, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id::text, title, date, location FROM events
		WHERE date > (now() AT TIME ZONE 'America/Montevideo') AND NOT test_only
		  AND COALESCE(trim(ticket_url), '') = '' AND COALESCE(trim(ticket_source), '') = ''
		ORDER BY date`)
	if err != nil {
		return nil, fmt.Errorf("leyendo eventos sin entradas: %w", err)
	}
	defer rows.Close()
	var out []TicketTarget
	for rows.Next() {
		var t TicketTarget
		if err := rows.Scan(&t.ID, &t.Title, &t.StartsAt, &t.VenueName); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SetTicket stores the ticket page, as the rest of the app does (source and
// url are the same address), only if the event still has neither.
func (s *SQLStore) SetTicket(ctx context.Context, id, ticketURL string) (bool, error) {
	res, err := s.DB.ExecContext(ctx, `
		UPDATE events SET ticket_url = $2, ticket_source = $2
		WHERE id::text = $1 AND COALESCE(trim(ticket_url), '') = '' AND COALESCE(trim(ticket_source), '') = ''`, id, ticketURL)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
