package eventimport

import (
	"fmt"
	"log"

	"root-backend-service/internal/core/domain"
)

// The currency rule lives in the domain (domain.FixTicketCurrencies), shared
// with the API's ticket refresh: Venti's Punta del Este pages declare "USD"
// next to Argentine peso amounts.

// MaxUSDTicket is the highest believable price in US dollars for a ticket.
const MaxUSDTicket = domain.MaxUSDTicketPrice

func currencyCode(raw string) string { return domain.TicketCurrencyCode(raw) }

func sellerCurrency(ticketURL string) string { return domain.SellerCurrency(ticketURL) }

// fixCurrencies gives every tier an explicit ISO currency (domain.FixTicketCurrencies).
func fixCurrencies(tiers []Tier, pageCurrency, ticketURL string, country Country) []Tier {
	in := make([]domain.TicketTier, len(tiers))
	for n, t := range tiers {
		in[n] = domain.TicketTier{Name: t.Name, Price: t.Price, Currency: t.Currency, SoldOut: t.SoldOut, FewRemaining: t.FewRemaining}
	}
	fixed := domain.FixTicketCurrencies(in, pageCurrency, ticketURL, country.Currency)
	out := make([]Tier, len(tiers))
	for n, t := range fixed {
		out[n] = Tier{Name: t.Name, Price: t.Price, Currency: t.Currency, SoldOut: t.SoldOut, FewRemaining: t.FewRemaining}
		if t.Currency != currencyCode(tiers[n].Currency) {
			log.Printf("precio %q: %s pasa a %s", t.Name, firstNonEmpty(tiers[n].Currency, "sin moneda"), t.Currency)
		}
	}
	return out
}

// tiersSummary describes the tiers for the dry-run report: "3 tandas desde 25000 ARS".
func tiersSummary(tiers []Tier) string {
	if len(tiers) == 0 {
		return "sin tandas"
	}
	var cheapest *Tier
	for n := range tiers {
		t := &tiers[n]
		if t.Price != nil && !t.SoldOut && (cheapest == nil || *t.Price < *cheapest.Price) {
			cheapest = t
		}
	}
	if cheapest == nil {
		return fmt.Sprintf("%d tandas", len(tiers))
	}
	return fmt.Sprintf("%d tandas desde %.0f %s", len(tiers), *cheapest.Price, cheapest.Currency)
}
