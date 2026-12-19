package services

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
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
	payments      paymentWorker
	tickets       TransferTicketStorage
	disputes      *TransferDisputes
}

// TransferEventReader lee el evento de una publicación (ports.EventRepository lo cumple).
type TransferEventReader interface {
	GetEventByID(ctx context.Context, id string, currentUserID string) (*domain.Event, error)
}

// TransferAccountReader lee la cuenta de cobro del vendedor (ports.PaymentAccountRepository lo cumple).
type TransferAccountReader interface {
	GetByUser(ctx context.Context, userID, provider string) (*domain.PaymentAccount, error)
}

// TransferProofFiles baja el comprobante subido (s3.S3Service lo cumple).
type TransferProofFiles interface {
	GetObjectLimited(ctx context.Context, key string, maxBytes int64) ([]byte, error)
}

// TransferProofReader revisa que el comprobante sea el original y lee la compra (transferproof.Verifier lo cumple).
// Los rechazos del archivo vienen como *domain.TransferPublishError; cualquier otro error es que no se pudo leer.
type TransferProofReader interface {
	ReadProof(ctx context.Context, proof domain.TransferProofDocument, expected domain.TransferProofExpectation) (*domain.TransferProofReading, error)
}

// proofCheckTimeout: lo máximo que se espera para bajar y leer el comprobante al publicar.
const proofCheckTimeout = 20 * time.Second

// TransferPublishing es lo que hace falta para publicar. Sin esto, publicar responde "pagos no configurados".
type TransferPublishing struct {
	Events   TransferEventReader
	Accounts TransferAccountReader
	Rules    domain.TransferPublishRules
	Now      func() time.Time
	// ProofFiles y Proofs revisan el comprobante contra la tanda elegida. Sin alguno de los dos no se puede
	// publicar (proof_check_unavailable): falla cerrado.
	ProofFiles TransferProofFiles
	Proofs     TransferProofReader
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
//	TRANSFER_PROOF_SCREENSHOT_TICKETERAS  ticketeras que solo dan una captura, por coma (vacío: entraste)
func TransferPublishRulesFromEnv() domain.TransferPublishRules {
	rules := domain.DefaultTransferPublishRules()
	rules.ScreenshotTicketeras = domain.TransferScreenshotTicketeras(os.Getenv("TRANSFER_PROOF_SCREENSHOT_TICKETERAS"))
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
// evento. Antes de guardar, el comprobante tiene que ser el original de la ticketera y coincidir con el evento, la
// tanda y su precio (checkPublishProof). El KYC lo exige el router (RequireKyc).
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
	purchase, err := checkPublishProof(ctx, p, event, in, ticket)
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
		ProofOrderKey:   &purchase.orderKey,
		ProofQuantity:   &purchase.quantity,
	}
	transfer.FillProofVerified()
	// El repositorio respeta, en la misma transacción, el tope por evento y el tope por comprobante.
	created, err := s.transferRepo.CreatePublished(ctx, transfer, p.Rules.MaxOpenPerEvent)
	if code := domain.PublishErrorCode(err); code != "" {
		log.Printf("transfers proof check: event=%s verdict=%s", event.ID, code)
		return nil, err
	}
	if err != nil {
		return nil, fmt.Errorf("saving transfer: %w", err)
	}
	if !created {
		return nil, domain.PublishLimitError()
	}
	return transfer, nil
}

// proofPurchase es lo que se guarda de la compra para el tope por comprobante.
type proofPurchase struct {
	orderKey string // domain.ProofOrderKey
	quantity int    // entradas de la tanda elegida (mínimo 1)
}

// checkPublishProof baja el comprobante, lo hace leer y lo compara con la tanda elegida. De lo leído solo se guarda
// la clave de la compra y la cantidad de la tanda (para el tope por comprobante); en el log queda solo el veredicto
// (sin datos del comprobante).
func checkPublishProof(ctx context.Context, p *TransferPublishing, event *domain.Event, in domain.PublishTransferInput, ticket domain.PublishedTicket) (proofPurchase, error) {
	verdict := func(code string) {
		if code == "" {
			code = "ok"
		}
		log.Printf("transfers proof check: event=%s verdict=%s", event.ID, code)
	}
	if p.ProofFiles == nil || p.Proofs == nil {
		log.Printf("transfers proof check: lector de comprobantes sin configurar")
		verdict(domain.PublishErrProofCheckUnavailable)
		return proofPurchase{}, domain.ProofCheckUnavailableError()
	}
	format := domain.TransferProofFormatFromKey(in.ProofFileKey)
	if format == "" {
		return proofPurchase{}, domain.ProofScreenshotError()
	}
	ctx, cancel := context.WithTimeout(ctx, proofCheckTimeout)
	defer cancel()

	data, err := p.ProofFiles.GetObjectLimited(ctx, in.ProofFileKey, domain.MaxTransferProofBytes)
	if err != nil || len(data) == 0 || len(data) > domain.MaxTransferProofBytes {
		log.Printf("transfers proof check: no se pudo bajar el comprobante (%d bytes): %v", len(data), err)
		verdict(domain.PublishErrProofCheckUnavailable)
		return proofPurchase{}, domain.ProofCheckUnavailableError()
	}
	expected := domain.TransferProofExpectation{
		EventTitle: event.Title, EventDate: event.Date, TierName: ticket.TierName,
		FaceValue: ticket.FaceValue, Currency: ticket.Currency, Ticketera: in.Ticketera,
	}
	reading, err := p.Proofs.ReadProof(ctx, domain.TransferProofDocument{Format: format, Data: data}, expected)
	if err != nil {
		var rejected *domain.TransferPublishError
		if errors.As(err, &rejected) {
			verdict(rejected.Code)
			return proofPurchase{}, rejected
		}
		log.Printf("transfers proof check: no se pudo leer: %v", err)
		verdict(domain.PublishErrProofCheckUnavailable)
		return proofPurchase{}, domain.ProofCheckUnavailableError()
	}
	if reading == nil {
		verdict(domain.PublishErrProofCheckUnavailable)
		return proofPurchase{}, domain.ProofCheckUnavailableError()
	}
	if err := domain.CheckProofReading(*reading, expected); err != nil {
		verdict(domain.PublishErrorCode(err))
		return proofPurchase{}, err
	}
	verdict("")
	return proofPurchase{
		orderKey: domain.ProofOrderKey(in.Ticketera, reading.OrderID, data),
		quantity: domain.ProofTierQuantity(reading.Quantity),
	}, nil
}

func (s *transferService) GetTransfers(ctx context.Context, status *string, viewerID string) ([]domain.Transfer, error) {
	transfers, err := s.transferRepo.GetTransfers(ctx, status, viewerID)
	if err != nil {
		return nil, err
	}
	// El link a la entrada es solo para las partes del trato (firmado, si se subió a root).
	for i := range transfers {
		s.presentTransfer(ctx, &transfers[i], viewerID)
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
	s.presentTransfer(ctx, transfer, currentUserID)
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
			n := noticeReleased(s.noticeEventTitle(ctx, transfer), releaseBuyerLeft)
			_ = s.notifications.Publish(ctx, domain.NotificationInput{UserID: transfer.SellerID, Type: "transfer.released", Category: domain.NotificationAccount,
				Title: n.Title, Body: n.Body,
				Data: map[string]string{"transfer_id": transferID}, DedupeKey: "transfer.released:" + transferID + ":" + currentUserID + ":" + time.Now().UTC().Format(time.RFC3339)})
		}
		return nil
	}
	// Entregar y confirmar van por los mismos pasos que POST /deliver y /confirm. Ya no se acepta un link a la entrada
	// cargado a mano: la entrada se sube a root (o se transfiere en la ticketera).
	switch {
	case isSeller && status == domain.TransferStatusTicketSent:
		_, err := s.DeliverTicket(ctx, transferID, currentUserID, nil)
		return err
	case !isSeller && status == domain.TransferStatusCompleted:
		_, err := s.ConfirmReceived(ctx, transferID, currentUserID)
		return err
	case !isSeller && status == domain.TransferStatusDisputed && s.disputes != nil:
		// La web vieja reclama sin motivo; el vendedor y el ADMIN lo completan por el chat.
		_, err := s.OpenDispute(ctx, transferID, currentUserID, "Reclamo abierto desde la app, sin detalle.", nil)
		return err
	}
	ticketURL = nil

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
	// Por acá llegan las cancelaciones y, sin disputas configuradas, un reclamo de la web vieja (entregar, confirmar y
	// reclamar van por sus pasos de arriba).
	if s.notifications != nil && (status == domain.TransferStatusCancelled || status == domain.TransferStatusDisputed) {
		kind, n := "transfer.cancelled", noticeCancelled(s.noticeEventTitle(ctx, transfer), isSeller)
		if status == domain.TransferStatusDisputed {
			kind, n = "transfer.disputed", noticeDisputed(s.noticeEventTitle(ctx, transfer), time.Now().Add(domain.TransferDisputeReplyWindow))
		}
		for _, recipient := range []string{transfer.SellerID, func() string {
			if transfer.BuyerID != nil {
				return *transfer.BuyerID
			}
			return ""
		}()} {
			if recipient == "" || recipient == currentUserID {
				continue
			}
			_ = s.notifications.Publish(ctx, domain.NotificationInput{UserID: recipient, Type: kind, Category: domain.NotificationAccount,
				Title: n.Title, Body: n.Body, Data: map[string]string{"transfer_id": transferID}, DedupeKey: kind + ":" + transferID + ":" + recipient})
		}
	}

	return nil
}
