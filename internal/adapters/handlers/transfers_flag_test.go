package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"root-backend-service/internal/core/domain"
)

func TestTransfersAccessMode(t *testing.T) {
	for value, want := range map[string]TransfersMode{
		"": TransfersAdminOnly, "admin": TransfersAdminOnly, " ADMIN ": TransfersAdminOnly, "cualquiera": TransfersAdminOnly,
		"true": TransfersEveryone, "TRUE": TransfersEveryone, " 1 ": TransfersEveryone, "sí": TransfersEveryone, "all": TransfersEveryone,
		"false": TransfersOff, "0": TransfersOff, "off": TransfersOff, "No": TransfersOff,
	} {
		t.Setenv("TRANSFERS_ENABLED", value)
		if got := TransfersAccessMode(); got != want {
			t.Errorf("TRANSFERS_ENABLED=%q: got %q, want %q", value, got, want)
		}
	}
}

type failingAccess struct{}

func (failingAccess) ViewerAccess(context.Context, string) (domain.ViewerAccess, error) {
	return domain.ViewerAccess{}, errors.New("db down")
}

func TestRequireTransfersAccess(t *testing.T) {
	const regularUser = "eeeeeeee-eeee-eeee-eeee-eeeeeeeeeeee"
	const bannedAdmin = "ffffffff-ffff-ffff-ffff-ffffffffffff"
	access := accessFake{
		adminUser:   {UserID: adminUser, Role: "ADMIN"},
		regularUser: {UserID: regularUser, Role: "USER"},
		bannedAdmin: {UserID: bannedAdmin, Role: "ADMIN", Unavailable: true},
	}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	call := func(mw func(http.Handler) http.Handler, userID string) int {
		req := httptest.NewRequest(http.MethodGet, "/v1/transfers", nil)
		if userID != "" {
			req = req.WithContext(context.WithValue(req.Context(), UserIDKey, userID))
		}
		rec := httptest.NewRecorder()
		mw(next).ServeHTTP(rec, req)
		return rec.Code
	}

	cases := []struct {
		mode, user string
		want       int
	}{
		{"", adminUser, http.StatusTeapot},
		{"", regularUser, http.StatusNotFound},
		{"", bannedAdmin, http.StatusNotFound},
		{"", "99999999-9999-9999-9999-999999999999", http.StatusNotFound},
		{"", "", http.StatusNotFound},
		{"admin", adminUser, http.StatusTeapot},
		{"admin", regularUser, http.StatusNotFound},
		{"true", regularUser, http.StatusTeapot},
		{"off", adminUser, http.StatusNotFound},
	}
	for _, c := range cases {
		t.Setenv("TRANSFERS_ENABLED", c.mode)
		if got := call(requireTransfersAccess(access), c.user); got != c.want {
			t.Errorf("mode=%q user=%q: got %d, want %d", c.mode, c.user, got, c.want)
		}
	}

	t.Setenv("TRANSFERS_ENABLED", "")
	if got := call(requireTransfersAccess(nil), adminUser); got != http.StatusNotFound {
		t.Errorf("sin repositorio: got %d, want 404", got)
	}
	if got := call(requireTransfersAccess(failingAccess{}), adminUser); got == http.StatusTeapot || got == http.StatusNotFound {
		t.Errorf("con la base caída no tiene que dejar pasar ni decir que no existe: got %d", got)
	}
}
