package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestNormalizeBio(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"vacía":                   {"  \n ", ""},
		"espacios de más":         {"  Techno   y mate  ", "Techno y mate"},
		"renglones vacíos":        {"Techno\r\n\r\n\nMontevideo ", "Techno\nMontevideo"},
		"control y dirección":     {"a\x00b\u202Ec", "a bc"},
		"emoji compuesto":         {"👩‍🎤 dj", "👩‍🎤 dj"},
		"del quinto en adelante":  {"1\n2\n3\n4\n5\n6\n7", "1\n2\n3\n4\n5 6 7"},
		"justo el máximo (runas)": {strings.Repeat("ñ", MaxBioLength), strings.Repeat("ñ", MaxBioLength)},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := NormalizeBio(c.in)
			if err != nil || got != c.want {
				t.Fatalf("NormalizeBio(%q) = %q, %v; want %q", c.in, got, err, c.want)
			}
		})
	}
	if _, err := NormalizeBio(strings.Repeat("a", MaxBioLength+1)); !errors.Is(err, ErrBioTooLong) {
		t.Fatalf("err = %v, want ErrBioTooLong", err)
	}
}
