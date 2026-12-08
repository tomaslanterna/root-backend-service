package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

// El front lee pendingFollowRequests del resumen de GET /v1/notifications (contador de Ajustes).
func TestNotificationPageExposesPendingFollowRequests(t *testing.T) {
	raw, err := json.Marshal(NotificationPage{Data: []Notification{}, PendingFollowRequests: 3})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"pendingFollowRequests":3`) {
		t.Fatalf("missing pendingFollowRequests: %s", raw)
	}
}

func TestFollowRequestNotificationKinds(t *testing.T) {
	if FollowRequestNotificationType != "social.follow_request" || FollowAcceptedNotificationType != "social.follow_accepted" {
		t.Fatalf("the front routes by these types: %q %q", FollowRequestNotificationType, FollowAcceptedNotificationType)
	}
	// Por quien pide (no por solicitud): cancelar y volver a pedir no repite el aviso.
	if FollowRequestDedupeKey("u1") != FollowRequestDedupeKey("u1") || FollowRequestDedupeKey("u1") == FollowRequestDedupeKey("u2") {
		t.Fatal("dedupe key must be stable per requester")
	}
	if FollowAcceptedDedupeKey("u1") == FollowRequestDedupeKey("u1") {
		t.Fatal("accepted and request keys must differ")
	}
}
