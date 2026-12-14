package domain

import "testing"

func TestFixTicketCurrencies(t *testing.T) {
	p := func(v float64) *float64 { return &v }
	tier := func(currency string, price float64) []TicketTier {
		return []TicketTier{{Name: "General", Price: p(price), Currency: currency}}
	}
	for _, tc := range []struct {
		name             string
		tiers            []TicketTier
		page, url, local string
		want             string
	}{
		{"$ en una ticketera argentina", tier("$", 25000), "", "https://www.venti.com.ar/evento/x", "UYU", "ARS"},
		{"$ en una ticketera uruguaya", tier("$", 1200), "", "https://redtickets.uy/evento/x", "ARS", "UYU"},
		{"sin moneda: la de la página", tier("", 35000), "ARS", "https://passline.com/eventos/x", "UYU", "ARS"},
		{"sin moneda ni pistas: la del país", tier("", 900), "", "https://passline.com/eventos/x", "UYU", "UYU"},
		{"ARTBAT en Venti: pesos marcados USD en una página USD", tier("USD", 226875), "USD", "https://venti.live/evento/artbat", "UYU", "ARS"},
		{"sin moneda en una página USD, monto en pesos", tier("", 70600), "USD", "https://venti.live/evento/colyn", "UYU", "ARS"},
		{"USD alto sin ticketera conocida: la del país", tier("USD", 5000), "", "https://passline.com/eventos/x", "UYU", "UYU"},
		{"un precio en dólares creíble queda", tier("USD", 60), "", "https://venti.live/evento/x", "UYU", "USD"},
		{"U$S son dólares", tier("U$S", 45), "", "https://redtickets.uy/x", "UYU", "USD"},
		{"$U son pesos uruguayos", tier("$U", 1500), "", "https://passline.com/x", "UYU", "UYU"},
		{"soldout.ar no define la moneda", tier("$", 50000), "", "https://soldout.ar/eventos/x", "UYU", "UYU"},
	} {
		got := FixTicketCurrencies(tc.tiers, tc.page, tc.url, tc.local)
		if got[0].Currency != tc.want {
			t.Errorf("%s: %q, se esperaba %q", tc.name, got[0].Currency, tc.want)
		}
		if tc.tiers[0].Currency == tc.want && tc.tiers[0].Currency != got[0].Currency {
			t.Errorf("%s: modificó la lista original", tc.name)
		}
	}
	if FixTicketCurrencies(nil, "", "", "UYU") != nil {
		t.Error("nil tiene que seguir siendo nil")
	}
	if CountryCurrency("ar") != "ARS" || CountryCurrency("") != "UYU" {
		t.Error("CountryCurrency")
	}
}
