package handlers

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTransfersEnabledFlag(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "0": false, "true": true, "TRUE": true, " 1 ": true, "sí": true} {
		t.Setenv("TRANSFERS_ENABLED", value)
		if got := TransfersEnabled(); got != want {
			t.Errorf("TRANSFERS_ENABLED=%q: got %v, want %v", value, got, want)
		}
	}
}

func TestRequireTransfersEnabled(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	h := requireTransfersEnabled(next)

	t.Setenv("TRANSFERS_ENABLED", "")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/transfers", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled: got %d, want 404", rec.Code)
	}

	t.Setenv("TRANSFERS_ENABLED", "true")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/transfers", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("enabled: got %d, want the real handler", rec.Code)
	}
}
