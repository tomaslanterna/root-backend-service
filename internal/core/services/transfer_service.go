package services

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/ioutil"
	"net/http"
	"net/url"
	"os"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"strings"
	"time"

	"github.com/google/uuid"
)

type transferService struct {
	transferRepo  ports.TransferRepository
	chatRepo      ports.ChatRepository
	messageRepo   ports.MessageRepository
	notifications ports.NotificationPublisher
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

func (s *transferService) CreateTransfer(ctx context.Context, eventID, sellerID string, price float64) (*domain.Transfer, error) {
	// Sin precio positivo MercadoPago rechaza el pago recién al final; un event_id que no es UUID terminaba en 500.
	if price <= 0 {
		return nil, fmt.Errorf("%w: price must be greater than zero", domain.ErrTransferInvalidInput)
	}
	if _, err := uuid.Parse(eventID); err != nil {
		return nil, fmt.Errorf("%w: invalid event_id", domain.ErrTransferInvalidInput)
	}
	transfer := &domain.Transfer{
		ID:          uuid.New().String(),
		EventID:     eventID,
		SellerID:    sellerID,
		BuyerID:     nil,
		ChatID:      nil,
		Status:      domain.TransferStatusAvailable,
		PriceAgreed: price,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}

	if err := s.transferRepo.CreateTransfer(ctx, transfer); err != nil {
		return nil, err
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

func (s *transferService) StartDeal(ctx context.Context, transferID, buyerID string) error {
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return err
	}

	if transfer.Status != domain.TransferStatusAvailable || transfer.BuyerID != nil {
		return errors.New("transfer is not available")
	}
	if transfer.SellerID == buyerID {
		return fmt.Errorf("%w: cannot buy your own transfer", domain.ErrTransferInvalidInput)
	}

	chatID := uuid.New().String()
	chat := &domain.Chat{
		ID:        chatID,
		Type:      domain.ChatTypeTransfer,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	if err := s.chatRepo.CreateChat(ctx, chat); err != nil {
		return fmt.Errorf("creating transfer chat: %w", err)
	}
	if err := s.chatRepo.AddParticipant(ctx, &domain.ChatParticipant{ChatID: chatID, UserID: transfer.SellerID, JoinedAt: time.Now()}); err != nil {
		return fmt.Errorf("adding seller to transfer chat: %w", err)
	}
	if err := s.chatRepo.AddParticipant(ctx, &domain.ChatParticipant{ChatID: chatID, UserID: buyerID, JoinedAt: time.Now()}); err != nil {
		return fmt.Errorf("adding buyer to transfer chat: %w", err)
	}

	if err := s.transferRepo.UpdateStartDeal(ctx, transferID, buyerID, chatID); err != nil {
		return err
	}
	if s.notifications != nil {
		_ = s.notifications.Publish(ctx, domain.NotificationInput{UserID: transfer.SellerID, Type: "transfer.started", Category: domain.NotificationAccount,
			Title: "Interés en tu entrada", Body: "Alguien quiere iniciar la transferencia de tu entrada.", Data: map[string]string{"transfer_id": transferID}, DedupeKey: "transfer.started:" + transferID})
	}
	return nil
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

func (s *transferService) CreatePaymentPreference(ctx context.Context, transferID, buyerID string) (string, error) {
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if err != nil {
		return "", err
	}
	if transfer.BuyerID == nil || *transfer.BuyerID != buyerID {
		return "", fmt.Errorf("%w: user is not the buyer of this transfer", domain.ErrTransferForbidden)
	}
	// Se paga con la transferencia reservada para quien compra; la entrada se entrega después del pago.
	if transfer.Status != domain.TransferStatusNegotiating && transfer.Status != domain.TransferStatusReserved {
		return "", fmt.Errorf("%w: transfer is not in a valid status to pay", domain.ErrTransferInvalidTransition)
	}

	accessToken := strings.TrimSpace(os.Getenv("MERCADOPAGO_ACCESS_TOKEN"))
	publicAPIURL := os.Getenv("PUBLIC_API_URL")

	// Sin el secreto del webhook la confirmación del pago se rechaza (ver MercadoPagoWebhook): no se cobra algo que
	// después no se puede confirmar.
	webhookSecret := strings.TrimSpace(os.Getenv("MERCADOPAGO_WEBHOOK_SECRET"))
	if accessToken == "" || publicAPIURL == "" || webhookSecret == "" {
		return "", domain.ErrPaymentsNotConfigured
	}

	frontendURL := os.Getenv("FRONTEND_URL")
	if frontendURL == "" {
		frontendURL = "http://localhost:3000" // Default for local dev
	}

	payload := map[string]interface{}{
		"items": []map[string]interface{}{
			{
				"title":       fmt.Sprintf("Transferencia - Evento %s", transfer.EventID),
				"quantity":    1,
				"unit_price":  transfer.PriceAgreed,
				"currency_id": "ARS",
			},
		},
		"back_urls": map[string]string{
			"success": fmt.Sprintf("%s/transfers/%s?status=success", frontendURL, transferID),
			"failure": fmt.Sprintf("%s/transfers/%s?status=failure", frontendURL, transferID),
			"pending": fmt.Sprintf("%s/transfers/%s?status=pending", frontendURL, transferID),
		},
		"external_reference": transferID,
		"notification_url":   fmt.Sprintf("%s/v1/webhooks/mercadopago", publicAPIURL),
	}

	// Mercado Pago requires back_urls to be HTTPS if auto_return is enabled
	if len(frontendURL) >= 5 && frontendURL[:5] == "https" {
		payload["auto_return"] = "approved"
	}

	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encoding mercadopago preference: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, "POST", "https://api.mercadopago.com/checkout/preferences", bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("creating mercadopago preference: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		b, _ := ioutil.ReadAll(resp.Body)
		return "", fmt.Errorf("mercadopago error: status %d - body: %s", resp.StatusCode, string(b))
	}

	var mpResp struct {
		InitPoint string `json:"init_point"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&mpResp); err != nil {
		return "", fmt.Errorf("decoding mercadopago preference: %w", err)
	}

	return mpResp.InitPoint, nil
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
