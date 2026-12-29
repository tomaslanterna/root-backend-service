// Package eventimport finds upcoming electronic-music events in Uruguay and
// Argentina and loads them into the events table with flyer, venue,
// coordinates, lineup and ticket info. Events come from two places: sites read
// directly by code (agendas and ticket sellers, through their sitemaps and
// schema.org data, see DefaultSources) and a web search with Gemini for the
// rest. Only electronic music gets in (genre.go). Everything an LLM returns is treated as untrusted
// input: dates, URLs, images and coordinates are verified by code before
// anything is stored.
package eventimport

import "time"

// Candidate is a raw event as extracted by the LLM. Nothing here is trusted.
type Candidate struct {
	Title       string   `json:"title"`
	StartsAt    string   `json:"startsAt"` // local time of the event's country, e.g. 2026-12-05T23:00
	EndsAt      string   `json:"endsAt"`
	VenueName   string   `json:"venueName"`
	Address     string   `json:"address"`
	City        string   `json:"city"`
	Region      string   `json:"region"` // department (Uruguay) or province (Argentina)
	Genre       string   `json:"genre"`
	Lineup      []string `json:"lineup"`
	Description string   `json:"description"`
	EventURL    string   `json:"eventUrl"`
	TicketURL   string   `json:"ticketUrl"`

	// Sources are the pages the search consulted. Set by code, never by the LLM.
	Sources []string `json:"-"`
	// Country is the country the search was about ("UY", "AR"). Set by code.
	Country string `json:"-"`
}

// Event is a validated candidate, ready to be enriched.
type Event struct {
	Title       string
	Country     string    // "UY" or "AR"
	StartsAt    time.Time // wall-clock time of the event's country, stored as-is (events.date has no zone)
	EndsAt      *time.Time
	VenueName   string
	Address     string
	City        string
	Region      string // department or province, as the page or search gives it
	Genre       string
	Lineup      []string
	Description string
	EventURL    string
	TicketURL   string
}

// Place is a resolved location. Department is what events.department stores:
// the Uruguayan department, or the Argentine zone of the app's filter (zoneFor).
type Place struct {
	Lat, Lng   float64
	City       string
	Department string
	VenueID    string // the verified venue (table venues) it comes from, if any
}

// Window is the date range being searched, in local time.
type Window struct {
	From, To time.Time
}

// NewEvent is everything the store needs to insert one event.
type NewEvent struct {
	Event
	SourceURL    string
	Place        Place
	HasPlace     bool
	BannerKey    string
	TicketSource string
	Tiers        []Tier
	TiersFetched bool
}

// Tier mirrors domain.TicketTier without importing core.
type Tier struct {
	Name string `json:"name"`
	// Price es nil cuando no se conoce (canjes, "precio a confirmar"). Antes se guardaba 0 y el evento salía "Gratis".
	Price        *float64 `json:"price"`
	Currency     string   `json:"currency"`
	SoldOut      bool     `json:"soldOut"`
	FewRemaining bool     `json:"fewRemaining"`
}

// Existing is an event already stored, used for deduplication and venue reuse.
type Existing struct {
	ID        string
	Title     string
	Location  string
	Date      time.Time
	SourceURL string
	TicketURL string
	Country   string // "" when not stored
	// Coordinates, when known: two events far apart are never the same one.
	Lat, Lng float64
	HasPoint bool
}

// KnownVenue is a venue we already have coordinates for: a row of venues whose
// point was confirmed by a person (ID set), or just another event held there.
type KnownVenue struct {
	ID         string
	Lat, Lng   float64
	City       string
	Department string
}
