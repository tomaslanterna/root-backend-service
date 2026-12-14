package eventimport

import "time"

// SameEventMaxKm: two events further apart than this are never the same one,
// whatever their titles (a DJ who plays in Buenos Aires on Friday and in Punta
// del Este on Saturday, with his name as the title).
const SameEventMaxKm = 50

// Duplicate reports whether ev is already stored, and which event it matches.
// Same source URL (or the stored ticket URL) always matches. Otherwise the
// events must be in the same country (when both say it), within a day of each
// other, and look alike by title, or share the venue and a word that
// identifies the party.
func Duplicate(ev Event, sourceURL string, existing []Existing) (bool, string) {
	return duplicate(ev, sourceURL, existing, 0, 0, false)
}

// duplicateNear is Duplicate for an event whose coordinates are known: stored
// events with coordinates further than SameEventMaxKm don't match.
func duplicateNear(ev Event, lat, lng float64, existing []Existing) (bool, string) {
	return duplicate(ev, "", existing, lat, lng, true)
}

func duplicate(ev Event, sourceURL string, existing []Existing, lat, lng float64, hasPoint bool) (bool, string) {
	for _, e := range existing {
		if sourceURL != "" && (e.SourceURL == sourceURL || e.TicketURL == sourceURL) {
			return true, e.Title
		}
		if ev.Country != "" && e.Country != "" && ev.Country != e.Country {
			continue
		}
		if hasPoint && e.HasPoint && distanceKm(lat, lng, e.Lat, e.Lng) > SameEventMaxKm {
			continue
		}
		gap := ev.StartsAt.Sub(e.Date)
		if gap < 0 {
			gap = -gap
		}
		if gap > 24*time.Hour {
			continue
		}
		if similarity(ev.Title, e.Title) >= 0.5 {
			return true, e.Title
		}
		// Same night at the same venue and an identifying word in common.
		if sameVenue(ev.VenueName, e.Location) && sharesDistinctive(ev.Title, e.Title) {
			return true, e.Title
		}
	}
	return false, ""
}

// venueKey is how known venues are looked up: by country and name, so a club
// in Buenos Aires never lends its coordinates to a namesake in Montevideo.
func venueKey(country, name string) string {
	return countryOrDefault(country).Code + "|" + normalize(name)
}
