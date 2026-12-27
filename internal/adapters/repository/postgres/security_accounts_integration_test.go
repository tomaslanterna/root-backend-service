package postgres_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"root-backend-service/internal/adapters/repository/postgres"
	"root-backend-service/internal/core/domain"
)

func (d *fullDB) transfer(seller, buyer, status string) string {
	d.t.Helper()
	id := uuid.NewString()
	d.exec(`INSERT INTO transfers(id, event_id, seller_id, buyer_id, status, price_agreed, service_fee) VALUES ($1, $2, $3, NULLIF($4, ''), $5, 1000, 150)`,
		id, uuid.NewString(), seller, buyer, status)
	return id
}

func (d *fullDB) text(query string, args ...interface{}) string {
	d.t.Helper()
	var s string
	if err := d.QueryRowContext(d.ctx, query, args...).Scan(&s); err != nil {
		d.t.Fatalf("%s: %v", query, err)
	}
	return s
}

func mpAccount(userID, providerUserID string) domain.PaymentAccount {
	return domain.PaymentAccount{UserID: userID, Provider: "mercadopago", ProviderUserID: providerUserID, Country: "UY", AccessTokenEnc: "enc:" + providerUserID}
}

// Con una venta en curso no se cambia la cuenta de Mercado Pago: el reembolso solo sale de la que cobró.
func TestSecurityOpenSalesKeepThePaymentAccount(t *testing.T) {
	d := openFullSchema(t)
	repo := postgres.NewPaymentAccountRepository(d.DB)
	seller, buyer := d.user("vende"), d.user("compra")
	if _, err := repo.SaveConnected(d.ctx, mpAccount(seller, "111")); err != nil {
		t.Fatal(err)
	}
	sale := d.transfer(seller, buyer, "PAID")

	if _, err := repo.SaveConnected(d.ctx, mpAccount(seller, "222")); !errors.Is(err, domain.ErrPaymentAccountHasOpenTransfers) {
		t.Fatalf("cambiar de cuenta con una venta pagada: %v", err)
	}
	if got := d.text(`SELECT provider_user_id FROM payment_accounts WHERE user_id = $1::uuid`, seller); got != "111" {
		t.Fatalf("la cuenta quedó en %s", got)
	}
	// Volver a conectar la misma sigue andando (token vencido), y sin ventas en curso se puede cambiar.
	if _, err := repo.SaveConnected(d.ctx, mpAccount(seller, "111")); err != nil {
		t.Fatalf("reconectar la misma cuenta: %v", err)
	}
	d.exec(`UPDATE transfers SET status = 'COMPLETED' WHERE id = $1`, sale)
	if _, err := repo.SaveConnected(d.ctx, mpAccount(seller, "222")); err != nil {
		t.Fatalf("cambiar de cuenta sin ventas en curso: %v", err)
	}
}

// Un pago en efectivo aprobado días después, con el webhook perdido, lo tiene que encontrar la conciliación.
func TestSecurityOldPendingPaymentsAreReconciled(t *testing.T) {
	d := openFullSchema(t)
	seller, buyer := d.user("vende"), d.user("compra")
	pending := d.transfer(seller, buyer, "PAYMENT_PENDING")
	d.exec(`UPDATE transfers SET updated_at = NOW() - INTERVAL '10 days' WHERE id = $1`, pending)
	for i := 0; i < 3; i++ {
		d.transfer(seller, buyer, "COMPLETED")
	}
	got, err := postgres.NewTransferRepository(d.DB).ListReconcileCandidates(d.ctx, time.Now().Add(-72*time.Hour), 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, transfer := range got {
		if transfer.ID == pending {
			return
		}
	}
	t.Fatalf("el pago pendiente viejo no está entre %d candidatas", len(got))
}

// Con más de 50 publicaciones ajenas, las operaciones propias siguen en la lista.
func TestSecurityOwnTransfersAreNotPushedOut(t *testing.T) {
	d := openFullSchema(t)
	me, other := d.user("yo"), d.user("otra")
	mine := d.transfer(other, me, "PAID")
	d.exec(`UPDATE transfers SET created_at = NOW() - INTERVAL '5 days' WHERE id = $1`, mine)
	for i := 0; i < 55; i++ {
		d.transfer(other, "", "AVAILABLE")
	}
	got, err := postgres.NewTransferRepository(d.DB).GetTransfers(d.ctx, nil, me)
	if err != nil {
		t.Fatal(err)
	}
	for _, transfer := range got {
		if transfer.ID == mine {
			return
		}
	}
	t.Fatalf("la entrada que pagó no aparece entre %d", len(got))
}

// Abrir un chat con alguien no puede dar su email.
func TestSecurityChatParticipantsHideEmail(t *testing.T) {
	d := openFullSchema(t)
	a, b := d.user("ana"), d.user("beto")
	chatID := uuid.NewString()
	d.exec(`INSERT INTO chats(id, type, last_message) VALUES ($1::uuid, 'DIRECT', '')`, chatID)
	d.exec(`INSERT INTO chat_participants(chat_id, user_id) VALUES ($1::uuid, $2::uuid), ($1::uuid, $3::uuid)`, chatID, a, b)
	chat, err := postgres.NewChatRepository(d.DB).GetChatByID(d.ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if len(chat.Participants) != 2 {
		t.Fatalf("participantes: %d", len(chat.Participants))
	}
	for _, p := range chat.Participants {
		if p.Email != "" || p.Role != "" {
			t.Errorf("el chat expone email %q y rol %q", p.Email, p.Role)
		}
		if p.Username == "" {
			t.Errorf("falta el usuario de %s", p.ID)
		}
	}
}

// El link para cambiar la contraseña va a la dirección de la cuenta, no a la que escribió quien lo pidió.
func TestSecurityPasswordResetGoesToTheAccountEmail(t *testing.T) {
	d := openFullSchema(t)
	victim := d.user("victima")
	d.exec(`UPDATE users SET email = 'Victima@example.com', password_hash = $2 WHERE id = $1::uuid`, victim, "$2a$10$"+strings.Repeat("a", 53))
	repo := postgres.NewPasswordRecoveryRepository(d.DB)
	for _, typed := range []string{"victima@EXAMPLE.com", "nadie@example.com"} {
		if err := repo.QueuePasswordReset(d.ctx, uuid.NewString(), typed, strings.Repeat("a", 64)[:63]+typed[:1], time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	if got := d.text(`SELECT email FROM password_reset_deliveries WHERE user_id = $1::uuid`, victim); got != "Victima@example.com" {
		t.Fatalf("el correo sale a %q", got)
	}
	if n := d.count(`SELECT COUNT(*) FROM password_reset_deliveries WHERE user_id IS NULL AND email = 'nadie@example.com'`); n != 1 {
		t.Fatalf("un email sin cuenta tiene que seguir quedando registrado igual, hay %d", n)
	}
}

// El email no distingue mayúsculas: si no, "Ana@" y "ana@" son dos cuentas y ninguna puede recuperar la contraseña.
func TestSecurityEmailLookupIgnoresCase(t *testing.T) {
	d := openFullSchema(t)
	id := d.user("ana")
	repo := postgres.NewUserRepository(d.DB)
	user, err := repo.GetUserByEmail(d.ctx, "ANA@Example.com")
	if err != nil || user.ID != id {
		t.Fatalf("buscar con otras mayúsculas: %+v, %v", user, err)
	}
	// Si ya había dos cuentas así, cada una sigue entrando con la suya, y una variante que no es de nadie no elige.
	other := uuid.NewString()
	d.exec(`INSERT INTO users(id, email, name, username) VALUES ($1::uuid, 'Ana@example.com', 'Ana', 'ana2')`, other)
	if user, err = repo.GetUserByEmail(d.ctx, "Ana@example.com"); err != nil || user.ID != other {
		t.Fatalf("la coincidencia exacta manda: %+v, %v", user, err)
	}
	if user, err = repo.GetUserByEmail(d.ctx, "ana@example.com"); err != nil || user.ID != id {
		t.Fatalf("la coincidencia exacta manda: %+v, %v", user, err)
	}
}

// Una cuenta eliminada sale de sus crews y de la búsqueda, y no deja entradas a la venta.
func TestSecurityDeletedAccountLeavesNothingOpen(t *testing.T) {
	d := openFullSchema(t)
	gone, friend, seller := d.user("seva"), d.user("amiga"), d.user("vende")
	chatID, crewID, hosted := uuid.NewString(), uuid.NewString(), uuid.NewString()
	d.exec(`INSERT INTO chats(id, type) VALUES ($1::uuid, 'CREWS')`, chatID)
	d.exec(`INSERT INTO chat_participants(chat_id, user_id) VALUES ($1::uuid, $2::uuid), ($1::uuid, $3::uuid)`, chatID, gone, friend)
	d.exec(`INSERT INTO squads(id, name, type, chat_room_id) VALUES ($1::uuid, 'Crew', 'permanent', $2::uuid), ($3::uuid, 'Suya', 'permanent', NULL)`, crewID, chatID, hosted)
	d.exec(`INSERT INTO squad_members(squad_id, user_id, role) VALUES ($1::uuid, $2::uuid, 'member'), ($1::uuid, $3::uuid, 'host'), ($4::uuid, $2::uuid, 'host'), ($4::uuid, $3::uuid, 'member')`, crewID, gone, friend, hosted)
	d.exec(`INSERT INTO crew_finder_locations(squad_id, user_id, latitude, longitude, accuracy_m, located_at) VALUES ($1::uuid, $2::uuid, -34.9, -56.1, 10, NOW())`, crewID, gone)
	listed := d.transfer(gone, "", "AVAILABLE")
	paid := d.transfer(gone, friend, "PAID")
	reserved := d.transfer(seller, gone, "RESERVED")
	if _, err := postgres.NewPaymentAccountRepository(d.DB).SaveConnected(d.ctx, mpAccount(gone, "111")); err != nil {
		t.Fatal(err)
	}

	if err := postgres.NewModerationRepository(d.DB).DeleteAccount(d.ctx, gone, time.Hour); err != nil {
		t.Fatal(err)
	}
	if n := d.count(`SELECT COUNT(*) FROM squad_members WHERE user_id = $1::uuid`, gone); n != 0 {
		t.Errorf("sigue en %d crews", n)
	}
	if n := d.count(`SELECT COUNT(*) FROM chat_participants WHERE chat_id = $1::uuid AND user_id = $2::uuid`, chatID, gone); n != 0 {
		t.Errorf("sigue en el chat de la crew")
	}
	if n := d.count(`SELECT COUNT(*) FROM crew_finder_locations WHERE user_id = $1::uuid`, gone); n != 0 {
		t.Errorf("su última ubicación quedó guardada")
	}
	if n := d.count(`SELECT COUNT(*) FROM squad_members WHERE squad_id = $1::uuid AND role = 'host' AND user_id = $2::uuid`, hosted, friend); n != 1 {
		t.Errorf("la crew que creó quedó sin quien la administre")
	}
	status := func(id string) string { return d.text(`SELECT status FROM transfers WHERE id = $1`, id) }
	if got := status(listed); got != "CANCELLED" {
		t.Errorf("su entrada publicada quedó %s", got)
	}
	if got := status(reserved); got != "AVAILABLE" {
		t.Errorf("la entrada que tenía reservada quedó %s", got)
	}
	// Una venta ya pagada sigue su curso: el comprador recibe la entrada o la devolución.
	if got := status(paid); got != "PAID" {
		t.Errorf("la venta pagada pasó a %s", got)
	}
	if got := d.text(`SELECT access_token_enc FROM payment_accounts WHERE user_id = $1::uuid`, gone); got == "" {
		t.Errorf("con una venta pagada hace falta el token para poder devolver la plata")
	}
}

// Sin ventas en curso, la baja borra el acceso a Mercado Pago.
func TestSecurityDeletedAccountDropsPaymentTokens(t *testing.T) {
	d := openFullSchema(t)
	gone := d.user("seva")
	if _, err := postgres.NewPaymentAccountRepository(d.DB).SaveConnected(d.ctx, mpAccount(gone, "111")); err != nil {
		t.Fatal(err)
	}
	if err := postgres.NewModerationRepository(d.DB).DeleteAccount(d.ctx, gone, time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := d.text(`SELECT access_token_enc || status FROM payment_accounts WHERE user_id = $1::uuid`, gone); got != "revoked" {
		t.Fatalf("la cuenta de cobro quedó %q", got)
	}
}

// Con un bloqueo, en cualquier sentido, no se pide entrar a una crew temporal ni se acepta un pedido anterior.
func TestSecurityBlocksApplyToTemporaryCrews(t *testing.T) {
	d := openFullSchema(t)
	repo := postgres.NewTempCrewRepository(d.DB)
	host, early, late := d.user("host"), d.user("antes"), d.user("despues")
	event := d.party()
	crew, err := repo.Create(d.ctx, host, event, domain.CreateTempCrewInput{Name: "Crew", Capacity: 6, Plan: "previa"})
	if err != nil {
		t.Fatal(err)
	}
	request, _, err := repo.RequestJoin(d.ctx, crew, early, nil)
	if err != nil {
		t.Fatal(err)
	}
	d.block(early, host)
	d.block(host, late)
	if _, _, err := repo.RequestJoin(d.ctx, crew, late, nil); !errors.Is(err, domain.ErrTempCrewNotFound) {
		t.Errorf("pedido de alguien bloqueado: %v", err)
	}
	if _, err := repo.Decide(d.ctx, crew, request.ID, host, true); !errors.Is(err, domain.ErrRequestNotFound) {
		t.Errorf("aceptar a quien te bloqueó: %v", err)
	}
	if isCrewMember(d, crew, early) {
		t.Errorf("quedó adentro de la crew con un bloqueo")
	}
}

// Sin hora de fin, una fiesta dura 7 h: a las 5 h todavía no se pide la reseña.
func TestSecuritySurveyWaitsForTheDefaultEnd(t *testing.T) {
	d := openFullSchema(t)
	user := d.user("ana")
	event := d.party(user)
	d.exec(`INSERT INTO event_attendance(event_id, user_id, source, confirmed_at) VALUES ($1::uuid, $2::uuid, 'geofence', NOW())`, event, user)
	pending := func(hours int) int {
		t.Helper()
		d.exec(`UPDATE events SET date = (NOW() AT TIME ZONE 'America/Montevideo') - make_interval(hours => $2) WHERE id = $1::uuid`, event, hours)
		events, err := postgres.NewEventRepository(d.DB).GetPendingSurveys(d.ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		return len(events)
	}
	if n := pending(5); n != 0 {
		t.Errorf("a las 5 h ya pide la reseña")
	}
	if n := pending(8); n != 1 {
		t.Errorf("a las 8 h tiene que pedirla, hay %d", n)
	}
}

// Guardar una sesión de KYC solo vale si nadie la cambió en el medio, y no borra la foto que subió otro pedido.
func TestSecurityKycSessionUpdatesAreConditional(t *testing.T) {
	d := openFullSchema(t)
	repo := postgres.NewKycRepository(d.DB)
	if err := repo.CreateSession(d.ctx, &domain.KycSession{ID: "kyc_sess_1", UserID: d.user("ana"), Status: "CREATED"}); err != nil {
		t.Fatal(err)
	}
	read := func() *domain.KycSession {
		t.Helper()
		session, err := repo.GetSessionByID(d.ctx, "kyc_sess_1")
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	front, face := read(), read()
	front.DocFrontURL, front.Status = "kyc/front.jpg", "DOCUMENT_UPLOADED"
	face.FaceURL, face.Status = "kyc/face.jpg", "FACE_UPLOADED"
	for _, session := range []*domain.KycSession{front, face} {
		if err := repo.UpdateSession(d.ctx, session, "CREATED", "DOCUMENT_UPLOADED"); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(); got.DocFrontURL != "kyc/front.jpg" || got.FaceURL != "kyc/face.jpg" {
		t.Fatalf("se perdió una foto: %+v", got)
	}
	if err := repo.UpdateSession(d.ctx, front, "CREATED"); !errors.Is(err, domain.ErrKycSessionChanged) {
		t.Fatalf("guardar sobre una sesión que cambió: %v", err)
	}
	if age := time.Since(read().UpdatedAt); age < -time.Minute || age > time.Minute {
		t.Fatalf("updated_at quedó corrido %v", age)
	}
}
