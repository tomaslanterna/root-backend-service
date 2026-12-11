package postgres

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Migración 00008: una notificación por chat que se actualiza y sube con cada mensaje.
// Corre en un esquema aislado (PUSH_TEST_DATABASE_URL).
func TestChatNotificationGroupingPostgresIntegration(t *testing.T) {
	dsn := os.Getenv("PUSH_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set PUSH_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "chat_notif_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.ExecContext(ctx, `CREATE SCHEMA `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := admin.Exec(`DROP SCHEMA ` + pq.QuoteIdentifier(schema) + ` CASCADE`); err != nil {
			t.Errorf("isolated schema cleanup: %v", err)
		}
	}()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	params := parsed.Query()
	params.Set("search_path", schema)
	parsed.RawQuery = params.Encode()
	db, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `SET search_path TO `+pq.QuoteIdentifier(schema)); err != nil {
		t.Fatal(err)
	}
	var actualSchema string
	if err := db.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&actualSchema); err != nil || actualSchema != schema {
		t.Fatalf("refusing to run fixtures outside the isolated schema: %q (%v)", actualSchema, err)
	}
	for _, statement := range []string{
		`CREATE TABLE users(id UUID PRIMARY KEY,name TEXT,username TEXT)`,
		`CREATE TABLE messages(id UUID PRIMARY KEY,chat_id UUID NOT NULL,sender_id UUID NOT NULL,content TEXT,type TEXT)`,
		`CREATE TABLE chat_participants(chat_id UUID,user_id UUID,PRIMARY KEY(chat_id,user_id))`,
		`CREATE TABLE message_receipts(message_id UUID,user_id UUID,delivered_at TIMESTAMPTZ,read_at TIMESTAMPTZ,PRIMARY KEY(message_id,user_id))`,
		`CREATE TABLE squads(id UUID PRIMARY KEY,name TEXT,chat_room_id UUID)`,
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := NewPushRepository(db).InitSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := NewNotificationRepository(db).InitSchema(ctx); err != nil {
		t.Fatal(err)
	}

	alice, bob, carla := uuid.NewString(), uuid.NewString(), uuid.NewString()
	crewChat, directChat := uuid.NewString(), uuid.NewString()
	for _, u := range []struct{ id, name string }{{alice, "Alice"}, {bob, "Bob"}, {carla, "Carla"}} {
		if _, err := db.ExecContext(ctx, `INSERT INTO users(id,name,username) VALUES($1,$2,lower($2))`, u.id, u.name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO squads(id,name,chat_room_id) VALUES($1,'Los de siempre',$2)`, uuid.NewString(), crewChat); err != nil {
		t.Fatal(err)
	}
	for _, p := range [][2]string{{crewChat, alice}, {crewChat, bob}, {crewChat, carla}, {directChat, alice}, {directChat, bob}} {
		if _, err := db.ExecContext(ctx, `INSERT INTO chat_participants VALUES($1,$2)`, p[0], p[1]); err != nil {
			t.Fatal(err)
		}
	}
	send := func(chat, sender, content string) string {
		t.Helper()
		id := uuid.NewString()
		if _, err := db.ExecContext(ctx, `INSERT INTO messages(id,chat_id,sender_id,content,type) VALUES($1,$2,$3,$4,'text')`, id, chat, sender, content); err != nil {
			t.Fatal(err)
		}
		return id
	}

	// Mensajes de antes de la migración: uno por fila (función de InitSchema).
	send(crewChat, alice, "viejo 1")
	send(crewChat, alice, "viejo 2")
	if _, err := db.ExecContext(ctx, `UPDATE notifications SET created_at=NOW()-CASE WHEN body='viejo 1' THEN INTERVAL '2 minutes' ELSE INTERVAL '1 minute' END`); err != nil {
		t.Fatal(err)
	}

	up, err := os.ReadFile("migrations/sql/00008_notificaciones_de_chat_agrupadas.sql")
	if err != nil {
		t.Fatal(err)
	}
	upSQL := strings.SplitN(strings.SplitN(string(up), "-- +goose Up", 2)[1], "-- +goose Down", 2)[0]
	if _, err := db.ExecContext(ctx, upSQL); err != nil {
		t.Fatalf("migration up: %v", err)
	}

	type row struct {
		title, body, count, messageID string
		read                          bool
	}
	rowsFor := func(user string) []row {
		t.Helper()
		rows, err := db.QueryContext(ctx, `SELECT title,body,COALESCE(data->>'count',''),COALESCE(data->>'message_id',''),read_at IS NOT NULL
 FROM notifications WHERE user_id=$1 AND type='chat.message' ORDER BY created_at DESC`, user)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.title, &r.body, &r.count, &r.messageID, &r.read); err != nil {
				t.Fatal(err)
			}
			out = append(out, r)
		}
		return out
	}

	if got := rowsFor(bob); len(got) != 1 || got[0].count != "2" || got[0].body != "viejo 2" {
		t.Fatalf("old rows must collapse into one per chat, got %+v", got)
	}

	for i := 0; i < 50; i++ {
		send(crewChat, carla, "spam")
	}
	last := send(crewChat, alice, "¿Dónde están?")
	got := rowsFor(bob)
	if len(got) != 1 {
		t.Fatalf("expected one crew notification, got %d", len(got))
	}
	if got[0].title != "Los de siempre" || got[0].body != "Alice: ¿Dónde están?" || got[0].count != "53" || got[0].read || got[0].messageID != last {
		t.Fatalf("unexpected crew notification: %+v", got[0])
	}

	// Un mensaje directo queda arriba, en su propia fila, con el nombre de quien lo manda.
	send(directChat, alice, "hola")
	got = rowsFor(bob)
	if len(got) != 2 || got[0].title != "Alice" || got[0].body != "hola" || got[0].count != "1" || got[1].title != "Los de siempre" {
		t.Fatalf("unexpected order or direct notification: %+v", got)
	}

	// Leer el chat marca leída su notificación; el próximo mensaje la reabre con contador 1 y la sube.
	messages := NewMessageRepository(db)
	if err := messages.MarkMessagesRead(ctx, crewChat, bob); err != nil {
		t.Fatal(err)
	}
	if got = rowsFor(bob); !got[1].read || got[0].read {
		t.Fatalf("only the crew notification must be read: %+v", got)
	}
	send(crewChat, carla, "llegué")
	got = rowsFor(bob)
	if got[0].title != "Los de siempre" || got[0].count != "1" || got[0].read || got[0].body != "Carla: llegué" {
		t.Fatalf("new message after reading must reopen with count 1: %+v", got[0])
	}

	// Confirmar lectura de mensajes que no son el último no la marca; el último sí.
	older := send(crewChat, alice, "uno")
	newest := send(crewChat, alice, "dos")
	if err := messages.AcknowledgeMessages(ctx, crewChat, bob, []string{older}, true); err != nil {
		t.Fatal(err)
	}
	if got = rowsFor(bob); got[0].read {
		t.Fatal("acknowledging an older message must not mark the group read")
	}
	if err := messages.AcknowledgeMessages(ctx, crewChat, bob, []string{newest}, true); err != nil {
		t.Fatal(err)
	}
	if got = rowsFor(bob); !got[0].read {
		t.Fatal("acknowledging the latest message must mark the group read")
	}

	// Quien manda no se notifica a sí mismo.
	for _, r := range rowsFor(alice) {
		if r.title == "Alice" {
			t.Fatalf("sender got their own notification: %+v", r)
		}
	}
}
