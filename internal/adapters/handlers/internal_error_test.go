package handlers

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRespondWithInternalErrorHidesDetailAndLogsIt(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/chats", nil)
	respondWithInternalError(rec, req, "No se pudieron cargar los chats", errors.New(`pq: relation "chats" does not exist`))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "pq:") || !strings.Contains(rec.Body.String(), "No se pudieron cargar los chats") {
		t.Fatalf("respuesta inesperada: %s", rec.Body.String())
	}
	if !strings.Contains(logs.String(), `relation "chats" does not exist`) || !strings.Contains(logs.String(), "/v1/chats") {
		t.Fatalf("el detalle debería quedar en el log: %q", logs.String())
	}
}

// Sin sesión en el contexto, los handlers de chats responden 401 (o 400 si antes falla la validación del id)
// en vez de entrar en pánico por la aserción de tipo.
func TestChatHandlersWithoutSessionReturn401(t *testing.T) {
	chats := &ChatHandler{}
	for name, handler := range map[string]http.HandlerFunc{
		"GetMessages":      chats.GetMessages,
		"SendMessage":      chats.SendMessage,
		"MarkMessagesRead": chats.MarkMessagesRead,
		"GetUserChats":     chats.GetUserChats,
		"GetChatByID":      chats.GetChatByID,
		"CreateDirectChat": chats.CreateDirectChat,
	} {
		rec := httptest.NewRecorder()
		handler(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}")))
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status = %d", name, rec.Code)
		}
	}
}
