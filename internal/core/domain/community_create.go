package domain

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MinCommunityNameRunes        = 3
	MaxCommunityNameRunes        = 80
	MaxCommunityDescriptionRunes = 500
	MaxCommunityZoneRunes        = 80
	maxCommunitySlugRunes        = 60
)

// communityCategories: las categorías que se pueden elegir al crear (la clave acepta la forma sin tilde).
var communityCategories = map[string]string{
	"electrónica": "electrónica",
	"electronica": "electrónica",
	"cachengue":   "cachengue",
	"reggaetón":   "reggaetón",
	"reggaeton":   "reggaetón",
	"general":     "general",
}

var countryCodePattern = regexp.MustCompile(`^[A-Z]{2}$`)

// CreateCommunityInput: lo que manda el front para crear una comunidad (POST /v1/communities).
type CreateCommunityInput struct {
	Name        string `json:"name"`
	Category    string `json:"category"`
	Zone        string `json:"zone"`
	CountryID   string `json:"countryId"`
	Description string `json:"description"`
}

func collapseSpaces(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

// Normalize limpia y valida el pedido. Devuelve ErrCommunityInvalid si algo no cumple.
func (in CreateCommunityInput) Normalize() (CreateCommunityInput, error) {
	out := CreateCommunityInput{
		Name:        collapseSpaces(in.Name),
		Zone:        collapseSpaces(in.Zone),
		CountryID:   strings.ToUpper(strings.TrimSpace(in.CountryID)),
		Description: strings.TrimSpace(in.Description),
	}
	category, ok := communityCategories[strings.ToLower(strings.TrimSpace(in.Category))]
	if !ok {
		return CreateCommunityInput{}, ErrCommunityInvalid
	}
	out.Category = category
	nameRunes := utf8.RuneCountInString(out.Name)
	descriptionRunes := utf8.RuneCountInString(out.Description)
	switch {
	case nameRunes < MinCommunityNameRunes || nameRunes > MaxCommunityNameRunes,
		descriptionRunes == 0 || descriptionRunes > MaxCommunityDescriptionRunes,
		utf8.RuneCountInString(out.Zone) > MaxCommunityZoneRunes,
		!countryCodePattern.MatchString(out.CountryID),
		CommunitySlug(out.Name) == "":
		return CreateCommunityInput{}, ErrCommunityInvalid
	}
	return out, nil
}

var slugAccents = strings.NewReplacer("á", "a", "à", "a", "ä", "a", "â", "a", "é", "e", "è", "e", "ë", "e", "ê", "e",
	"í", "i", "ì", "i", "ï", "i", "î", "i", "ó", "o", "ò", "o", "ö", "o", "ô", "o", "ú", "u", "ù", "u", "ü", "u", "û", "u",
	"ñ", "n", "ç", "c")

// CommunitySlug arma el slug de la URL a partir del nombre: minúsculas, sin tildes, palabras unidas con "-".
// Devuelve "" si el nombre no tiene letras ni números.
func CommunitySlug(name string) string {
	lowered := slugAccents.Replace(strings.ToLower(name))
	var b strings.Builder
	dash := false
	for _, r := range lowered {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
			continue
		}
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			dash = true
		}
	}
	slug := b.String()
	if utf8.RuneCountInString(slug) > maxCommunitySlugRunes {
		slug = strings.TrimRight(slug[:maxCommunitySlugRunes], "-")
	}
	return slug
}
