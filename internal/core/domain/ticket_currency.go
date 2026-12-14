package domain

import (
	"net/url"
	"strings"
)

// MaxUSDTicketPrice es el precio más alto creíble en dólares para una entrada. Arriba de eso, un precio marcado
// "USD" está en pesos: en diciembre de 2026 Venti mostraba ARTBAT a "226.875 USD" y COLYN a "54.450 USD" en
// Punta del Este, que eran pesos argentinos.
const MaxUSDTicketPrice = 1500

// TicketCurrencyCode lee una moneda como la escriben las ticketeras y Gemini. Vacío cuando es ambigua ("$") o
// desconocida.
func TicketCurrencyCode(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.NewReplacer(" ", "", ".", "").Replace(s)
	switch s {
	case "USD", "US$", "U$S", "U$D", "U$", "DOLAR", "DOLARES", "DÓLARES", "DÓLAR", "USDOLLAR":
		return "USD"
	case "ARS", "AR$", "$AR", "ARG", "PESOSARGENTINOS":
		return "ARS"
	case "UYU", "$U", "UY$", "$UY", "PESOSURUGUAYOS":
		return "UYU"
	}
	return ""
}

// SellerCurrency es la moneda en la que cobra una ticketera, por su dominio: .ar cobra en pesos argentinos y .uy en
// pesos uruguayos. Venti (venti.live) cobra en pesos argentinos en los dos países: sus páginas de Punta del Este
// declaran "USD" junto a montos en pesos (COLYN: "70600" USD; una de CABA dice ARS). Vacío cuando el dominio no lo
// dice (passline.com y soldout.ar venden en los dos países: soldout.ar es argentino pero lista Punta del Este).
func SellerCurrency(ticketURL string) string {
	u, err := url.Parse(ticketURL)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "venti.live" || strings.HasSuffix(host, ".venti.live"):
		return "ARS"
	case host == "soldout.ar" || strings.HasSuffix(host, ".soldout.ar"):
		return ""
	case strings.HasSuffix(host, ".ar"):
		return "ARS"
	case strings.HasSuffix(host, ".uy"):
		return "UYU"
	}
	return ""
}

// CountryCurrency es la moneda de un precio escrito como "$" en un evento del país. Un evento sin país es de
// Uruguay.
func CountryCurrency(country string) string {
	if strings.EqualFold(strings.TrimSpace(country), CountryArgentina) {
		return "ARS"
	}
	return "UYU"
}

// FixTicketCurrencies le pone a cada lote una moneda ISO. Un lote sin moneda (o con "$" solo) toma la que declara
// la página de entradas, después la de la ticketera y después la del país (countryCurrency). Un precio "USD" mayor
// que MaxUSDTicketPrice se toma como pesos de la misma forma (la moneda de la página si dice una que no es USD; si
// no, la de la ticketera o la del país). Devuelve una lista nueva y conserva nil.
func FixTicketCurrencies(tiers []TicketTier, pageCurrency, ticketURL, countryCurrency string) []TicketTier {
	if tiers == nil {
		return nil
	}
	page := TicketCurrencyCode(pageCurrency)
	local := firstCurrency(nonUSD(page), SellerCurrency(ticketURL), countryCurrency)
	out := make([]TicketTier, len(tiers))
	for n, t := range tiers {
		code := TicketCurrencyCode(t.Currency)
		if code == "" {
			code = firstCurrency(page, local)
		}
		if code == "USD" && t.Price != nil && *t.Price > MaxUSDTicketPrice {
			code = local
		}
		t.Currency = code
		out[n] = t
	}
	return out
}

func nonUSD(code string) string {
	if code == "USD" {
		return ""
	}
	return code
}

func firstCurrency(codes ...string) string {
	for _, c := range codes {
		if c != "" {
			return c
		}
	}
	return ""
}
