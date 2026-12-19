package services

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"

	"github.com/google/uuid"
)

// TransferSellerTokens da el token de cobro del vendedor (ports.PaymentAccountService lo cumple).
type TransferSellerTokens interface {
	SellerAccessToken(ctx context.Context, userID string) (token, accountID string, err error)
	ReportRejectedToken(ctx context.Context, userID string) error
}

// TransferPaymentAccounts busca la cuenta del vendedor por el user_id de una notificación
// (ports.PaymentAccountRepository lo cumple).
type TransferPaymentAccounts interface {
	GetByProviderUserID(ctx context.Context, provider, providerUserID string) (*domain.PaymentAccount, error)
	GetByUser(ctx context.Context, userID, provider string) (*domain.PaymentAccount, error)
}

// TransferCheckout es lo que hace falta para reservar, cobrar y confirmar pagos con Mercado Pago Split. Sin esto (o sin
// PublicAPIURL o sin el secreto del webhook), reservar y pagar responden "pagos no disponibles": no se reserva lo que
// no se puede cobrar ni se cobra lo que después no se puede confirmar.
type TransferCheckout struct {
	Provider ports.PaymentProvider
	Sellers  TransferSellerTokens
	// Payments y Accounts confirman los pagos que avisa el webhook (B7).
	Payments ports.PaymentRepository
	Accounts TransferPaymentAccounts
	Rules    domain.TransferCheckoutRules
	// PublicAPIURL arma notification_url (https). FrontendURL arma las URLs de vuelta a /transfers/{id}.
	PublicAPIURL      string
	FrontendURL       string
	WebhookConfigured bool
	Now               func() time.Time
}

func (c *TransferCheckout) ready() bool {
	return c != nil && c.Provider != nil && c.Sellers != nil && c.Payments != nil && c.Accounts != nil &&
		c.PublicAPIURL != "" && c.WebhookConfigured
}

// WithCheckout prende reservar y pagar con el token del vendedor.
func WithCheckout(service ports.TransferService, checkout TransferCheckout) ports.TransferService {
	s, ok := service.(*transferService)
	if !ok {
		return service
	}
	if checkout.Now == nil {
		checkout.Now = time.Now
	}
	if checkout.Rules.ReservationTTL <= 0 {
		checkout.Rules.ReservationTTL = domain.DefaultTransferReservationTTL
	}
	checkout.PublicAPIURL = strings.TrimRight(strings.TrimSpace(checkout.PublicAPIURL), "/")
	checkout.FrontendURL = strings.TrimRight(strings.TrimSpace(checkout.FrontendURL), "/")
	s.checkout = &checkout
	return s
}

// TransferCheckoutRulesFromEnv lee las reglas configurables del cobro; un valor que no se entiende deja el de por
// defecto (y lo avisa en el log).
//
//	TRANSFERS_RESERVATION_MINUTES    cuánto dura una reserva (por defecto 15; de 5 a 60)
//	TRANSFERS_PROVIDER_FEE_PERCENT   comisión estimada de Mercado Pago con IVA (por defecto 7,31; de 0 a 20)
//	TRANSFERS_ALLOW_CASH             true deja pagar con Abitab y RedPagos (por defecto no)
func TransferCheckoutRulesFromEnv() domain.TransferCheckoutRules {
	rules := domain.DefaultTransferCheckoutRules()
	if raw := strings.TrimSpace(os.Getenv("TRANSFERS_RESERVATION_MINUTES")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 5 && v <= 60 {
			rules.ReservationTTL = time.Duration(v) * time.Minute
		} else {
			log.Printf("⚠️ TRANSFERS_RESERVATION_MINUTES inválido (%q): uso %s", raw, rules.ReservationTTL)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("TRANSFERS_PROVIDER_FEE_PERCENT")); raw != "" {
		if v, err := strconv.ParseFloat(strings.ReplaceAll(raw, ",", "."), 64); err == nil && v >= 0 && v <= 20 {
			rules.ProviderFeePercent = v
		} else {
			log.Printf("⚠️ TRANSFERS_PROVIDER_FEE_PERCENT inválido (%q): uso %.2f", raw, rules.ProviderFeePercent)
		}
	}
	if raw := strings.TrimSpace(os.Getenv("TRANSFERS_ALLOW_CASH")); raw != "" {
		if v, err := strconv.ParseBool(raw); err == nil {
			rules.AllowCash = v
		} else {
			log.Printf("⚠️ TRANSFERS_ALLOW_CASH inválido (%q): sin efectivo", raw)
		}
	}
	return rules
}

// loadTransfer lee la transferencia; si no existe devuelve nil sin error (las reglas de domain dan el rechazo).
func (s *transferService) loadTransfer(ctx context.Context, transferID string) (*domain.Transfer, error) {
	transfer, err := s.transferRepo.GetTransferByID(ctx, transferID)
	if errors.Is(err, domain.ErrTransferNotFound) {
		return nil, nil
	}
	return transfer, err
}

// transferEvent lee el evento de la transferencia si hay de dónde; nil si no existe o no se puede leer.
func (s *transferService) transferEvent(ctx context.Context, eventID, viewerID string) (*domain.Event, error) {
	if s.publishing == nil || s.publishing.Events == nil {
		return nil, nil
	}
	event, err := s.publishing.Events.GetEventByID(ctx, eventID, viewerID)
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, domain.ErrEventNotFound) {
		return nil, nil
	}
	return event, err
}

// ReserveTransfer reserva la entrada para quien compra (POST /v1/transfers/{id}/reserve, reemplaza start-deal). El KYC
// lo exige el router. Mientras dura la reserva nadie más la puede comprar; si vence, cualquiera la puede reservar.
func (s *transferService) ReserveTransfer(ctx context.Context, transferID, buyerID string) (*domain.Transfer, error) {
	if !s.checkout.ready() {
		return nil, domain.CheckoutPaymentsUnavailableError()
	}
	now := s.checkout.Now()
	transfer, err := s.loadTransfer(ctx, transferID)
	if err != nil {
		return nil, err
	}
	alreadyMine, err := domain.CheckReserve(transfer, buyerID, now)
	if err != nil {
		return nil, err
	}
	if alreadyMine {
		return transfer, nil
	}
	event, err := s.transferEvent(ctx, transfer.EventID, buyerID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckReserveEvent(event, now); err != nil {
		return nil, err
	}

	chatID := uuid.New().String()
	until := now.Add(s.checkout.Rules.ReservationTTL)
	reserved, err := s.transferRepo.Reserve(ctx, transferID, buyerID, chatID, until, now)
	if err != nil {
		return nil, err
	}
	if reserved == nil {
		// Otro comprador la reservó entre la lectura y el UPDATE.
		return nil, domain.ErrCheckoutNotAvailable
	}
	if reserved.ChatID != nil && *reserved.ChatID == chatID {
		if err := s.openTransferChat(ctx, chatID, reserved.SellerID, buyerID); err != nil {
			// Sin chat no queda una reserva a medias: se libera y se puede volver a intentar.
			if _, releaseErr := s.transferRepo.ReleaseReservation(ctx, transferID, buyerID); releaseErr != nil {
				log.Printf("transfers: releasing reservation %s after chat failure: %v", transferID, releaseErr)
			}
			return nil, err
		}
	}
	if s.notifications != nil {
		_ = s.notifications.Publish(ctx, domain.NotificationInput{UserID: reserved.SellerID, Type: "transfer.reserved", Category: domain.NotificationAccount,
			Title: "Reservaron tu entrada", Body: "Alguien reservó tu entrada y está por pagarla.",
			Data:      map[string]string{"transfer_id": transferID},
			DedupeKey: "transfer.reserved:" + transferID + ":" + buyerID + ":" + strconv.FormatInt(until.Unix(), 10)})
	}
	return reserved, nil
}

func (s *transferService) openTransferChat(ctx context.Context, chatID, sellerID, buyerID string) error {
	now := time.Now()
	if err := s.chatRepo.CreateChat(ctx, &domain.Chat{ID: chatID, Type: domain.ChatTypeTransfer, CreatedAt: now, UpdatedAt: now}); err != nil {
		return fmt.Errorf("creating transfer chat: %w", err)
	}
	for _, userID := range []string{sellerID, buyerID} {
		if err := s.chatRepo.AddParticipant(ctx, &domain.ChatParticipant{ChatID: chatID, UserID: userID, JoinedAt: now}); err != nil {
			return fmt.Errorf("adding participant to transfer chat: %w", err)
		}
	}
	return nil
}

// releaseForSeller libera la reserva porque el vendedor no puede cobrar y le avisa que vuelva a conectar la cuenta.
func (s *transferService) releaseForSeller(ctx context.Context, transfer *domain.Transfer, buyerID string) error {
	if _, err := s.transferRepo.ReleaseReservation(ctx, transfer.ID, buyerID); err != nil {
		log.Printf("transfers: releasing reservation %s: %v", transfer.ID, err)
	}
	if s.notifications != nil {
		_ = s.notifications.Publish(ctx, domain.NotificationInput{UserID: transfer.SellerID, Type: "transfer.payment_account", Category: domain.NotificationAccount,
			Title: "Volvé a conectar Mercado Pago", Body: "Alguien quiso comprar tu entrada, pero tu cuenta de Mercado Pago no puede cobrar. Conectala de nuevo para vender.",
			Data:      map[string]string{"transfer_id": transfer.ID},
			DedupeKey: "transfer.payment_account:" + transfer.ID + ":" + time.Now().UTC().Format("2006-01-02")})
	}
	return domain.CheckoutSellerUnavailableError()
}

// StartCheckout crea el cobro con el token del vendedor (POST /v1/transfers/{id}/pay). El comprador paga el precio
// más el cargo de servicio; la plata va a la cuenta del vendedor y root se lleva marketplace_fee. El checkout vence
// con la reserva y tocar "Pagar" dos veces en la misma reserva devuelve el mismo (X-Idempotency-Key).
func (s *transferService) StartCheckout(ctx context.Context, transferID, buyerID string) (*domain.TransferCheckoutResult, error) {
	if !s.checkout.ready() {
		return nil, domain.CheckoutPaymentsUnavailableError()
	}
	transfer, err := s.loadTransfer(ctx, transferID)
	if err != nil {
		return nil, err
	}
	if err := domain.CheckPay(transfer, buyerID, s.checkout.Now()); err != nil {
		return nil, err
	}

	token, _, err := s.checkout.Sellers.SellerAccessToken(ctx, transfer.SellerID)
	if errors.Is(err, domain.ErrPaymentAccountReconnect) {
		return nil, s.releaseForSeller(ctx, transfer, buyerID)
	}
	if err != nil {
		log.Printf("transfers: seller token for %s: %v", transferID, err)
		return nil, domain.CheckoutPaymentsUnavailableError()
	}

	split := domain.SplitTransferCheckout(transfer.PriceAgreed, *transfer.ServiceFee, s.checkout.Rules.ProviderFeePercent)
	input := ports.CheckoutInput{
		ExternalReference: transfer.ID,
		Title:             s.checkoutTitle(ctx, transfer, buyerID),
		Description:       "Entrada transferida por su dueño en root, con el cargo de servicio incluido",
		UnitPrice:         split.Total,
		Currency:          *transfer.Currency,
		MarketplaceFee:    split.MarketplaceFee,
		NotificationURL:   s.checkout.PublicAPIURL + "/v1/webhooks/mercadopago",
		ExpiresAt:         *transfer.ReservedUntil,
		ExcludeCash:       !s.checkout.Rules.AllowCash,
		IdempotencyKey:    domain.TransferCheckoutIdempotencyKey(transfer),
		// Con esto el webhook sabe de qué reserva es el pago (si llega tarde, se devuelve).
		Metadata: map[string]string{domain.PaymentMetadataBuyerID: buyerID},
	}
	if base := s.checkout.FrontendURL; base != "" {
		back := base + "/transfers/" + transfer.ID + "?status="
		input.SuccessURL, input.FailureURL, input.PendingURL = back+"success", back+"failure", back+"pending"
	}

	checkout, err := s.checkout.Provider.CreateCheckout(ctx, token, input)
	switch {
	case errors.Is(err, ports.ErrPaymentProviderUnauthorized):
		// Mercado Pago no acepta el token: el vendedor le quitó el permiso a root desde su cuenta.
		if reportErr := s.checkout.Sellers.ReportRejectedToken(ctx, transfer.SellerID); reportErr != nil {
			log.Printf("transfers: marking payment account of %s for reconnect: %v", transfer.SellerID, reportErr)
		}
		return nil, s.releaseForSeller(ctx, transfer, buyerID)
	case errors.Is(err, ports.ErrPaymentProviderUnavailable):
		log.Printf("transfers: checkout for %s: %v", transferID, err)
		return nil, domain.CheckoutPaymentsUnavailableError()
	case err != nil:
		return nil, fmt.Errorf("creating checkout for transfer %s: %w", transferID, err)
	}

	// Es solo la estimación: la comisión real se guarda con el pago (B7).
	if err := s.transferRepo.SetMarketplaceFee(ctx, transfer.ID, split.MarketplaceFee); err != nil {
		log.Printf("transfers: saving marketplace fee of %s: %v", transferID, err)
	}
	return &domain.TransferCheckoutResult{
		InitPoint: checkout.InitPoint,
		ExpiresAt: *transfer.ReservedUntil,
		Total:     split.Total,
		Currency:  *transfer.Currency,
	}, nil
}

// checkoutTitle es lo que ve el comprador en Mercado Pago: la tanda y el evento, sin datos del vendedor.
func (s *transferService) checkoutTitle(ctx context.Context, transfer *domain.Transfer, viewerID string) string {
	title := "Entrada"
	if transfer.TicketTierName != nil && strings.TrimSpace(*transfer.TicketTierName) != "" {
		title += " " + strings.TrimSpace(*transfer.TicketTierName)
	}
	if event, err := s.transferEvent(ctx, transfer.EventID, viewerID); err == nil && event != nil && strings.TrimSpace(event.Title) != "" {
		title += " · " + strings.TrimSpace(event.Title)
	}
	if runes := []rune(title); len(runes) > 250 {
		title = string(runes[:250])
	}
	return title
}
