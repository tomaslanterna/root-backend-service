package services

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

type transferService struct {
	transferRepo  ports.TransferRepository
	chatRepo      ports.ChatRepository
	messageRepo   ports.MessageRepository
	notifications ports.NotificationPublisher
	publishing    *TransferPublishing
	checkout      *TransferCheckout
}

// TransferEventReader lee el evento de una publicación (ports.EventRepository lo cumple).
type TransferEventReader interface {
	GetEventByID(ctx context.Context, id string, currentUserID string) (*domain.Event, error)
}

// TransferAccountReader lee la cuenta de cobro del vendedor (ports.PaymentAccountRepository lo cumple).
type TransferAccountReader interface {
	GetByUser(ctx context.Context, userID, provider string) (*domain.PaymentAccount, error)
}

// TransferPublishing es lo que hace falta para publicar. Sin esto, publicar responde "pagos no configurados".
type TransferPublishing struct {
	Events   TransferEventReader
	Accounts TransferAccountReader
	Rules    domain.TransferPublishRules
	Now      func() time.Time
}

// NewTransferServiceWithPublishing es NewTransferService con la publicación de B5 prendida.
func NewTransferServiceWithPublishing(
	publishing TransferPublishing,
	transferRepo ports.TransferRepository,
	chatRepo ports.ChatRepository,
	messageRepo ports.MessageRepository,
	publishers ...ports.NotificationPublisher,
) ports.TransferService {
	service := NewTransferService(transferRepo, chatRepo, messageRepo, publishers...).(*transferService)
	if publishing.Events != nil && publishing.Accounts != nil {
		if publishing.Now == nil {
			publishing.Now = time.Now
		}
		service.publishing = &publishing
	}
	return service
}

// TransferPublishRulesFromEnv lee las reglas configurables; un valor que no se entiende deja el de por defecto (y
// lo avisa en el log).
//
//	TRANSFERS_SERVICE_FEE_PERCENT  cargo de servicio al comprador, en % (por defecto 15)
//	TRANSFERS_MAX_OPEN_PER_EVENT   transferencias sin cerrar por persona y evento (por defecto 4)
//	TRANSFERS_TICKETERAS           slugs aceptados separados por coma (vacío: cualquiera)
func TransferPublishRulesFromEnv() domain.TransferPublishRules {
	rules := domain.DefaultTransferPublishRules()
	if raw := strings.TrimSpace(os.Getenv("TRANSFERS_SERVICE_FEE_PERCENT")); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 && v <= 50 {
			rules.ServiceFeePercent = v
		} else {
			log.Printf("⚠️ TRANSFERS_SERVICE_FEE_PERCENT inválido (%q): uso %.1f", raw, rules.ServiceFeePercent)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("TRANSFERS_MAX_OPEN_PER_EVENT")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 && v <= 50 {
			rules.MaxOpenPerEvent = v
		} else {
			log.Printf("⚠️ TRANSFERS_MAX_OPEN_PER_EVENT inválido (%q): uso %d", raw, rules.MaxOpenPerEvent)
		}
	}
	for _, item := range strings.Split(os.Getenv("TRANSFERS_TICKETERAS"), ",") {
		if item = strings.ToLower(strings.TrimSpace(item)); item != "" {
			rules.Ticketeras = append(rules.Ticketeras, item)
		}
	}
	return rules
}

func NewTransferService(
	transferRepo ports.TransferRepository,
	chatRepo ports.ChatRepository,
	messageRepo ports.MessageRepository,
	publishers ...ports.NotificationPublisher,
) ports.TransferService {
	service := &transferService{
		transferRepo: transferRepo,
		chatRepo:     chatRepo,
		messageRepo:  messageRepo,
	}
	if len(publishers) > 0 {
		service.notifications = publishers[0]
	}
	return service
}

// PublishTransfer publica una entrada para transferir: valida el pedido, la cuenta de Mercado Pago del vendedor y el
// evento (tanda, precio tope, moneda, país, fecha), calcula el cargo de servicio y la guarda respetando el tope por
// evento. El KYC lo exige el router (RequireKyc).
func (s *transferService) PublishTransfer(ctx context.Context, sellerID string, input domain.PublishTransferInput) (*domain.Transfer, error) {
	if s.publishing == nil {
		return nil, domain.ErrPaymentsNotConfigured
	}
	p := s.publishing
	in, err := domain.NormalizePublishInput(input, sellerID, p.Rules)
	if err != nil {
		return nil, err
	}

	account, err := p.Accounts.GetByUser(ctx, sellerID, domain.PaymentProviderMercadoPago)
	if errors.Is(err, domain.ErrPaymentAccountNotFound) {
		account, err = nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading seller payment account: %w", err)
	}
	if err := domain.CheckPublishAccount(account); err != nil {
		return nil, err
	}

	event, err := p.Events.GetEventByID(ctx, in.EventID, sellerID)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, domain.ErrEventNotFound) {
		event, err = nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading transfer event: %w", err)
	}
	now := p.Now()
	ticket, err := domain.CheckPublishEvent(event, in, now)
	if err != nil {
		return nil, err
	}

	fee := domain.TransferServiceFee(in.Price, p.Rules.ServiceFeePercent)
	transfer := &domain.Transfer{
		ID:              uuid.New().String(),
		EventID:         event.ID,
		SellerID:        sellerID,
		Status:          domain.TransferStatusAvailable,
		PriceAgreed:     in.Price,
		CreatedAt:       now,
		UpdatedAt:       now,
		Currency:        &ticket.Currency,
		FaceValue:       &ticket.FaceValue,
		TicketTierName:  &ticket.TierName,
		ServiceFee:      &fee,
		DeliveryMethod:  &in.DeliveryMethod,
		Ticketera:       &in.Ticketera,
		ProofFileKey:    &in.ProofFileKey,
		SellerAccountID: &account.ID,
	}
	created, err := s.transferRepo.CreatePublished(ctx, transfer, p.Rules.MaxOpenPerEvent)
	if err != nil {
		return nil, fmt.Errorf("saving transfer: %w", err)
	}
	if !created {
		return nil, domain.PublishLimitError()
	}
	return transfer, nil
}

func (s *transferService) GetTransfers(ctx context.Context, status *string, viewerID string) ([]domain.Transfer, error) {
	transfers, err := s.transferRepo.GetTransfers(ctx, status, viewerID)
	if err != nil {
		return nil, err
	}
	// El link a la entrada es solo para las partes del trato.
	for i := range transfers {
		t := &transfers[i]
		if t.SellerID != viewerID && (t.BuyerID == nil || *t.BuyerID != viewerID) {
			t.TicketFileURL = nil
		}
	}
	return transfers, nil
}

func (s *transferService) GetTransfer(ctx context.Context, transferID, currentUserID string) (*domain.Transfer, error) {
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return nil, err
	}

	// Validate user is part of the transfer (either seller or buyer)
	if transfer.SellerID != currentUserID && (transfer.BuyerID == nil || *transfer.BuyerID != currentUserID) {
		return nil, domain.ErrTransferForbidden
	}

	return transfer, nil
}

func (s *transferService) UpdateTransferStatus(ctx context.Context, transferID, currentUserID string, status domain.TransferStatus, ticketURL *string) error {
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return err
	}

	// Validate authorization
	isSeller := transfer.SellerID == currentUserID
	if !isSeller && (transfer.BuyerID == nil || *transfer.BuyerID != currentUserID) {
		return domain.ErrTransferForbidden
	}
	// Antes se aceptaba cualquier estado de cualquiera de las partes: el comprador podía marcar PAID sin pagar.
	if !domain.TransferStatusChangeAllowed(transfer.Status, isSeller, status) {
		return fmt.Errorf("%w: %s -> %s", domain.ErrTransferInvalidTransition, transfer.Status, status)
	}
	// El comprador que se arrepiente de una reserva la libera: la entrada vuelve a estar a la venta, no se cancela.
	if !isSeller && status == domain.TransferStatusCancelled && transfer.Status == domain.TransferStatusReserved {
		released, err := s.transferRepo.ReleaseReservation(ctx, transferID, currentUserID)
		if err != nil {
			return err
		}
		if !released {
			return fmt.Errorf("%w: status changed concurrently", domain.ErrTransferInvalidTransition)
		}
		if s.notifications != nil {
			_ = s.notifications.Publish(ctx, domain.NotificationInput{UserID: transfer.SellerID, Type: "transfer.released", Category: domain.NotificationAccount,
				Title: "Tu entrada sigue a la venta", Body: "Quien la había reservado no la compró. Ya la puede comprar otra persona.",
				Data: map[string]string{"transfer_id": transferID}, DedupeKey: "transfer.released:" + transferID + ":" + currentUserID + ":" + time.Now().UTC().Format(time.RFC3339)})
		}
		return nil
	}
	// El link a la entrada solo lo carga el vendedor al marcarla como enviada.
	if !isSeller || status != domain.TransferStatusTicketSent {
		ticketURL = nil
	}

	changed, err := s.transferRepo.UpdateStatus(ctx, transferID, []domain.TransferStatus{transfer.Status}, status, ticketURL)
	if err != nil {
		return err
	}
	if !changed {
		// Otro pedido (o el webhook) cambió el estado entre la lectura y el UPDATE.
		return fmt.Errorf("%w: status changed concurrently", domain.ErrTransferInvalidTransition)
	}

	// Emitir un mensaje de sistema en el chat basado en el nuevo estado
	if transfer.ChatID != nil {
		var content string
		switch status {
		case domain.TransferStatusTicketSent:
			content = "TICKET_SENT"
		case domain.TransferStatusCompleted:
			content = "COMPLETED"
		case domain.TransferStatusDisputed:
			content = "DISPUTED"
		case domain.TransferStatusCancelled:
			content = "CANCELLED"
		}

		if content != "" {
			msg := &domain.Message{
				ID:        uuid.New().String(),
				ChatID:    *transfer.ChatID,
				SenderID:  "00000000-0000-0000-0000-000000000000",
				Content:   content,
				Type:      domain.MessageTypeSystem,
				Metadata:  []byte(`{"event_id":"` + transfer.EventID + `","status":"` + string(status) + `"}`),
				Timestamp: time.Now(),
			}
			_ = s.messageRepo.CreateMessage(ctx, msg)
			_ = s.chatRepo.UpdateLastMessage(ctx, *transfer.ChatID, "[Actualización del Trato]")
		}
	}
	if s.notifications != nil {
		body := "La transferencia cambió a " + string(status) + "."
		for _, recipient := range []string{transfer.SellerID, func() string {
			if transfer.BuyerID != nil {
				return *transfer.BuyerID
			}
			return ""
		}()} {
			if recipient == "" || recipient == currentUserID {
				continue
			}
			_ = s.notifications.Publish(ctx, domain.NotificationInput{UserID: recipient, Type: "transfer.status", Category: domain.NotificationAccount,
				Title: "Transferencia actualizada", Body: body, Data: map[string]string{"transfer_id": transferID}, DedupeKey: "transfer.status:" + transferID + ":" + string(status) + ":" + recipient})
		}
	}

	return nil
}

func (s *transferService) HandleMercadoPagoWebhook(ctx context.Context, topic, id string) error {
	if topic != "payment" {
		return nil // Ignore other topics for now
	}

	accessToken := strings.TrimSpace(os.Getenv("MERCADOPAGO_ACCESS_TOKEN"))
	if accessToken == "" {
		return errors.New("mercadopago integration is not configured")
	}

	req, err := http.NewRequestWithContext(ctx, "GET", "https://api.mercadopago.com/v1/payments/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("mercadopago error: status %d", resp.StatusCode)
	}

	var paymentResp struct {
		Status            string `json:"status"`
		ExternalReference string `json:"external_reference"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&paymentResp); err != nil {
		return err
	}

	if paymentResp.Status != "approved" {
		return nil // Payment not approved yet
	}

	transferID := paymentResp.ExternalReference
	if transferID == "" {
		return errors.New("no external_reference in payment")
	}

	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return err
	}

	// Update status to PAID, solo desde un estado pagable. Si ya estaba PAID o el trato avanzó (COMPLETED,
	// DISPUTED, CANCELLED), un reintento de MercadoPago no lo hace retroceder ni repite el mensaje.
	changed, err := s.transferRepo.UpdateStatus(ctx, transferID, domain.PayableTransferStatuses, domain.TransferStatusPaid, nil)
	if err != nil {
		return err
	}
	if !changed {
		logUnappliedPayment(id, transfer)
		return nil
	}

	// Emit system message for PAID
	if transfer.ChatID != nil {
		msg := &domain.Message{
			ID:        uuid.New().String(),
			ChatID:    *transfer.ChatID,
			SenderID:  "00000000-0000-0000-0000-000000000000",
			Content:   "PAID",
			Type:      domain.MessageTypeSystem,
			Metadata:  []byte(`{"event_id":"` + transfer.EventID + `","status":"PAID"}`),
			Timestamp: time.Now(),
		}
		_ = s.messageRepo.CreateMessage(ctx, msg)
		_ = s.chatRepo.UpdateLastMessage(ctx, *transfer.ChatID, "[Pago Confirmado]")
	}

	return nil
}
