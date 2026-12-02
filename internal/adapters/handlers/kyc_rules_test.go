package handlers

import "testing"

func TestKycDeterministicChecks(t *testing.T) {
	cases := []struct {
		expected, extracted string
		want                bool
	}{
		{"1.234.567-8", "12345678", true},
		{"12345678", "1.234.567-8", true},
		{"12345678", "87654321", false},
		{"12345678", "", false},
		{"", "99999999", true}, // sin documento registrado no hay con qué comparar
	}
	for _, c := range cases {
		if got := kycSameDocument(c.expected, c.extracted); got != c.want {
			t.Errorf("kycSameDocument(%q, %q) = %v, want %v", c.expected, c.extracted, got, c.want)
		}
	}
	if !kycSameCountry("UY", "uy") || kycSameCountry("UY", "AR") || !kycSameCountry("", "AR") {
		t.Error("kycSameCountry no compara bien")
	}
	for status, want := range map[string]bool{"CREATED": true, "DOCUMENT_UPLOADED": true, "FACE_UPLOADED": true, "PROCESSING": false, "APPROVED": false, "FAILED": false, "REJECTED": false} {
		if kycSessionEditable(status) != want {
			t.Errorf("kycSessionEditable(%s) != %v", status, want)
		}
	}
}
