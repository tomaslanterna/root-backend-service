package services

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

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
	startDeals  []startDealCall
	listFilter  *string
	createErr   error
	getErr      error
	updateErr   error
}

type transferStatusCall struct {
	id        string
	from      []domain.TransferStatus
	status    domain.TransferStatus
	ticketURL *string
	changed   bool
}

type startDealCall struct{ id, buyerID, chatID string }

func newFakeTransferRepo(transfers ...*domain.Transfer) *fakeTransferRepo {
	repo := &fakeTransferRepo{transfers: map[string]*domain.Transfer{}}
	for _, t := range transfers {
		repo.transfers[t.ID] = t
	}
	return repo
}

func (f *fakeTransferRepo) CreateTransfer(_ context.Context, t *domain.Transfer) error {
	if f.createErr != nil {
		return f.createErr
	}
	f.created = append(f.created, t)
	f.transfers[t.ID] = t
	return nil
}

func (f *fakeTransferRepo) GetTransferByID(_ context.Context, id string) (*domain.Transfer, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	t, ok := f.transfers[id]
	if !ok {
		return nil, errors.New("transfer not found")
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

func (f *fakeTransferRepo) UpdateStartDeal(_ context.Context, id, buyerID, chatID string) error {
	f.startDeals = append(f.startDeals, startDealCall{id: id, buyerID: buyerID, chatID: chatID})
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
func (f *fakeTransferPublisher) NotifyFollow(context.Context, string, string) error   { return nil }
func (f *fakeTransferPublisher) NotifyFollowRequest(context.Context, string, string) error   { return nil }
func (f *fakeTransferPublisher) NotifyFollowAccepted(context.Context, string, string) error   { return nil }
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

func TestCreateTransferStartsAvailableWithSellerAndPrice(t *testing.T) {
	f := newTransferFixture()
	transfer, err := f.service().CreateTransfer(context.Background(), transferEventID, "seller-1", 1500)
	if err != nil {
		t.Fatalf("CreateTransfer: %v", err)
	}
	if transfer.ID == "" || transfer.Status != domain.TransferStatusAvailable || transfer.SellerID != "seller-1" ||
		transfer.EventID != transferEventID || transfer.PriceAgreed != 1500 || transfer.BuyerID != nil || transfer.ChatID != nil {
		t.Fatalf("transferencia inesperada: %+v", transfer)
	}
	if len(f.repo.created) != 1 || f.repo.created[0] != transfer {
		t.Fatalf("no se guardó la transferencia: %+v", f.repo.created)
	}
}

func TestCreateTransferPropagatesRepositoryError(t *testing.T) {
	f := newTransferFixture()
	f.repo.createErr = errors.New("db down")
	if _, err := f.service().CreateTransfer(context.Background(), transferEventID, "seller-1", 10); err == nil {
		t.Fatal("se esperaba el error del repositorio")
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

func TestStartDealCreatesTransferChatAndNotifiesSeller(t *testing.T) {
	f := newTransferFixture(&domain.Transfer{ID: "t1", EventID: "e1", SellerID: "seller", Status: domain.TransferStatusAvailable})
	if err := f.service().StartDeal(context.Background(), "t1", "buyer"); err != nil {
		t.Fatalf("StartDeal: %v", err)
	}
	if len(f.chats.chats) != 1 || f.chats.chats[0].Type != domain.ChatTypeTransfer {
		t.Fatalf("se esperaba un chat TRANSFER: %+v", f.chats.chats)
	}
	chatID := f.chats.chats[0].ID
	users := map[string]bool{}
	for _, p := range f.chats.participants {
		if p.ChatID != chatID {
			t.Fatalf("participante en otro chat: %+v", p)
		}
		users[p.UserID] = true
	}
	if len(users) != 2 || !users["seller"] || !users["buyer"] {
		t.Fatalf("participantes inesperados: %+v", users)
	}
	if len(f.repo.startDeals) != 1 || f.repo.startDeals[0] != (startDealCall{id: "t1", buyerID: "buyer", chatID: chatID}) {
		t.Fatalf("UpdateStartDeal inesperado: %+v", f.repo.startDeals)
	}
	if len(f.pub.published) != 1 || f.pub.published[0].UserID != "seller" || f.pub.published[0].Type != "transfer.started" ||
		f.pub.published[0].DedupeKey != "transfer.started:t1" {
		t.Fatalf("notificación inesperada: %+v", f.pub.published)
	}
}

func TestStartDealRejectsTransfersThatAreNotAvailable(t *testing.T) {
	cases := map[string]*domain.Transfer{
		"en negociación":     {ID: "t1", SellerID: "seller", Status: domain.TransferStatusNegotiating},
		"ya tiene comprador": {ID: "t1", SellerID: "seller", Status: domain.TransferStatusAvailable, BuyerID: strPtr("other")},
		"pagada":             {ID: "t1", SellerID: "seller", Status: domain.TransferStatusPaid},
	}
	for name, transfer := range cases {
		t.Run(name, func(t *testing.T) {
			f := newTransferFixture(transfer)
			err := f.service().StartDeal(context.Background(), "t1", "buyer")
			if err == nil || err.Error() != "transfer is not available" {
				t.Fatalf("se esperaba 'transfer is not available', vino %v", err)
			}
			if len(f.chats.chats) != 0 || len(f.repo.startDeals) != 0 || len(f.pub.published) != 0 {
				t.Fatal("no debería tocar chats, la transferencia ni notificar")
			}
		})
	}
}

func TestStartDealStopsWhenChatCannotBeCreated(t *testing.T) {
	f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", Status: domain.TransferStatusAvailable})
	f.chats.createErr = errors.New("db down")
	if err := f.service().StartDeal(context.Background(), "t1", "buyer"); err == nil {
		t.Fatal("se esperaba error")
	}
	if len(f.repo.startDeals) != 0 {
		t.Fatal("no debería marcar la transferencia si no hay chat")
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
		Status: domain.TransferStatusNegotiating})
	ticket := "https://example.com/ticket.pdf"
	if err := f.service().UpdateTransferStatus(context.Background(), "t1", "seller", domain.TransferStatusTicketSent, &ticket); err != nil {
		t.Fatalf("UpdateTransferStatus: %v", err)
	}
	if calls := f.repo.changedCalls(); len(calls) != 1 || calls[0].status != domain.TransferStatusTicketSent ||
		calls[0].ticketURL == nil || *calls[0].ticketURL != ticket {
		t.Fatalf("UpdateStatus inesperado: %+v", f.repo.statusCalls)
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
		{"vendedor envía la entrada", domain.TransferStatusNegotiating, "seller", domain.TransferStatusTicketSent, "TICKET_SENT"},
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

func setMercadoPagoEnv(t *testing.T, frontendURL string) {
	t.Helper()
	t.Setenv("MERCADOPAGO_ACCESS_TOKEN", "test-token")
	t.Setenv("PUBLIC_API_URL", "https://api.example.com")
	t.Setenv("FRONTEND_URL", frontendURL)
	t.Setenv("MERCADOPAGO_WEBHOOK_SECRET", "mp-secret")
}

func TestCreatePaymentPreferenceOnlyForBuyerInPayableStatus(t *testing.T) {
	setMercadoPagoEnv(t, "https://app.example.com")
	stubMercadoPago(t, failOnHTTP(t))
	cases := []struct {
		name     string
		transfer *domain.Transfer
		buyer    string
	}{
		{"sin comprador", &domain.Transfer{ID: "t1", SellerID: "seller", Status: domain.TransferStatusNegotiating}, "buyer"},
		{"otro usuario", &domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer"), Status: domain.TransferStatusNegotiating}, "seller"},
		{"ya pagada", &domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer"), Status: domain.TransferStatusPaid}, "buyer"},
		{"cancelada", &domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer"), Status: domain.TransferStatusCancelled}, "buyer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTransferFixture(tc.transfer)
			if _, err := f.service().CreatePaymentPreference(context.Background(), "t1", tc.buyer); err == nil {
				t.Fatal("se esperaba error")
			}
		})
	}
}

func TestCreatePaymentPreferenceErrorsAreTyped(t *testing.T) {
	setMercadoPagoEnv(t, "https://app.example.com")
	stubMercadoPago(t, failOnHTTP(t))
	f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer"), Status: domain.TransferStatusNegotiating})
	if _, err := f.service().CreatePaymentPreference(context.Background(), "t1", "seller"); !errors.Is(err, domain.ErrTransferForbidden) {
		t.Fatalf("quien no compra: se esperaba ErrTransferForbidden, vino %v", err)
	}
	f = newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer"), Status: domain.TransferStatusCompleted})
	if _, err := f.service().CreatePaymentPreference(context.Background(), "t1", "buyer"); !errors.Is(err, domain.ErrTransferInvalidTransition) {
		t.Fatalf("trato cerrado: se esperaba ErrTransferInvalidTransition, vino %v", err)
	}
}

func TestCreatePaymentPreferenceRequiresConfiguration(t *testing.T) {
	stubMercadoPago(t, failOnHTTP(t))
	for _, missing := range []string{"MERCADOPAGO_ACCESS_TOKEN", "PUBLIC_API_URL", "MERCADOPAGO_WEBHOOK_SECRET"} {
		t.Run(missing, func(t *testing.T) {
			setMercadoPagoEnv(t, "https://app.example.com")
			t.Setenv(missing, "")
			f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer"), Status: domain.TransferStatusNegotiating})
			_, err := f.service().CreatePaymentPreference(context.Background(), "t1", "buyer")
			if !errors.Is(err, domain.ErrPaymentsNotConfigured) {
				t.Fatalf("sin %s: se esperaba ErrPaymentsNotConfigured, vino %v", missing, err)
			}
		})
	}
}

func TestCreatePaymentPreferenceSendsPreferenceAndReturnsInitPoint(t *testing.T) {
	for _, tc := range []struct {
		frontend   string
		autoReturn bool
	}{{"https://app.example.com", true}, {"http://localhost:3000", false}} {
		t.Run(tc.frontend, func(t *testing.T) {
			setMercadoPagoEnv(t, tc.frontend)
			var payload map[string]interface{}
			stubMercadoPago(t, func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodPost || r.URL.String() != "https://api.mercadopago.com/checkout/preferences" {
					t.Fatalf("request inesperado: %s %s", r.Method, r.URL)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
					t.Fatalf("Authorization = %q", got)
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Fatalf("payload inválido: %v", err)
				}
				return jsonResponse(http.StatusCreated, `{"init_point":"https://mp.example/checkout/123"}`), nil
			})
			f := newTransferFixture(&domain.Transfer{ID: "t1", EventID: "e1", SellerID: "seller", BuyerID: strPtr("buyer"),
				Status: domain.TransferStatusNegotiating, PriceAgreed: 2500})
			initPoint, err := f.service().CreatePaymentPreference(context.Background(), "t1", "buyer")
			if err != nil {
				t.Fatalf("CreatePaymentPreference: %v", err)
			}
			if initPoint != "https://mp.example/checkout/123" {
				t.Fatalf("init_point = %q", initPoint)
			}
			if payload["external_reference"] != "t1" || payload["notification_url"] != "https://api.example.com/v1/webhooks/mercadopago" {
				t.Fatalf("payload inesperado: %+v", payload)
			}
			items, _ := payload["items"].([]interface{})
			if len(items) != 1 || items[0].(map[string]interface{})["unit_price"] != 2500.0 {
				t.Fatalf("items inesperados: %+v", payload["items"])
			}
			backURLs, _ := payload["back_urls"].(map[string]interface{})
			if backURLs["success"] != tc.frontend+"/transfers/t1?status=success" {
				t.Fatalf("back_urls inesperadas: %+v", backURLs)
			}
			if _, has := payload["auto_return"]; has != tc.autoReturn {
				t.Fatalf("auto_return presente=%v, se esperaba %v", has, tc.autoReturn)
			}
		})
	}
}

func TestCreatePaymentPreferenceReturnsErrorWhenMercadoPagoFails(t *testing.T) {
	setMercadoPagoEnv(t, "https://app.example.com")
	stubMercadoPago(t, func(*http.Request) (*http.Response, error) {
		return jsonResponse(http.StatusBadRequest, `{"message":"invalid"}`), nil
	})
	f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", BuyerID: strPtr("buyer"), Status: domain.TransferStatusTicketSent})
	if _, err := f.service().CreatePaymentPreference(context.Background(), "t1", "buyer"); err == nil {
		t.Fatal("se esperaba error")
	}
}

func paymentResponder(t *testing.T, wantID, body string, status int) roundTripFunc {
	return func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.String() != "https://api.mercadopago.com/v1/payments/"+wantID {
			t.Fatalf("request inesperado: %s %s", r.Method, r.URL)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Fatalf("Authorization = %q", got)
		}
		return jsonResponse(status, body), nil
	}
}

func TestHandleMercadoPagoWebhookIgnoresOtherTopics(t *testing.T) {
	t.Setenv("MERCADOPAGO_ACCESS_TOKEN", "test-token")
	stubMercadoPago(t, failOnHTTP(t))
	f := newTransferFixture()
	if err := f.service().HandleMercadoPagoWebhook(context.Background(), "merchant_order", "123"); err != nil {
		t.Fatalf("se esperaba nil, vino %v", err)
	}
}

func TestHandleMercadoPagoWebhookMarksApprovedPaymentAsPaid(t *testing.T) {
	t.Setenv("MERCADOPAGO_ACCESS_TOKEN", "test-token")
	stubMercadoPago(t, paymentResponder(t, "987", `{"status":"approved","external_reference":"t1"}`, http.StatusOK))
	f := newTransferFixture(&domain.Transfer{ID: "t1", EventID: "e1", SellerID: "seller", BuyerID: strPtr("buyer"),
		ChatID: strPtr("chat-1"), Status: domain.TransferStatusNegotiating})
	if err := f.service().HandleMercadoPagoWebhook(context.Background(), "payment", "987"); err != nil {
		t.Fatalf("HandleMercadoPagoWebhook: %v", err)
	}
	if calls := f.repo.changedCalls(); len(calls) != 1 || calls[0].status != domain.TransferStatusPaid || calls[0].id != "t1" {
		t.Fatalf("UpdateStatus inesperado: %+v", f.repo.statusCalls)
	}
	if len(f.messages.messages) != 1 || f.messages.messages[0].Content != "PAID" || f.messages.messages[0].ChatID != "chat-1" {
		t.Fatalf("mensaje PAID inesperado: %+v", f.messages.messages)
	}
}

func TestHandleMercadoPagoWebhookDoesNotMoveClosedOrPaidTransfers(t *testing.T) {
	for _, status := range []domain.TransferStatus{domain.TransferStatusPaid, domain.TransferStatusCompleted, domain.TransferStatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			t.Setenv("MERCADOPAGO_ACCESS_TOKEN", "test-token")
			stubMercadoPago(t, paymentResponder(t, "987", `{"status":"approved","external_reference":"t1"}`, http.StatusOK))
			f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", ChatID: strPtr("chat-1"), Status: status})
			if err := f.service().HandleMercadoPagoWebhook(context.Background(), "payment", "987"); err != nil {
				t.Fatalf("HandleMercadoPagoWebhook: %v", err)
			}
			if len(f.repo.changedCalls()) != 0 || len(f.messages.messages) != 0 || f.repo.transfers["t1"].Status != status {
				t.Fatalf("una notificación repetida o tardía no debería mover %s ni avisar", status)
			}
		})
	}
}

func TestHandleMercadoPagoWebhookIgnoresPaymentsNotApproved(t *testing.T) {
	t.Setenv("MERCADOPAGO_ACCESS_TOKEN", "test-token")
	stubMercadoPago(t, paymentResponder(t, "987", `{"status":"pending","external_reference":"t1"}`, http.StatusOK))
	f := newTransferFixture(&domain.Transfer{ID: "t1", SellerID: "seller", Status: domain.TransferStatusNegotiating})
	if err := f.service().HandleMercadoPagoWebhook(context.Background(), "payment", "987"); err != nil {
		t.Fatalf("HandleMercadoPagoWebhook: %v", err)
	}
	if len(f.repo.changedCalls()) != 0 {
		t.Fatal("un pago pendiente no debería marcar la transferencia")
	}
}

func TestHandleMercadoPagoWebhookErrors(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		status int
	}{
		{"sin external_reference", `{"status":"approved"}`, http.StatusOK},
		{"transferencia inexistente", `{"status":"approved","external_reference":"missing"}`, http.StatusOK},
		{"MercadoPago responde error", `{}`, http.StatusNotFound},
		{"respuesta ilegible", `no-json`, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MERCADOPAGO_ACCESS_TOKEN", "test-token")
			stubMercadoPago(t, paymentResponder(t, "987", tc.body, tc.status))
			f := newTransferFixture()
			if err := f.service().HandleMercadoPagoWebhook(context.Background(), "payment", "987"); err == nil {
				t.Fatal("se esperaba error")
			}
			if len(f.repo.changedCalls()) != 0 {
				t.Fatal("no debería marcar nada")
			}
		})
	}
}

func TestHandleMercadoPagoWebhookRequiresAccessToken(t *testing.T) {
	t.Setenv("MERCADOPAGO_ACCESS_TOKEN", "")
	stubMercadoPago(t, failOnHTTP(t))
	f := newTransferFixture()
	if err := f.service().HandleMercadoPagoWebhook(context.Background(), "payment", "987"); err == nil {
		t.Fatal("se esperaba error sin token")
	}
}
