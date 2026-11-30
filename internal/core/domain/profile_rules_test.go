package domain

import (
	"testing"
	"time"
)

func TestValidUsername(t *testing.T) {
	for name, want := range map[string]bool{
		"juan.perez": true, "raver_99": true, "ana": true,
		"me": false, "admin": false, "ab": false, "Juan": false, "juan perez": false, ".juan": false, "juan.": false,
		"eliminado_abc123": false, "juan<script>": false, "josé": false, "abcdefghijabcdefghijabcdefghija": false,
	} {
		if got := ValidUsername(name); got != want {
			t.Errorf("ValidUsername(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestValidDob(t *testing.T) {
	now := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for dob, want := range map[string]bool{"2000-05-17": true, "1899-12-31": false, "2027-01-01": false, "17/05/2000": false, "": false} {
		if got := ValidDob(dob, now); got != want {
			t.Errorf("ValidDob(%q) = %v, want %v", dob, got, want)
		}
	}
}
