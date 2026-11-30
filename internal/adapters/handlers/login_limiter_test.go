package handlers

import (
	"testing"
	"time"
)

func TestLoginFailureLimiter(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	l := newLoginFailureLimiter()
	l.now = func() time.Time { return now }
	for i := 0; i < 9; i++ {
		l.Fail("Juan@Mail.com ")
	}
	if l.Blocked("juan@mail.com") {
		t.Fatal("blocked before 10 failures")
	}
	l.Fail("juan@mail.com")
	if !l.Blocked("JUAN@mail.com") {
		t.Fatal("not blocked after 10 failures (case/space-insensitive)")
	}
	if l.Blocked("otra@mail.com") {
		t.Fatal("other email blocked")
	}
	now = now.Add(15 * time.Minute)
	if l.Blocked("juan@mail.com") {
		t.Fatal("still blocked after the window")
	}
	l.Fail("juan@mail.com")
	l.Succeed("juan@mail.com")
	if _, ok := l.entries["juan@mail.com"]; ok {
		t.Fatal("success should clear failures")
	}
}
