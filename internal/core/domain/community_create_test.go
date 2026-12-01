package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestCommunitySlug(t *testing.T) {
	cases := map[string]string{
		"Techno del Este":        "techno-del-este",
		"  Reggaetón   Ñandú! ":  "reggaeton-nandu",
		"Electrónica & House 24": "electronica-house-24",
		"🔥🔥":                     "",
		"---":                    "",
	}
	for name, want := range cases {
		if got := CommunitySlug(name); got != want {
			t.Errorf("CommunitySlug(%q) = %q, want %q", name, got, want)
		}
	}
	if got := CommunitySlug(strings.Repeat("ab ", 40)); len(got) > maxCommunitySlugRunes || strings.HasSuffix(got, "-") {
		t.Errorf("long slug not trimmed: %q", got)
	}
}

func TestCreateCommunityInputNormalize(t *testing.T) {
	valid := CreateCommunityInput{Name: "  Techno   del Este ", Category: "Electronica", Zone: " Punta ", CountryID: "uy", Description: " Fiestas "}
	got, err := valid.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Techno del Este" || got.Category != "electrónica" || got.Zone != "Punta" || got.CountryID != "UY" || got.Description != "Fiestas" {
		t.Fatalf("unexpected normalization: %+v", got)
	}

	invalid := []CreateCommunityInput{
		{Name: "ab", Category: "general", CountryID: "UY", Description: "x"},
		{Name: strings.Repeat("a", MaxCommunityNameRunes+1), Category: "general", CountryID: "UY", Description: "x"},
		{Name: "Techno", Category: "cumbia", CountryID: "UY", Description: "x"},
		{Name: "Techno", Category: "general", CountryID: "URY", Description: "x"},
		{Name: "Techno", Category: "general", CountryID: "UY", Description: "   "},
		{Name: "Techno", Category: "general", CountryID: "UY", Description: strings.Repeat("a", MaxCommunityDescriptionRunes+1)},
		{Name: "Techno", Category: "general", CountryID: "UY", Description: "x", Zone: strings.Repeat("a", MaxCommunityZoneRunes+1)},
		{Name: "🔥🔥🔥", Category: "general", CountryID: "UY", Description: "x"},
	}
	for _, in := range invalid {
		if _, err := in.Normalize(); !errors.Is(err, ErrCommunityInvalid) {
			t.Errorf("expected invalid for %+v, got %v", in, err)
		}
	}
}
