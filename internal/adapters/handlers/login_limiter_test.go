package handlers

import (
	"strconv"
	"testing"
	"time"
)

func TestLoginFailureLimiter(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	l := newLoginFailureLimiter()
	l.now = func() time.Time { return now }
	for i := 0; i < 10; i++ {
		if !l.Allow("Juan@Mail.com ") {
			t.Fatalf("blocked at attempt %d", i+1)
		}
	}
	if l.Allow("JUAN@mail.com") {
		t.Fatal("not blocked after 10 attempts (case/space-insensitive)")
	}
	if !l.Allow("otra@mail.com") {
		t.Fatal("other email blocked")
	}
	now = now.Add(15 * time.Minute)
	if !l.Allow("juan@mail.com") {
		t.Fatal("still blocked after the window")
	}
	l.Succeed("juan@mail.com")
	if _, ok := l.entries["juan@mail.com"]; ok {
		t.Fatal("success should clear the attempts")
	}
}

// Llenar la memoria con emails inventados no puede desbloquear la cuenta que se está atacando.
func TestLoginLimiterKeepsBlockedAccountsWhenFull(t *testing.T) {
	l := newLoginFailureLimiter()
	l.maxEntries = 20
	for i := 0; i < l.maxFailures; i++ {
		l.Allow("victima@mail.com")
	}
	for i := 0; i < 500; i++ {
		l.Allow("inventado" + strconv.Itoa(i) + "@mail.com")
	}
	if len(l.entries) > l.maxEntries {
		t.Fatalf("%d entradas, el tope es %d", len(l.entries), l.maxEntries)
	}
	if l.Allow("victima@mail.com") {
		t.Fatal("se desbloqueó llenando la memoria")
	}
}
