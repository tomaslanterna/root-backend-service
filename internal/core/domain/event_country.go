package domain

import "strings"

// Países donde root muestra eventos. Se guardan en events.country como ISO alfa-2.
const (
	CountryUruguay   = "UY"
	CountryArgentina = "AR"

	// DefaultEventCountry es el país de un pedido que no lo indica (apps y copias guardadas anteriores al filtro) y
	// el de los eventos que no lo tienen cargado.
	DefaultEventCountry = CountryUruguay
)

// ParseEventCountry normaliza un país de eventos ("ar" -> "AR"). Vacío es DefaultEventCountry; false si no es uno
// de los países donde hay eventos.
func ParseEventCountry(raw string) (string, bool) {
	switch country := strings.ToUpper(strings.TrimSpace(raw)); country {
	case "":
		return DefaultEventCountry, true
	case CountryUruguay, CountryArgentina:
		return country, true
	default:
		return "", false
	}
}

// EventZone es una opción del filtro de ubicación: una zona con eventos próximos y cuántos hay.
type EventZone struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}
