package domain

import (
	"encoding/base64"
	"testing"
	"time"
)

func TestCrewFinderNearbyKeys(t *testing.T) {
	secret := []byte("secret")
	// 22:30 en Uruguay del 17/12 ya es el 18/12 en UTC.
	now := time.Date(2026, 12, 18, 1, 30, 0, 0, time.UTC)
	keys := CrewFinderNearbyKeys(secret, "22222222-2222-2222-2222-222222222222", now)
	if len(keys) != 2 || keys[0].Day != "2026-12-18" || keys[1].Day != "2026-12-19" {
		t.Fatalf("today and tomorrow in UTC, got %+v", keys)
	}
	for _, k := range keys {
		raw, err := base64.StdEncoding.DecodeString(k.Key)
		if err != nil || len(raw) != CrewFinderNearbyKeyBytes {
			t.Fatalf("key must be %d bytes in base64: %q", CrewFinderNearbyKeyBytes, k.Key)
		}
	}
	if keys[0].Key == keys[1].Key {
		t.Fatal("each day has its own key")
	}
	// La misma persona y el mismo día dan la misma clave en cualquier pedido.
	again := CrewFinderNearbyKeys(secret, "22222222-2222-2222-2222-222222222222", now.Add(23*time.Hour))
	if again[0] != keys[1] {
		t.Fatalf("tomorrow's key must not change: %+v vs %+v", again[0], keys[1])
	}
	if upper := CrewFinderNearbyKeys(secret, "22222222-2222-2222-2222-222222222222", now); upper[0] != keys[0] {
		t.Fatal("keys are stable")
	}
	other := CrewFinderNearbyKeys(secret, "33333333-3333-3333-3333-333333333333", now)
	if other[0].Key == keys[0].Key {
		t.Fatal("each person has their own key")
	}
	if CrewFinderNearbyKeys(nil, "x", now) != nil {
		t.Fatal("without a secret there are no keys")
	}
}

func TestCrewFinderNearbySecret(t *testing.T) {
	if got := string(CrewFinderNearbySecret(" explicit ", "jwt")); got != "explicit" {
		t.Fatalf("explicit secret wins, got %q", got)
	}
	derived := CrewFinderNearbySecret("", "jwt")
	if len(derived) != 32 || string(derived) == "jwt" {
		t.Fatal("derived from JWT_SECRET, never the JWT secret itself")
	}
	if CrewFinderNearbySecret("", "") != nil {
		t.Fatal("no secret, no keys")
	}
}
