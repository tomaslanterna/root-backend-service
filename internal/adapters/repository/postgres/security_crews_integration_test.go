package postgres_test

import (
	"errors"
	"testing"
	"time"

	"root-backend-service/internal/adapters/repository/postgres"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

func crewLocations(d *fullDB, crewID, userID string) int {
	return d.count(`SELECT COUNT(*) FROM crew_finder_locations WHERE squad_id = $1::uuid AND user_id = $2::uuid`, crewID, userID)
}

func isCrewMember(d *fullDB, crewID, userID string) bool {
	return d.count(`SELECT COUNT(*) FROM squad_members WHERE squad_id = $1::uuid AND user_id = $2::uuid`, crewID, userID) == 1
}

func isCrewChatMember(d *fullDB, crewID, userID string) bool {
	return d.count(`SELECT COUNT(*) FROM chat_participants cp JOIN squads s ON s.chat_room_id = cp.chat_id
		WHERE s.id = $1::uuid AND cp.user_id = $2::uuid`, crewID, userID) == 1
}

// Una persona desconocida que te mete en su crew no recibe tu ubicación, aunque compartas con todas tus crews.
func TestSecurityStrangerCrewGetsNoLocation(t *testing.T) {
	d := openFullSchema(t)
	crews, finder := postgres.NewDanceRepository(d.DB), postgres.NewCrewFinderRepository(d.DB)
	stranger, friend, victim := d.user("extrano"), d.user("amiga"), d.user("victima")
	d.follow(victim, friend)
	d.party(victim)
	if err := finder.SetGlobalAutoShare(d.ctx, victim, true); err != nil {
		t.Fatal(err)
	}
	create := func(owner string, members ...string) string {
		t.Helper()
		crew, err := crews.CreatePermanentCrew(d.ctx, owner, ports.CreateCrewRequest{Name: "Crew", MemberIDs: members})
		if err != nil {
			t.Fatal(err)
		}
		return crew["id"].(string)
	}
	created := create(stranger, victim)
	added := create(stranger)
	if _, err := crews.AddCrewMembers(d.ctx, added, []string{victim}, stranger); err != nil {
		t.Fatal(err)
	}
	trusted := create(friend, victim)

	share := func() {
		t.Helper()
		if _, err := finder.AutoShareFix(d.ctx, victim, domain.CrewFinderFix{Latitude: -34.9, Longitude: -56.1, Accuracy: 10, ObservedAt: time.Now()}, 2*time.Hour, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	share()
	if n := crewLocations(d, created, victim); n != 0 {
		t.Errorf("la crew creada por alguien que no sigue recibió su ubicación")
	}
	if n := crewLocations(d, added, victim); n != 0 {
		t.Errorf("la crew donde la sumó alguien que no sigue recibió su ubicación")
	}
	if n := crewLocations(d, trusted, victim); n != 1 {
		t.Errorf("la crew de alguien que sigue tiene que recibirla como siempre, filas: %d", n)
	}
	// Volver a aceptar "compartir con todas" no incluye a las crews de desconocidos.
	if err := finder.SetGlobalAutoShare(d.ctx, victim, true); err != nil {
		t.Fatal(err)
	}
	share()
	if crewLocations(d, created, victim)+crewLocations(d, added, victim) != 0 {
		t.Error("reactivar compartir con todas la expuso ante desconocidos")
	}
	// Activarlo a mano en esa crew sí alcanza.
	if err := finder.SetAutoShare(d.ctx, created, victim, true); err != nil {
		t.Fatal(err)
	}
	share()
	if crewLocations(d, created, victim) != 1 {
		t.Error("activarlo a mano en la crew tiene que compartir")
	}
}

// Un bloqueo en cualquier sentido impide sumar a esa persona a una crew (y a su chat).
func TestSecurityBlockedPeopleAreNotAddedToCrews(t *testing.T) {
	d := openFullSchema(t)
	crews := postgres.NewDanceRepository(d.DB)
	owner, blocker, blocked, fine := d.user("duena"), d.user("bloqueo"), d.user("bloqueada"), d.user("normal")
	d.block(blocker, owner)
	d.block(owner, blocked)
	crew, err := crews.CreatePermanentCrew(d.ctx, owner, ports.CreateCrewRequest{Name: "Crew", MemberIDs: []string{blocker}})
	if err != nil {
		t.Fatal(err)
	}
	id := crew["id"].(string)
	if _, err := crews.AddCrewMembers(d.ctx, id, []string{blocker, blocked, fine}, owner); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{blocker, blocked} {
		if isCrewMember(d, id, u) || isCrewChatMember(d, id, u) {
			t.Error("se sumó a alguien con un bloqueo de por medio")
		}
	}
	if !isCrewMember(d, id, fine) || !isCrewChatMember(d, id, fine) {
		t.Error("sin bloqueo se suma como siempre")
	}
}

func TestSecurityLeaveCrew(t *testing.T) {
	d := openFullSchema(t)
	crews, finder := postgres.NewDanceRepository(d.DB), postgres.NewCrewFinderRepository(d.DB)
	host, member, other := d.user("host"), d.user("integrante"), d.user("otra")
	d.follow(member, host)
	d.party(member)
	crew, err := crews.CreatePermanentCrew(d.ctx, host, ports.CreateCrewRequest{Name: "Crew", MemberIDs: []string{member, other}})
	if err != nil {
		t.Fatal(err)
	}
	id := crew["id"].(string)
	if err := finder.SetGlobalAutoShare(d.ctx, member, true); err != nil {
		t.Fatal(err)
	}
	if _, err := finder.AutoShareFix(d.ctx, member, domain.CrewFinderFix{Latitude: -34.9, Longitude: -56.1, Accuracy: 10, ObservedAt: time.Now()}, 2*time.Hour, time.Hour); err != nil {
		t.Fatal(err)
	}
	if crewLocations(d, id, member) != 1 {
		t.Fatal("preparación: tenía que estar compartiendo")
	}

	if err := crews.RemoveCrewMember(d.ctx, id, host, member); !errors.Is(err, ports.ErrNotCrewHost) {
		t.Errorf("un integrante no saca a otra persona: %v", err)
	}
	if err := crews.RemoveCrewMember(d.ctx, id, host, host); !errors.Is(err, ports.ErrCrewHostCannotLeave) {
		t.Errorf("quien la creó no se va, la borra: %v", err)
	}
	if err := crews.RemoveCrewMember(d.ctx, id, member, member); err != nil {
		t.Fatal(err)
	}
	if isCrewMember(d, id, member) || isCrewChatMember(d, id, member) || crewLocations(d, id, member) != 0 {
		t.Error("al salir quedan membresía, chat o ubicación")
	}
	if err := crews.RemoveCrewMember(d.ctx, id, other, host); err != nil {
		t.Fatalf("el host saca a un integrante: %v", err)
	}
	if isCrewMember(d, id, other) {
		t.Error("sigue siendo integrante")
	}
	if err := crews.RemoveCrewMember(d.ctx, id, member, member); !errors.Is(err, ports.ErrNotCrewMember) {
		t.Errorf("salir dos veces: %v", err)
	}
}

// Una crew privada solo la ven sus integrantes: el detalle trae quiénes son, sus pasos y a qué fiestas van.
func TestSecurityPrivateCrewVisibility(t *testing.T) {
	d := openFullSchema(t)
	crews := postgres.NewDanceRepository(d.DB)
	host, outsider := d.user("host"), d.user("curiosa")
	create := func(public bool) string {
		t.Helper()
		crew, err := crews.CreatePermanentCrew(d.ctx, host, ports.CreateCrewRequest{Name: "Crew", IsPublic: public})
		if err != nil {
			t.Fatal(err)
		}
		return crew["id"].(string)
	}
	private, public, temporary := create(false), create(true), create(false)
	d.exec(`UPDATE squads SET type = 'temporary', event_id = $2::uuid, capacity = 5, plan = 'plan', is_admitting = TRUE WHERE id = $1::uuid`, temporary, d.party())
	for _, tc := range []struct {
		name, crew, viewer string
		want               bool
	}{
		{"privada, integrante", private, host, true},
		{"privada, otra persona", private, outsider, false},
		{"privada, sin sesión", private, "", false},
		{"pública, sin sesión", public, "", true},
		{"temporal, otra persona", temporary, outsider, true},
		{"id inválido", "x", host, false},
	} {
		got, err := crews.CanViewCrew(d.ctx, tc.crew, tc.viewer)
		if err != nil || got != tc.want {
			t.Errorf("%s: %v %v, esperaba %v", tc.name, got, err, tc.want)
		}
	}
}
