package eventimport

import (
	"context"
	"fmt"
	"log"
)

// FlyerResult is a flyer found for an existing event.
type FlyerResult struct {
	Data     []byte
	MIME     string
	ImageURL string
	PageURL  string
}

// FlyerFromPages takes the flyer from pages already stored for the event (its
// ticket page, its source page). They must still be about the event.
func (i *Importer) FlyerFromPages(ctx context.Context, ev Event, urls []string) (*FlyerResult, error) {
	for _, raw := range urls {
		page, err := i.Pages.Fetch(ctx, raw)
		if err != nil {
			log.Printf("%q: %s: %v", ev.Title, raw, err)
			continue
		}
		if page.Article || !page.Matches(ev.Title) {
			log.Printf("%q: %s ya no habla de este evento (%q)", ev.Title, raw, page.Title)
			continue
		}
		if why := dateConflict(page, ev); why != "" {
			log.Printf("%q: %s es de otra fecha (%s)", ev.Title, raw, why)
			continue
		}
		if res := i.firstFlyer(ctx, ev, page); res != nil {
			return res, nil
		}
	}
	return nil, fmt.Errorf("las páginas guardadas no tienen un flyer utilizable")
}

func (i *Importer) firstFlyer(ctx context.Context, ev Event, page *Page) *FlyerResult {
	for _, img := range page.Images {
		if genericImage(img) {
			continue
		}
		data, mime, err := i.Pages.DownloadImage(ctx, img)
		if err != nil {
			log.Printf("%q: imagen %s descartada: %v", ev.Title, img, err)
			continue
		}
		return &FlyerResult{Data: data, MIME: mime, ImageURL: img, PageURL: page.FinalURL}
	}
	return nil
}

// FindFlyer looks for the flyer of an event that is already stored. It uses
// the same checks as an import (the page must be the event's own page, not an
// article, and must mention the venue or the date) and never accepts a site's
// logo or default share image.
func (i *Importer) FindFlyer(ctx context.Context, ev Event) (*FlyerResult, error) {
	if i.Finder == nil {
		return nil, fmt.Errorf("sin buscador de páginas")
	}
	found, err := i.Finder.FindPages(ctx, ev)
	if err != nil {
		return nil, err
	}
	pages, _ := i.verify(ctx, ev, nil, nil, found)
	for _, page := range pages {
		if !page.MentionsVenueOrDate(ev.VenueName, ev.StartsAt) {
			log.Printf("%q: %s no menciona el lugar ni la fecha", ev.Title, page.FinalURL)
			continue
		}
		if res := i.firstFlyer(ctx, ev, page); res != nil {
			return res, nil
		}
	}
	return nil, fmt.Errorf("no se encontró un flyer confiable")
}
