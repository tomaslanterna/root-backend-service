package services

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
)

// Tests de transferencias de entradas y del cobro con MercadoPago, sobre la máquina de estados de
// bugs/0001 (sus casos de permisos y validaciones están en transfer_status_test.go; acá van el chat del
// trato, mensajes de sistema, notificaciones y MercadoPago). Todo con fakes en memoria: las llamadas HTTP
// a MercadoPago se interceptan cambiando el transporte de http.DefaultClient.

const (
	transferEventID = "aaaaaaaa-0000-0000-0000-000000000001"
)

type fakeTransferRepo struct {
	transfers   map[string]*domain.Transfer
	created     []*domain.Transfer
	statusCalls []transferStatusCall
	reserves    []reserveCall
	releases    []string
	fees        map[string]float64
	// reserveLost: Reserve responde que otro comprador la reservó antes.
	reserveLost bool
	listFilter  *string
	createErr   error
	getErr      error
	updateErr   error

	// full: CreatePublished responde que el vendedor llegó al tope; maxOpen guarda el tope pedido.
	full    bool
	maxOpen int
}

type transferStatusCall struct {
	id        string
	from      []domain.TransferStatus
	status    domain.TransferStatus
	ticketURL *string
	changed   bool
}

type reserveCall struct {
	id, buyerID, chatID string
	until               time.Time
}

func newFakeTransferRepo(transfers ...*domain.Transfer) *fakeTransferRepo {
	repo := &fakeTransferRepo{transfers: map[string]*domain.Transfer{}}
	for _, t := range transfers {
		repo.transfers[t.ID] = t
	}
	return repo
}

func (f *fakeTransferRepo) CreatePublished(_ context.Context, t *domain.Transfer, maxOpen int) (bool, error) {
	f.maxOpen = maxOpen
	if f.createErr != nil {
		return false, f.createErr
	}
	if f.full {
		return false, nil
	}
	// Tope por comprobante, como el repositorio: misma compra y misma tanda, sin mayúsculas.
	if t.ProofOrderKey != nil && t.TicketTierName != nil {
		var uses []domain.ProofOrderUse
		for _, existing := range f.transfers {
			if existing.ProofOrderKey != nil && *existing.ProofOrderKey == *t.ProofOrderKey &&
				existing.TicketTierName != nil && strings.EqualFold(*existing.TicketTierName, *t.TicketTierName) {
				uses = append(uses, domain.ProofOrderUse{SellerID: existing.SellerID, Status: existing.Status})
			}
		}
		quantity := 1
		if t.ProofQuantity != nil {
			quantity = *t.ProofQuantity
		}
		if err := domain.CheckProofQuantity(uses, t.SellerID, quantity); err != nil {
			return false, err
		}
	}
	f.created = append(f.created, t)
	f.transfers[t.ID] = t
	return true, nil
}

func (f *fakeTransferRepo) GetTransferByID(_ context.Context, id string) (*domain.Transfer, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	t, ok := f.transfers[id]
	if !ok {
		return nil, domain.ErrTransferNotFound
	}
	copied := *t
	return &copied, nil
}

// UpdateStatus imita el UPDATE condicional: cambia solo si el estado guardado está en from.
func (f *fakeTransferRepo) UpdateStatus(_ context.Context, id string, from []domain.TransferStatus, status domain.TransferStatus, ticketURL *string) (bool, error) {
	if f.updateErr != nil {
		return false, f.updateErr
	}
	changed := false
	if t, ok := f.transfers[id]; ok {
		for _, allowed := range from {
			if t.Status == allowed {
				changed = true
				t.Status = status
				if ticketURL != nil {
					t.TicketFileURL = ticketURL
				}
				break
			}
		}
	}
	f.statusCalls = append(f.statusCalls, transferStatusCall{id: id, from: from, status: status, ticketURL: ticketURL, changed: changed})
	return changed, nil
}

// changedCalls cuenta los UPDATE que cambiaron algo.
func (f *fakeTransferRepo) changedCalls() []transferStatusCall {
	var out []transferStatusCall
	for _, c := range f.statusCalls {
		if c.changed {
			out = append(out, c)
		}
	}
	return out
}

// Reserve imita el UPDATE condicional del repositorio de Postgres.
func (f *fakeTransferRepo) Reserve(_ context.Context, id, buyerID, chatID string, until, now time.Time) (*domain.Transfer, error) {
	f.reserves = append(f.reserves, reserveCall{id: id, buyerID: buyerID, chatID: chatID, until: until})
	t, ok := f.transfers[id]
	if !ok || f.reserveLost || t.SellerID == buyerID {
		return nil, nil
	}
	expired := t.Status == domain.TransferStatusReserved && (t.ReservedUntil == nil || !t.ReservedUntil.After(now))
	if t.Status != domain.TransferStatusAvailable && !expired {
		return nil, nil
	}
	if !(t.BuyerID != nil && *t.BuyerID == buyerID && t.ChatID != nil) {
		t.ChatID = &chatID
	}
	buyer := buyerID
	t.BuyerID, t.Status, t.ReservedUntil = &buyer, domain.TransferStatusReserved, &until
	copied := *t
	return &copied, nil
}

func (f *fakeTransferRepo) ReleaseReservation(_ context.Context, id, buyerID string) (bool, error) {
	f.releases = append(f.releases, id)
	t, ok := f.transfers[id]
	if !ok || t.Status != domain.TransferStatusReserved || t.BuyerID == nil || *t.BuyerID != buyerID {
		return false, nil
	}
	t.Status, t.BuyerID, t.ChatID, t.ReservedUntil = domain.TransferStatusAvailable, nil, nil, nil
	return true, nil
}

// paymentMove imita los UPDATE condicionales de pago: solo si está en `from` y es de ese comprador.
func (f *fakeTransferRepo) paymentMove(id, buyerID string, from []domain.TransferStatus, apply func(*domain.Transfer)) bool {
	t, ok := f.transfers[id]
	if !ok || t.BuyerID == nil || *t.BuyerID != buyerID {
		return false
	}
	for _, status := range from {
		if t.Status == status {
			apply(t)
			return true
		}
	}
	return false
}

func (f *fakeTransferRepo) MarkPaid(_ context.Context, id, buyerID string, due time.Time) (bool, error) {
	return f.paymentMove(id, buyerID, []domain.TransferStatus{domain.TransferStatusReserved, domain.TransferStatusPaymentPending}, func(t *domain.Transfer) {
		t.Status, t.ReservedUntil, t.DeliveryDueAt = domain.TransferStatusPaid, nil, &due
	}), nil
}

func (f *fakeTransferRepo) ReleaseExpiredReservations(_ context.Context, before time.Time, _ int) ([]domain.Transfer, error) {
	var out []domain.Transfer
	for _, t := range f.transfers {
		if t.Status == domain.TransferStatusReserved && t.ReservedUntil != nil && t.ReservedUntil.Before(before) {
			t.Status, t.BuyerID, t.ChatID, t.ReservedUntil = domain.TransferStatusAvailable, nil, nil, nil
			out = append(out, *t)
		}
	}
	return out, nil
}

func (f *fakeTransferRepo) ListOverdueDeliveries(_ context.Context, now time.Time, _ int) ([]string, error) {
	var ids []string
	for _, t := range f.transfers {
		if t.Status == domain.TransferStatusPaid && t.DeliveryDueAt != nil && t.DeliveryDueAt.Before(now) {
			ids = append(ids, t.ID)
		}
	}
	return ids, nil
}

func (f *fakeTransferRepo) ListDeliveriesDueSoon(_ context.Context, now, before, paidBefore time.Time, _ int) ([]domain.Transfer, error) {
	var out []domain.Transfer
	for _, t := range f.transfers {
		if t.Status == domain.TransferStatusPaid && t.DeliveryDueAt != nil && t.DeliveryDueAt.After(now) && !t.DeliveryDueAt.After(before) &&
			t.UpdatedAt.Before(paidBefore) {
			out = append(out, *t)
		}
	}
	return out, nil
}

func (f *fakeTransferRepo) CompleteDue(_ context.Context, now time.Time, _ int) ([]domain.Transfer, error) {
	var out []domain.Transfer
	for _, t := range f.transfers {
		if t.Status == domain.TransferStatusTicketSent && t.AutoCompleteAt != nil && t.AutoCompleteAt.Before(now) {
			t.Status = domain.TransferStatusCompleted
			out = append(out, *t)
		}
	}
	return out, nil
}

func (f *fakeTransferRepo) ListReconcileCandidates(context.Context, time.Time, int) ([]domain.Transfer, error) {
	var out []domain.Transfer
	for _, t := range f.transfers {
		if t.ServiceFee != nil {
			out = append(out, *t)
		}
	}
	return out, nil
}

func (f *fakeTransferRepo) MarkTicketSent(_ context.Context, id, sellerID string, key *string, autoComplete time.Time) (bool, error) {
	t, ok := f.transfers[id]
	if !ok || t.SellerID != sellerID || t.Status != domain.TransferStatusPaid {
		return false, nil
	}
	t.Status, t.TicketFileURL, t.AutoCompleteAt = domain.TransferStatusTicketSent, key, &autoComplete
	return true, nil
}

func (f *fakeTransferRepo) MarkPaymentPending(_ context.Context, id, buyerID string) (bool, error) {
	return f.paymentMove(id, buyerID, []domain.TransferStatus{domain.TransferStatusReserved}, func(t *domain.Transfer) {
		t.Status, t.ReservedUntil = domain.TransferStatusPaymentPending, nil
	}), nil
}

func (f *fakeTransferRepo) ReleasePendingPayment(_ context.Context, id, buyerID string) (bool, error) {
	return f.paymentMove(id, buyerID, []domain.TransferStatus{domain.TransferStatusPaymentPending}, func(t *domain.Transfer) {
		t.Status, t.BuyerID, t.ChatID, t.ReservedUntil = domain.TransferStatusAvailable, nil, nil, nil
	}), nil
}

func (f *fakeTransferRepo) SetMarketplaceFee(_ context.Context, id string, fee float64) error {
	if f.fees == nil {
		f.fees = map[string]float64{}
	}
	f.fees[id] = fee
	return nil
}

func (f *fakeTransferRepo) GetTransfers(_ context.Context, status *string, _ string) ([]domain.Transfer, error) {
	f.listFilter = status
	var out []domain.Transfer
	for _, t := range f.transfers {
		if status == nil || string(t.Status) == *status {
			out = append(out, *t)
		}
	}
	return out, nil
}

type fakeTransferChatRepo struct {
	ports.ChatRepository // métodos que estos tests no usan
	chats                []*domain.Chat
	participants         []*domain.ChatParticipant
	lastMessages         map[string]string
	createErr            error
}

func (f *fakeTransferChatRepo) CreateChat(_ context.Context, chat *domain.Chat) error {
	if f.createErr != nil {
		return f.createErr
	}
	f.chats = append(f.chats, chat)
	return nil
}
func (f *fakeTransferChatRepo) GetChatByID(context.Context, string) (*domain.Chat, error) {
	return nil, errors.New("not implemented")
}
func (f *fakeTransferChatRepo) UpdateLastMessage(_ context.Context, chatID, last string) error {
	if f.lastMessages == nil {
		f.lastMessages = map[string]string{}
	}
	f.lastMessages[chatID] = last
	return nil
}
func (f *fakeTransferChatRepo) AddParticipant(_ context.Context, p *domain.ChatParticipant) error {
	f.participants = append(f.participants, p)
	return nil
}
func (f *fakeTransferChatRepo) GetUserChats(context.Context, string) ([]domain.Chat, error) {
	return nil, nil
}
func (f *fakeTransferChatRepo) GetDirectChatBetweenUsers(context.Context, string, string) (*domain.Chat, error) {
	return nil, nil
}

type fakeTransferMessageRepo struct{ messages []*domain.Message }

func (f *fakeTransferMessageRepo) InitSchema(context.Context) error { return nil }
func (f *fakeTransferMessageRepo) CreateMessage(_ context.Context, m *domain.Message) error {
	f.messages = append(f.messages, m)
	return nil
}
func (f *fakeTransferMessageRepo) GetMessagesByChatID(context.Context, string, string, string) ([]domain.Message, error) {
	return nil, nil
}
func (f *fakeTransferMessageRepo) MarkMessagesRead(context.Context, string, string) error { return nil }
func (f *fakeTransferMessageRepo) AcknowledgeMessages(context.Context, string, string, []string, bool) error {
	return nil
}

type fakeTransferPublisher struct{ published []domain.NotificationInput }

func (f *fakeTransferPublisher) Publish(_ context.Context, in domain.NotificationInput) error {
	f.published = append(f.published, in)
	return nil
}
func (f *fakeTransferPublisher) NotifyFollow(context.Context, string, string) error { return nil }
func (f *fakeTransferPublisher) NotifyFollowRequest(context.Context, string, string) error {
	return nil
}
func (f *fakeTransferPublisher) NotifyFollowAccepted(context.Context, string, string) error {
	return nil
}
func (f *fakeTransferPublisher) NotifyPostLike(context.Context, string, string) error { return nil }
func (f *fakeTransferPublisher) NotifyPostComment(context.Context, string, string, string) error {
	return nil
}
func (f *fakeTransferPublisher) NotifyEventComment(context.Context, string, string, string) error {
	return nil
}
func (f *fakeTransferPublisher) NotifyCommunityAnnouncement(context.Context, string, string, string) error {
	return nil
}
func (f *fakeTransferPublisher) CancelEventReminders(context.Context, string, string) error {
	return nil
}

type transferFixture struct {
	repo     *fakeTransferRepo
	chats    *fakeTransferChatRepo
	messages *fakeTransferMessageRepo
	pub      *fakeTransferPublisher
}

func newTransferFixture(transfers ...*domain.Transfer) *transferFixture {
	return &transferFixture{
		repo:     newFakeTransferRepo(transfers...),
		chats:    &fakeTransferChatRepo{},
		messages: &fakeTransferMessageRepo{},
		pub:      &fakeTransferPublisher{},
	}
}

func (f *transferFixture) service() *transferService {
	return NewTransferService(f.repo, f.chats, f.messages, f.pub).(*transferService)
}

func strPtr(s string) *string { return &s }

// roundTripFunc permite responder las llamadas a MercadoPago sin red.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func stubMercadoPago(t *testing.T, fn roundTripFunc) {
	t.Helper()
	previous := http.DefaultClient.Transport
	http.DefaultClient.Transport = fn
	t.Cleanup(func() { http.DefaultClient.Transport = previous })
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func failOnHTTP(t *testing.T) roundTripFunc {
	return func(r *http.Request) (*http.Response, error) {
		t.Fatalf("no debería llamar a MercadoPago: %s %s", r.Method, r.URL)
		return nil, nil
	}
}

func TestGetTransfersPassesStatusFilter(t *testing.T) {
	f := newTransferFixture(
		&domain.Transfer{ID: "t1", Status: domain.TransferStatusAvailable},
		&domain.Transfer{ID: "t2", Status: domain.TransferStatusPaid},
	)
	status := string(domain.TransferStatusAvailable)
	list, err := f.service().GetTransfers(context.Background(), &status, "viewer")
	if err != nil {
		t.Fatalf("GetTransfers: %v", err)
	}
	if f.repo.listFilter == nil || *f.repo.listFilter != status || len(list) != 1 || list[0].ID != "t1" {
		t.Fatalf("filtro no aplicado: filtro=%v lista=%+v", f.repo.listFilter, list)
	}
}

func TestGetTransferOnlyForSellerOrBuyer(t *testing.T) {
	f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer")})
	svc := f.service()
	for _, user := range []string{"seller", "buyer"} {
		if _, err := svc.GetTransfer(context.Background(), "t1", user); err != nil {
			t.Fatalf("%s debería ver la transferencia: %v", user, err)
		}
	}
	if _, err := svc.GetTransfer(context.Background(), "t1", "stranger"); !errors.Is(err, domain.ErrTransferForbidden) {
		t.Fatalf("un tercero no debería ver la transferencia: %v", err)
	}
	if _, err := svc.GetTransfer(context.Background(), "missing", "seller"); err == nil {
		t.Fatal("se esperaba error para una transferencia inexistente")
	}
}

func TestGetTransferWithoutBuyerRejectsEveryoneButSeller(t *testing.T) {
	f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller"})
	if _, err := f.service().GetTransfer(context.Background(), "t1", ""); err == nil {
		t.Fatal("sin comprador, un id vacío no debería pasar")
	}
}

func TestUpdateTransferStatusRejectsStrangers(t *testing.T) {
	f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer"), ChatID: strPtr("chat-1")})
	err := f.service().UpdateTransferStatus(context.Background(), "t1", "stranger", domain.TransferStatusCompleted, nil)
	if !errors.Is(err, domain.ErrTransferForbidden) {
		t.Fatalf("un tercero no debería poder cambiar el estado: %v", err)
	}
	if len(f.repo.statusCalls) != 0 || len(f.messages.messages) != 0 || len(f.pub.published) != 0 {
		t.Fatal("no debería tocar nada")
	}
}

func TestUpdateTransferStatusPostsSystemMessageAndNotifiesTheOtherSide(t *testing.T) {
	f := newTransferFixture(&domain.Transfer{ID: "t1", EventID: "e1", SellerID: "seller", BuyerID: strPtr("buyer"), ChatID: strPtr("chat-1"),
		Status: domain.TransferStatusPaid})
	ticket := "https://example.com/ticket.pdf"
	if err := f.service().UpdateTransferStatus(context.Background(), "t1", "seller", domain.TransferStatusTicketSent, &ticket); err != nil {
		t.Fatalf("UpdateTransferStatus: %v", err)
	}
	if got := f.repo.transfers["t1"]; got.Status != domain.TransferStatusTicketSent || got.TicketFileURL != nil || got.AutoCompleteAt == nil {
		t.Fatalf("un link cargado a mano no se guarda: %+v", got)
	}
	if len(f.messages.messages) != 1 {
		t.Fatalf("se esperaba un mensaje de sistema, hay %d", len(f.messages.messages))
	}
	msg := f.messages.messages[0]
	if msg.ChatID != "chat-1" || msg.Type != domain.MessageTypeSystem || msg.Content != "TICKET_SENT" {
		t.Fatalf("mensaje inesperado: %+v", msg)
	}
	var meta map[string]string
	raw, _ := msg.Metadata.([]byte)
	if err := json.Unmarshal(raw, &meta); err != nil || meta["event_id"] != "e1" || meta["status"] != "TICKET_SENT" {
		t.Fatalf("metadata inválida %q: %v", msg.Metadata, err)
	}
	if f.chats.lastMessages["chat-1"] == "" {
		t.Fatal("no se actualizó el último mensaje del chat")
	}
	if len(f.pub.published) != 1 || f.pub.published[0].UserID != "buyer" {
		t.Fatalf("debería notificar solo al comprador: %+v", f.pub.published)
	}
}

func TestUpdateTransferStatusSystemMessagesPerStatus(t *testing.T) {
	cases := []struct {
		name    string
		from    domain.TransferStatus
		actor   string
		to      domain.TransferStatus
		message string
	}{
		{"vendedor envía la entrada", domain.TransferStatusPaid, "seller", domain.TransferStatusTicketSent, "TICKET_SENT"},
		{"comprador confirma", domain.TransferStatusTicketSent, "buyer", domain.TransferStatusCompleted, "COMPLETED"},
		{"comprador reclama", domain.TransferStatusTicketSent, "buyer", domain.TransferStatusDisputed, "DISPUTED"},
		{"comprador cancela antes de pagar", domain.TransferStatusNegotiating, "buyer", domain.TransferStatusCancelled, "CANCELLED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer"), ChatID: strPtr("chat-1"), Status: tc.from})
			if err := f.service().UpdateTransferStatus(context.Background(), "t1", tc.actor, tc.to, nil); err != nil {
				t.Fatalf("UpdateTransferStatus: %v", err)
			}
			if len(f.messages.messages) != 1 || f.messages.messages[0].Content != tc.message {
				t.Fatalf("mensaje inesperado: %+v", f.messages.messages)
			}
			other := "buyer"
			if tc.actor == "buyer" {
				other = "seller"
			}
			if len(f.pub.published) != 1 || f.pub.published[0].UserID != other {
				t.Fatalf("debería notificar solo a la otra parte (%s): %+v", other, f.pub.published)
			}
		})
	}
}

func TestUpdateTransferStatusConcurrentChangeDoesNotPostMessage(t *testing.T) {
	f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer"), ChatID: strPtr("chat-1"),
		Status: domain.TransferStatusTicketSent})
	// Entre la lectura y el UPDATE otro pedido cerró el trato: el UPDATE condicional no cambia nada.
	repo := &racingTransferRepo{fakeTransferRepo: f.repo, raceTo: domain.TransferStatusCancelled}
	svc := NewTransferService(repo, f.chats, f.messages, f.pub)
	err := svc.UpdateTransferStatus(context.Background(), "t1", "buyer", domain.TransferStatusCompleted, nil)
	if !errors.Is(err, domain.ErrTransferInvalidTransition) {
		t.Fatalf("se esperaba ErrTransferInvalidTransition, vino %v", err)
	}
	if len(f.messages.messages) != 0 || len(f.pub.published) != 0 {
		t.Fatal("un cambio que no se aplicó no se avisa")
	}
}

// racingTransferRepo cambia el estado guardado justo después de que el servicio lo lee.
type racingTransferRepo struct {
	*fakeTransferRepo
	raceTo domain.TransferStatus
}

func (r *racingTransferRepo) GetTransferByID(ctx context.Context, id string) (*domain.Transfer, error) {
	t, err := r.fakeTransferRepo.GetTransferByID(ctx, id)
	if err == nil {
		r.fakeTransferRepo.transfers[id].Status = r.raceTo
	}
	return t, err
}

func TestUpdateTransferStatusDoesNotPostMessageOnRepositoryError(t *testing.T) {
	f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer"), ChatID: strPtr("chat-1"),
		Status: domain.TransferStatusTicketSent})
	f.repo.updateErr = errors.New("db down")
	if err := f.service().UpdateTransferStatus(context.Background(), "t1", "buyer", domain.TransferStatusCompleted, nil); err == nil {
		t.Fatal("se esperaba el error del repositorio")
	}
	if len(f.messages.messages) != 0 || len(f.pub.published) != 0 {
		t.Fatal("no debería avisar un cambio que no se guardó")
	}
}
