package domain

import (
	"errors"
	"strings"
	"testing"
)

// Los mismos casos están en src/lib/rrppTicketLink.test.mjs de la app.
func TestNormalizeRRPPTicketURL(t *testing.T) {
	long := "https://tickets.com/" + strings.Repeat("a", RRPPTicketURLMaxLength)
	cases := []struct {
		in   string
		want string // "" si se rechaza
	}{
		{"https://www.redtickets.uy/evento/123?rp=vale", "https://www.redtickets.uy/evento/123?rp=vale"},
		{"  HTTPS://Tickets.Example.COM/Evento  ", "https://tickets.example.com/Evento"},
		{"https://passline.com:443/x", "https://passline.com:443/x"},
		{"https://entraste.com.uy/e/fiesta#comprar", "https://entraste.com.uy/e/fiesta#comprar"},
		{"", ""},
		{"   ", ""},
		{"http://tickets.com/x", ""},
		{"javascript:alert(1)", ""},
		{"data:text/html,hola", ""},
		{"https:tickets.com", ""},
		{"https://", ""},
		{"https://localhost/x", ""},
		{"https://tickets/x", ""},
		{"https://user:pass@tickets.com/x", ""},
		{"https://tickets.com/a b", ""},
		{"https://tickets.com/\tx", ""},
		{"https://[::1]/x", ""},
		{"tickets.com/x", ""},
		{long, ""},
	}
	for _, tc := range cases {
		got, err := NormalizeRRPPTicketURL(tc.in)
		if tc.want == "" {
			var validation *ValidationError
			if !errors.As(err, &validation) {
				t.Errorf("%q: expected a validation error, got %q %v", tc.in, got, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("%q: got %q %v, want %q", tc.in, got, err, tc.want)
		}
	}
}
