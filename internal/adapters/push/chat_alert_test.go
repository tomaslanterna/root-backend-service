package push

import (
	"root-backend-service/internal/core/domain"
	"testing"
)

func TestChatMessageAlert(t *testing.T) {
	cases := []struct {
		name        string
		job         domain.PushJob
		title, body string
	}{
		{"directo", domain.PushJob{SenderName: "Lucía", MessageType: domain.MessageTypeText, Content: "Hola"}, "Lucía", "Hola"},
		{"crew", domain.PushJob{SenderName: "Lucía", ChatName: "Los de siempre", MessageType: domain.MessageTypeText, Content: "Vamos?"}, "Los de siempre", "Lucía: Vamos?"},
		{"crew con foto", domain.PushJob{SenderName: "Lucía", ChatName: "Los de siempre", MessageType: domain.MessageTypeImage}, "Los de siempre", "Lucía: 📷 Envió una foto"},
		{"crew sin nombre de quien manda", domain.PushJob{ChatName: "Los de siempre", MessageType: domain.MessageTypeText, Content: "ok"}, "Los de siempre", "Alguien: ok"},
		{"nombre de crew en blanco", domain.PushJob{SenderName: "Lucía", ChatName: "   ", MessageType: domain.MessageTypeText, Content: "ok"}, "Lucía", "ok"},
	}
	for _, tc := range cases {
		title, body := chatMessageAlert(tc.job)
		if title != tc.title || body != tc.body {
			t.Errorf("%s: got %q / %q, want %q / %q", tc.name, title, body, tc.title, tc.body)
		}
	}
}
