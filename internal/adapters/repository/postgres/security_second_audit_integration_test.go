package postgres_test

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"root-backend-service/internal/adapters/repository/postgres"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"root-backend-service/internal/core/services"
)

// Con un bloqueo en cualquier sentido con quien administra la crew no se entra, ni con el código ni a una pública.
func TestSecurityBlockedPeopleCannotJoinCrews(t *testing.T) {
	d := openFullSchema(t)
	crews := postgres.NewDanceRepository(d.DB)
	owner, blocked, blocker, fine := d.user("duena"), d.user("bloqueado"), d.user("bloqueadora"), d.user("normal")
	crew, err := crews.CreatePermanentCrew(d.ctx, owner, ports.CreateCrewRequest{Name: "Crew"})
	if err != nil {
		t.Fatal(err)
	}
	id := crew["id"].(string)
	d.exec(`UPDATE squads SET is_public = TRUE, invite_code = 'CODIGO1234' WHERE id = $1::uuid`, id)
	d.block(owner, blocked)
	d.block(blocker, owner)
	for _, user := range []string{blocked, blocker} {
		if _, err := crews.JoinPermanentCrew(d.ctx, user, "CODIGO1234"); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("con el código: se esperaba sql.ErrNoRows, vino %v", err)
		}
		if _, err := crews.JoinPublicCrew(d.ctx, user, id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("a la crew pública: se esperaba sql.ErrNoRows, vino %v", err)
		}
		if isCrewMember(d, id, user) || isCrewChatMember(d, id, user) {
			t.Error("quedó adentro de la crew o de su chat")
		}
	}
	if _, err := crews.JoinPermanentCrew(d.ctx, fine, "codigo1234"); err != nil || !isCrewMember(d, id, fine) {
		t.Fatalf("quien no tiene bloqueos entra como siempre: %v", err)
	}
}

// A quien el host sacó no le sirve el link viejo; quien se va por su cuenta no le cambia el link a nadie.
func TestSecurityRemovedMemberCannotReuseTheInvite(t *testing.T) {
	d := openFullSchema(t)
	crews := postgres.NewDanceRepository(d.DB)
	owner, leaves, removed := d.user("duena"), d.user("seva"), d.user("sacado")
	crew, err := crews.CreatePermanentCrew(d.ctx, owner, ports.CreateCrewRequest{Name: "Crew", MemberIDs: []string{leaves, removed}})
	if err != nil {
		t.Fatal(err)
	}
	id := crew["id"].(string)
	code := func() (c string) {
		if err := d.QueryRowContext(d.ctx, `SELECT COALESCE(invite_code, '') FROM squads WHERE id = $1::uuid`, id).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	before := code()
	if before == "" {
		t.Fatal("la crew no tiene código")
	}
	if err := crews.RemoveCrewMember(d.ctx, id, leaves, leaves); err != nil || code() != before {
		t.Fatalf("irse no cambia el código (err %v)", err)
	}
	if err := crews.RemoveCrewMember(d.ctx, id, removed, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := crews.JoinPermanentCrew(d.ctx, removed, before); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("volvió a entrar con el link viejo: %v", err)
	}
	if code() == "" {
		t.Fatal("la crew se quedó sin código de invitación")
	}
}

// Una crew del matcher se arma sola con quienes hicieron match: nadie le suma gente ni eventos a mano.
func TestSecurityMatcherCrewsAreNotEditedByHand(t *testing.T) {
	d := openFullSchema(t)
	crews := postgres.NewDanceRepository(d.DB)
	ana, bruno, stranger := d.user("ana"), d.user("bruno"), d.user("extrano")
	event, other := d.party(ana, bruno), d.party(ana)
	squad := uuid.NewString()
	d.exec(`INSERT INTO squads(id, event_id, name, type) VALUES ($1::uuid, $2::uuid, 'Match', 'event_match')`, squad, event)
	d.exec(`INSERT INTO squad_members(squad_id, user_id) VALUES ($1::uuid, $2::uuid), ($1::uuid, $3::uuid)`, squad, ana, bruno)
	if _, err := crews.AddCrewMembers(d.ctx, squad, []string{stranger}, ana); err == nil || isCrewMember(d, squad, stranger) {
		t.Errorf("sumó a alguien a una crew del matcher (err %v)", err)
	}
	if err := crews.AddCrewEvent(d.ctx, squad, other, ana); err == nil {
		t.Error("le sumó un evento a una crew del matcher")
	}
}

// Las crews temporales de alguien con quien hay un bloqueo, o de una cuenta suspendida, no aparecen.
func TestSecurityTempCrewsHideBlockedAndSuspendedHosts(t *testing.T) {
	d := openFullSchema(t)
	temp := postgres.NewTempCrewRepository(d.DB)
	viewer, blocked, suspended, fine := d.user("quienmira"), d.user("bloqueado"), d.user("suspendido"), d.user("normal")
	event := uuid.NewString()
	d.exec(`INSERT INTO events(id, title, location, date) VALUES ($1::uuid, 'Fiesta', 'Montevideo', (NOW() AT TIME ZONE 'America/Montevideo') + INTERVAL '1 day')`, event)
	d.exec(`INSERT INTO event_rsvps(user_id, event_id, status) VALUES ($1::uuid, $2::uuid, 'going')`, viewer, event)
	crew := func(host string) string {
		id := uuid.NewString()
		d.exec(`INSERT INTO squads(id, event_id, name, type, capacity, plan) VALUES ($1::uuid, $2::uuid, 'Temp', 'temporary', 5, 'Previa')`, id, event)
		d.exec(`INSERT INTO squad_members(squad_id, user_id, role, temp_event_id) VALUES ($1::uuid, $2::uuid, 'host', $3::uuid)`, id, host, event)
		return id
	}
	hidden, gone, visible := crew(blocked), crew(suspended), crew(fine)
	d.block(blocked, viewer)
	d.exec(`UPDATE users SET suspended_at = NOW() WHERE id = $1::uuid`, suspended)

	check := func(where string, items []domain.TempCrewSummary) {
		t.Helper()
		if len(items) != 1 || items[0].ID != visible {
			t.Errorf("%s: se esperaba solo la crew visible, vinieron %d", where, len(items))
		}
	}
	items, total, _, err := temp.ListOpen(d.ctx, event, viewer, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	check("listado", items)
	if total != 1 {
		t.Errorf("total = %d", total)
	}
	if _, total, _, err := temp.ListOpen(d.ctx, event, viewer, 10, 50); err != nil || total != 1 {
		t.Errorf("total más allá del final = %d (%v)", total, err)
	}
	found, err := temp.Discover(d.ctx, viewer, 10)
	if err != nil {
		t.Fatal(err)
	}
	check("descubrir", found)
	for _, id := range []string{hidden, gone} {
		if _, err := temp.Summary(d.ctx, id, viewer); !errors.Is(err, domain.ErrTempCrewNotFound) {
			t.Errorf("el detalle de una crew oculta tiene que dar 404: %v", err)
		}
	}
	crews := postgres.NewDanceRepository(d.DB)
	for id, want := range map[string]bool{hidden: false, gone: false, visible: true} {
		if got, err := crews.CanViewCrew(d.ctx, id, viewer); err != nil || got != want {
			t.Errorf("CanViewCrew = %v, se esperaba %v (%v)", got, want, err)
		}
	}
	// Quien ya está adentro la sigue viendo, y sin sesión no hay bloqueos que mirar.
	if _, err := temp.Summary(d.ctx, hidden, blocked); err != nil {
		t.Errorf("el host no ve su crew: %v", err)
	}
	if items, _, _, err := temp.ListOpen(d.ctx, event, "", 10, 0); err != nil || len(items) != 2 {
		t.Errorf("sin sesión: %d crews (%v)", len(items), err)
	}
}

// Nadie ve ni reserva la entrada de una cuenta suspendida: no puede entrar a entregarla.
func TestSecuritySuspendedSellersCannotSell(t *testing.T) {
	d := openFullSchema(t)
	transfers := postgres.NewTransferRepository(d.DB)
	seller, buyer := d.user("vende"), d.user("compra")
	event := d.party()
	d.exec(`INSERT INTO transfers(id, event_id, seller_id, status, price_agreed) VALUES ('t1', $1, $2, 'AVAILABLE', 100)`, event, seller)
	d.exec(`UPDATE users SET suspended_at = NOW() WHERE id = $1::uuid`, seller)
	list, err := transfers.GetTransfers(d.ctx, nil, buyer)
	if err != nil || len(list) != 0 {
		t.Errorf("la entrada de una cuenta suspendida sigue a la venta: %d (%v)", len(list), err)
	}
	reserve := func() *domain.Transfer {
		t.Helper()
		got, err := transfers.Reserve(d.ctx, "t1", buyer, uuid.NewString(), time.Now().Add(15*time.Minute), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if reserve() != nil {
		t.Fatal("reservó la entrada de una cuenta suspendida")
	}
	d.exec(`UPDATE users SET suspended_at = NULL WHERE id = $1::uuid`, seller)
	if list, err := transfers.GetTransfers(d.ctx, nil, buyer); err != nil || len(list) != 1 {
		t.Errorf("sin la suspensión vuelve a estar a la venta: %d (%v)", len(list), err)
	}
	if reserve() == nil {
		t.Fatal("sin la suspensión se tiene que poder reservar")
	}
}

// Los datos que comparó el KYC no se pueden pisar con un guardado del perfil que empezó antes de la aprobación.
func TestSecurityProfileSaveCannotOverwriteVerifiedIdentity(t *testing.T) {
	d := openFullSchema(t)
	users := postgres.NewUserRepository(d.DB)
	id := d.user("ana")
	d.exec(`UPDATE users SET document_id = '12345678', dob = '2000-01-01', country = 'UY' WHERE id = $1::uuid`, id)
	stale, err := users.GetUserByID(d.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	d.exec(`UPDATE users SET is_kyc_verified = TRUE WHERE id = $1::uuid`, id)
	other := "99999999"
	stale.DocumentID = &other
	if err := users.UpdateUser(d.ctx, stale); !errors.Is(err, domain.ErrIdentityLocked) {
		t.Errorf("se esperaba ErrIdentityLocked, vino %v", err)
	}
	if n := d.count(`SELECT COUNT(*) FROM users WHERE id = $1::uuid AND document_id = '12345678'`, id); n != 1 {
		t.Fatal("cambió el documento de una cuenta verificada")
	}
	same, err := users.GetUserByID(d.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	same.Username = "ana2"
	if err := users.UpdateUser(d.ctx, same); err != nil {
		t.Fatalf("el resto del perfil se edita como siempre: %v", err)
	}
}

// Sacar un mensaje denunciado lo saca también de la vista previa del chat y del centro de notificaciones.
func TestSecurityRemovedMessageLeavesNoCopies(t *testing.T) {
	d := openFullSchema(t)
	mod := postgres.NewModerationRepository(d.DB)
	author, reader := d.user("autor"), d.user("lee")
	chat, msg := uuid.NewString(), uuid.NewString()
	d.exec(`INSERT INTO chats(id, type, last_message) VALUES ($1::uuid, 'DIRECT', 'texto denunciado')`, chat)
	d.exec(`INSERT INTO chat_participants(chat_id, user_id) VALUES ($1::uuid, $2::uuid), ($1::uuid, $3::uuid)`, chat, author, reader)
	d.exec(`INSERT INTO messages(id, chat_id, sender_id, content) VALUES ($1::uuid, $2::uuid, $3::uuid, 'texto denunciado')`, msg, chat, author)
	if n := d.count(`SELECT COUNT(*) FROM notifications WHERE user_id = $1::uuid AND body LIKE '%denunciado%'`, reader); n != 1 {
		t.Fatalf("la notificación del chat no se creó (%d)", n)
	}
	if err := mod.RemoveReportedContent(d.ctx, domain.ContentReport{TargetType: domain.ReportTargetMessage, TargetID: msg}); err != nil {
		t.Fatal(err)
	}
	if n := d.count(`SELECT COUNT(*) FROM chats WHERE id = $1::uuid AND last_message LIKE '%denunciado%'`, chat); n != 0 {
		t.Error("sigue en la vista previa del chat")
	}
	if n := d.count(`SELECT COUNT(*) FROM notifications WHERE body LIKE '%denunciado%'`); n != 0 {
		t.Error("sigue en el centro de notificaciones")
	}
}

func kycSession(d *fullDB, id, user, status string) *domain.KycSession {
	d.t.Helper()
	d.exec(`INSERT INTO kyc_sessions(id, user_id, status) VALUES ($1, $2::uuid, $3)`, id, user, status)
	return &domain.KycSession{ID: id, UserID: user, Status: "APPROVED", MatchScore: 97,
		ExtractedData: `{"DocumentNumber": "1234567-8", "Country": "UY"}`}
}

// La aprobación compara y guarda en la misma transacción: identidad del perfil sin cambios, un documento por cuenta, y
// la fecha de nacimiento del documento en lugar de la declarada.
func TestSecurityKycApproval(t *testing.T) {
	d := openFullSchema(t)
	repo := postgres.NewKycRepository(d.DB)
	first, second, minor := d.user("primera"), d.user("segunda"), d.user("menor")
	registered := domain.KycIdentity{Document: "1.234.567-8", Country: "UY"}
	for _, id := range []string{first, second} {
		d.exec(`UPDATE users SET name = 'Ana Pérez', document_id = '1.234.567-8', country = 'UY', dob = '1990-01-01' WHERE id = $1::uuid`, id)
	}
	registered.Name = "Ana Pérez"
	document := domain.KycIdentity{Name: "ANA PEREZ", Document: "12345678", Country: "UY", BirthDate: "2000-05-17"}
	verified := func(id string) int {
		return d.count(`SELECT COUNT(*) FROM users WHERE id = $1::uuid AND is_kyc_verified`, id)
	}

	stale := registered
	stale.Document = "99999999"
	s1 := kycSession(d, "s1", first, "PROCESSING")
	if err := repo.ApproveSession(d.ctx, s1, stale, document); !errors.Is(err, domain.ErrKycIdentityChanged) || verified(first) != 0 {
		t.Fatalf("el perfil cambió durante el análisis: %v", err)
	}
	if err := repo.ApproveSession(d.ctx, s1, registered, document); err != nil {
		t.Fatal(err)
	}
	if n := d.count(`SELECT COUNT(*) FROM users u JOIN kyc_sessions k ON k.user_id = u.id WHERE u.id = $1::uuid AND u.is_kyc_verified AND u.dob = '2000-05-17' AND k.status = 'APPROVED'`, first); n != 1 {
		t.Fatal("la cuenta no quedó verificada con la fecha del documento")
	}
	if err := repo.ApproveSession(d.ctx, s1, registered, document); !errors.Is(err, domain.ErrKycSessionChanged) {
		t.Fatalf("aprobar dos veces la misma sesión: %v", err)
	}

	s2 := kycSession(d, "s2", second, "PROCESSING")
	if err := repo.ApproveSession(d.ctx, s2, registered, document); !errors.Is(err, domain.ErrKycDocumentInUse) || verified(second) != 0 {
		t.Fatalf("un documento verificó dos cuentas: %v", err)
	}
	// Quien eliminó su cuenta se puede volver a verificar; quien está suspendido no vuelve con otra.
	d.exec(`UPDATE users SET deleted_at = NOW(), is_kyc_verified = FALSE, suspended_at = NOW() WHERE id = $1::uuid`, first)
	if err := repo.ApproveSession(d.ctx, s2, registered, document); !errors.Is(err, domain.ErrKycDocumentInUse) {
		t.Fatalf("una cuenta suspendida volvió con el mismo documento: %v", err)
	}
	d.exec(`UPDATE users SET suspended_at = NULL WHERE id = $1::uuid`, first)
	if err := repo.ApproveSession(d.ctx, s2, registered, document); err != nil || verified(second) != 1 {
		t.Fatalf("la cuenta anterior está eliminada: %v", err)
	}

	// Sin documento registrado queda el que se leyó, para que después no se pueda cargar otro.
	s3 := kycSession(d, "s3", minor, "PROCESSING")
	if err := repo.ApproveSession(d.ctx, s3, domain.KycIdentity{Name: "menor"}, domain.KycIdentity{Document: "5.555.555-5", Country: "UY", BirthDate: "2010-01-01"}); err != nil {
		t.Fatal(err)
	}
	if n := d.count(`SELECT COUNT(*) FROM users WHERE id = $1::uuid AND document_id = '5.555.555-5' AND country = 'UY' AND dob = '2010-01-01'`, minor); n != 1 {
		t.Fatal("no quedaron los datos del documento")
	}
	d.exec(`INSERT INTO kyc_sessions(id, user_id, status) VALUES ('f1', $1::uuid, 'FAILED'), ('f2', $1::uuid, 'REJECTED'), ('ok', $1::uuid, 'CREATED')`, second)
	d.exec(`INSERT INTO kyc_sessions(id, user_id, status, created_at) VALUES ('viejo', $1::uuid, 'FAILED', NOW() - INTERVAL '3 days')`, second)
	if n, err := repo.CountFailedSessions(d.ctx, second, time.Now().Add(-24*time.Hour)); err != nil || n != 2 {
		t.Fatalf("intentos fallidos = %d (%v), se esperaban 2", n, err)
	}
}

// Dos cuentas que se verifican a la vez con el mismo documento: queda una sola.
func TestSecurityKycSameDocumentAtTheSameTime(t *testing.T) {
	d := openFullSchema(t)
	repo := postgres.NewKycRepository(d.DB)
	document := domain.KycIdentity{Document: "12345678", Country: "UY", BirthDate: "2000-05-17"}
	errs := make(chan error, 4)
	for _, name := range []string{"a1", "a2", "a3", "a4"} {
		user := d.user(name)
		session := kycSession(d, "s"+name, user, "PROCESSING")
		go func() { errs <- repo.ApproveSession(d.ctx, session, domain.KycIdentity{Name: name}, document) }()
	}
	approved := 0
	for i := 0; i < 4; i++ {
		if err := <-errs; err == nil {
			approved++
		} else if !errors.Is(err, domain.ErrKycDocumentInUse) {
			t.Errorf("error inesperado: %v", err)
		}
	}
	if approved != 1 {
		t.Fatalf("quedaron %d cuentas verificadas con el mismo documento", approved)
	}
}

// El ranking en vivo dice quién está en la fiesta ahora: no puede mostrar lo que el perfil esconde.
func TestSecurityLiveRankingRespectsPrivacy(t *testing.T) {
	d := openFullSchema(t)
	dance := services.NewDanceService(postgres.NewDanceRepository(d.DB), nil)
	public, private, blocked, suspended := d.user("publica"), d.user("privada"), d.user("bloqueada"), d.user("suspendida")
	viewer, follower := d.user("quienmira"), d.user("seguidora")
	event := d.party(public)
	d.exec(`UPDATE users SET is_private = TRUE WHERE id = $1::uuid`, private)
	d.exec(`UPDATE users SET suspended_at = NOW() WHERE id = $1::uuid`, suspended)
	d.follow(follower, private)
	d.block(blocked, viewer)
	steps := 400
	for _, u := range []string{private, public, blocked, suspended} {
		d.exec(`INSERT INTO dance_sessions(user_id, event_id, steps_count) VALUES ($1::uuid, $2::uuid, $3)`, u, event, steps)
		steps -= 100
	}
	names := func(as string) map[string]int {
		t.Helper()
		result, err := dance.GetEventLiveRanking(d.ctx, event, as)
		if err != nil {
			t.Fatal(err)
		}
		if result["totalDancers"].(int) != 3 {
			t.Errorf("totalDancers = %v, cuenta a todos menos a la suspendida", result["totalDancers"])
		}
		out := map[string]int{}
		for _, e := range result["data"].([]map[string]interface{}) {
			if _, leaked := e["isPrivate"]; leaked {
				t.Error("isPrivate no tiene que salir en la respuesta")
			}
			out[e["username"].(string)] = e["rank"].(int)
		}
		return out
	}
	if got := names(viewer); len(got) != 1 || got["publica"] != 2 {
		t.Errorf("quien no la sigue ve %v", got)
	}
	if got := names(""); len(got) != 2 || got["privada"] != 0 {
		t.Errorf("sin sesión se ve %v", got)
	}
	if got := names(follower); len(got) != 3 || got["privada"] != 1 {
		t.Errorf("quien la sigue ve %v", got)
	}
	if got := names(private); got["privada"] != 1 {
		t.Errorf("una misma siempre se ve: %v", got)
	}
}
