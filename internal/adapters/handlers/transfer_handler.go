package handlers

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"root-backend-service/internal/services/s3"
	"root-backend-service/internal/services/transferproof"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type TransferHandler struct {
	transferService ports.TransferService
	storage         s3.S3Service
	proofs          TransferProofChecker
}

// TransferProofChecker decide si el comprobante subido es el original de la ticketera (transferproof.Checker lo
// cumple). Devuelve el formato ("pdf", "eml" o, para una ticketera que solo da captura, "jpg"/"png"/"webp") y el
// Content-Type, o un *domain.TransferPublishError. ticketera es el slug que manda el vendedor (puede venir vacío).
type TransferProofChecker interface {
	Check(ctx context.Context, data []byte, ticketera string) (format, contentType string, err error)
}

// NewTransferHandler arma el handler. El comprobante se revisa con transferproof y la configuración del entorno hasta
// que WithProofChecker diga otra cosa: nunca se guarda un comprobante sin revisar.
func NewTransferHandler(transferService ports.TransferService) *TransferHandler {
	return &TransferHandler{
		transferService: transferService,
		proofs:          transferproof.NewChecker(transferproof.ConfigFromEnv()),
	}
}

// WithProofChecker define cómo se revisa el comprobante al subirlo (nil deja el de por defecto).
func (h *TransferHandler) WithProofChecker(checker TransferProofChecker) *TransferHandler {
	if checker != nil {
		h.proofs = checker
	}
	return h
}

// WithStorage habilita la subida de comprobantes (POST /v1/transfers/proofs).
func (h *TransferHandler) WithStorage(storage s3.S3Service) *TransferHandler {
	h.storage = storage
	return h
}

// CreateTransfer publica una entrada (POST /v1/transfers). El cuerpo es domain.PublishTransferInput; el vendedor sale
// de la sesión. Los rechazos van como {"status","message","code"} con el código de domain/transfer_publish.go.
func (h *TransferHandler) CreateTransfer(w http.ResponseWriter, r *http.Request) {
	sellerID, ok := apiUser(w, r)
	if !ok {
		return
	}
	var req domain.PublishTransferInput
	if !decodeAPIBody(w, r, &req, false) {
		return
	}
	transfer, err := h.transferService.PublishTransfer(r.Context(), sellerID, req)
	if err != nil {
		writePublishTransferError(w, err)
		return
	}
	respondWithJSON(w, http.StatusCreated, transfer)
}

// writePublishTransferError: los rechazos de las reglas con su código; el resto como antes.
func writePublishTransferError(w http.ResponseWriter, err error) {
	var publishErr *domain.TransferPublishError
	if !errors.As(err, &publishErr) {
		if errors.Is(err, domain.ErrPaymentsNotConfigured) {
			log.Printf("transfers: %v", err)
			respondWithAPIError(w, http.StatusServiceUnavailable, "payments_unavailable", "Las ventas todavía no están disponibles")
			return
		}
		log.Printf("transfers publish: %v", err)
		respondWithAPIError(w, http.StatusInternalServerError, "internal_error", "No se pudo publicar la entrada")
		return
	}
	status := http.StatusUnprocessableEntity
	switch publishErr.Code {
	case domain.PublishErrInvalidRequest, domain.PublishErrProofRequired:
		status = http.StatusBadRequest
	case domain.PublishErrPaymentAccount, domain.PublishErrPaymentReconnect, domain.PublishErrPaymentCountry:
		status = http.StatusConflict
	case domain.PublishErrEventNotFound:
		status = http.StatusNotFound
	case domain.PublishErrLimitReached:
		status = http.StatusTooManyRequests
	case domain.PublishErrProofCheckUnavailable:
		status = http.StatusServiceUnavailable
	}
	respondWithAPIError(w, status, publishErr.Code, publishErr.Message)
}

// maxTransferProofBytes: tope de los archivos de una transferencia (comprobante, entrada, pruebas de disputa).
const maxTransferProofBytes = domain.MaxTransferProofBytes

// UploadProof guarda el comprobante de compra en la carpeta privada del vendedor y devuelve su clave
// (POST /v1/transfers/proofs, multipart con "file" y "ticketera" opcional, el slug). Solo el original de la
// ticketera: el PDF tal cual llegó o el mail de la compra (.eml, con firma DKIM). Fotos, capturas y PDF editados se
// rechazan con proof_not_original (422), salvo una captura (JPG/PNG/WebP) de una ticketera que no da comprobante
// (Entraste, domain.DefaultTransferScreenshotTicketeras), que se acepta sin verificar. La clave se manda después en
// proof_file_key al publicar.
func (h *TransferHandler) UploadProof(w http.ResponseWriter, r *http.Request) {
	sellerID, ok := apiUser(w, r)
	if !ok {
		return
	}
	if h.storage == nil {
		respondWithAPIError(w, http.StatusServiceUnavailable, "unavailable", "No se pueden subir archivos ahora")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxTransferProofBytes+(1<<20))
	if err := r.ParseMultipartForm(maxTransferProofBytes); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondWithAPIError(w, http.StatusRequestEntityTooLarge, "file_too_large", "El archivo pesa más de 10 MB")
			return
		}
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Adjuntá el comprobante")
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Adjuntá el comprobante")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxTransferProofBytes+1))
	if err != nil {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Adjuntá el comprobante")
		return
	}
	if len(data) == 0 {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "Adjuntá el comprobante")
		return
	}
	if len(data) > maxTransferProofBytes {
		respondWithAPIError(w, http.StatusRequestEntityTooLarge, "file_too_large", "El archivo pesa más de 10 MB")
		return
	}
	ticketera := strings.ToLower(strings.TrimSpace(r.FormValue("ticketera")))
	ext, contentType, err := h.proofs.Check(r.Context(), data, ticketera)
	if err != nil {
		writePublishTransferError(w, err)
		return
	}
	key := domain.TransferProofPrefix(sellerID) + uuid.New().String() + "." + ext
	if _, err := h.storage.UploadToS3(r.Context(), bytes.NewReader(data), key, contentType); err != nil {
		log.Printf("transfers proof upload: %v", err)
		respondWithAPIError(w, http.StatusInternalServerError, "internal_error", "No se pudo subir el comprobante")
		return
	}
	respondWithJSON(w, http.StatusCreated, map[string]string{"proof_file_key": key})
}

// readProofUpload acepta las mismas imágenes que el resto de las subidas o un PDF (el tipo se decide por el
// contenido, no por lo que dice el cliente). Lo usan la entrega de la entrada y las pruebas de una disputa; el
// comprobante de compra va por TransferProofChecker.
func readProofUpload(file io.Reader) ([]byte, string, string, error) {
	data, err := io.ReadAll(io.LimitReader(file, maxTransferProofBytes+1))
	if err != nil {
		return nil, "", "", err
	}
	if len(data) == 0 {
		return nil, "", "", errImageEmpty
	}
	if len(data) > maxTransferProofBytes {
		return nil, "", "", errImageTooLarge
	}
	contentType := http.DetectContentType(data)
	if contentType == "application/pdf" {
		return data, contentType, "pdf", nil
	}
	ext, ok := imageExtensions[contentType]
	if !ok {
		return nil, "", "", errImageUnsupported
	}
	return data, contentType, ext, nil
}

func (h *TransferHandler) GetTransfers(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	var statusPtr *string
	if status != "" {
		statusPtr = &status
	}

	currentUserID, _ := r.Context().Value(UserIDKey).(string)
	transfers, err := h.transferService.GetTransfers(r.Context(), statusPtr, currentUserID)
	if err != nil {
		respondTransferError(w, err)
		return
	}
	respondWithJSON(w, http.StatusOK, transfers)
}

// ReserveTransfer reserva la entrada para quien compra (POST /v1/transfers/{id}/reserve; start-deal queda como alias
// hasta que la web use reserve). Devuelve la transferencia con reserved_until y chat_id.
func (h *TransferHandler) ReserveTransfer(w http.ResponseWriter, r *http.Request) {
	buyerID, ok := apiUser(w, r)
	if !ok {
		return
	}
	transfer, err := h.transferService.ReserveTransfer(r.Context(), chi.URLParam(r, "id"), buyerID)
	if err != nil {
		writeCheckoutTransferError(w, err, "No se pudo reservar la entrada")
		return
	}
	respondWithJSON(w, http.StatusOK, transfer)
}

// writeCheckoutTransferError: los rechazos de reservar y pagar van con su código (domain/transfer_checkout.go).
func writeCheckoutTransferError(w http.ResponseWriter, err error, fallback string) {
	var checkoutErr *domain.TransferCheckoutError
	if !errors.As(err, &checkoutErr) {
		log.Printf("transfers checkout: %v", err)
		respondWithAPIError(w, http.StatusInternalServerError, "internal_error", fallback)
		return
	}
	status := http.StatusConflict
	switch checkoutErr.Code {
	case domain.CheckoutErrNotFound:
		status = http.StatusNotFound
	case domain.CheckoutErrOwnTransfer:
		status = http.StatusBadRequest
	case domain.CheckoutErrNotBuyer:
		status = http.StatusForbidden
	case domain.CheckoutErrEventStarted:
		status = http.StatusUnprocessableEntity
	case domain.CheckoutErrPaymentsUnavailable:
		status = http.StatusServiceUnavailable
	}
	respondWithAPIError(w, status, checkoutErr.Code, checkoutErr.Message)
}

func (h *TransferHandler) GetTransfer(w http.ResponseWriter, r *http.Request) {
	transferID := chi.URLParam(r, "id")
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	transfer, err := h.transferService.GetTransfer(r.Context(), transferID, currentUserID)
	if err != nil {
		respondTransferLookupError(w, err)
		return
	}

	respondWithJSON(w, http.StatusOK, transfer)
}

type UpdateTransferStatusRequest struct {
	Status    domain.TransferStatus `json:"status"`
	TicketURL *string               `json:"ticket_file_url,omitempty"`
}

func (h *TransferHandler) UpdateStatus(w http.ResponseWriter, r *http.Request) {
	transferID := chi.URLParam(r, "id")
	currentUserID, ok := authenticatedUser(w, r)
	if !ok {
		return
	}

	var req UpdateTransferStatusRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		respondWithError(w, http.StatusBadRequest, "Invalid request payload")
		return
	}

	err := h.transferService.UpdateTransferStatus(r.Context(), transferID, currentUserID, req.Status, req.TicketURL)
	if err != nil {
		respondTransferError(w, err)
		return
	}

	respondWithJSON(w, http.StatusOK, map[string]string{"status": "success"})
}

// DeliverTicket: el vendedor entrega la entrada paga (POST /v1/transfers/{id}/deliver). Multipart con "file" (PDF o
// imagen, hasta 10 MB) para la entrega por archivo; sin cuerpo (o sin archivo) si la transfirió en la ticketera.
// Devuelve la transferencia en TICKET_SENT.
func (h *TransferHandler) DeliverTicket(w http.ResponseWriter, r *http.Request) {
	sellerID, ok := apiUser(w, r)
	if !ok {
		return
	}
	var ticket *domain.TicketUpload
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, maxTransferProofBytes+(1<<20))
		if err := r.ParseMultipartForm(maxTransferProofBytes); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				respondWithAPIError(w, http.StatusRequestEntityTooLarge, "file_too_large", "El archivo pesa más de 10 MB")
				return
			}
			respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "No se pudo leer la entrada")
			return
		}
		if file, _, err := r.FormFile("file"); err == nil {
			defer file.Close()
			data, contentType, ext, err := readProofUpload(file)
			if err != nil {
				status, msg := imageUploadErrorStatus(err)
				if errors.Is(err, errImageUnsupported) {
					msg = "Formato no soportado: subí la entrada en PDF o como imagen (JPG, PNG o WebP)"
				}
				respondWithAPIError(w, status, "invalid_file", msg)
				return
			}
			ticket = &domain.TicketUpload{Data: data, ContentType: contentType, Ext: ext}
		}
	}
	transfer, err := h.transferService.DeliverTicket(r.Context(), chi.URLParam(r, "id"), sellerID, ticket)
	if err != nil {
		respondDeliveryError(w, err)
		return
	}
	respondWithJSON(w, http.StatusOK, transfer)
}

// ConfirmReceived: el comprador confirma que recibió la entrada (POST /v1/transfers/{id}/confirm) → COMPLETED.
func (h *TransferHandler) ConfirmReceived(w http.ResponseWriter, r *http.Request) {
	buyerID, ok := apiUser(w, r)
	if !ok {
		return
	}
	transfer, err := h.transferService.ConfirmReceived(r.Context(), chi.URLParam(r, "id"), buyerID)
	if err != nil {
		respondDeliveryError(w, err)
		return
	}
	respondWithJSON(w, http.StatusOK, transfer)
}

// respondDeliveryError: no se distingue "no existe" de "no es tuya".
func respondDeliveryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrTransferNotFound) || errors.Is(err, domain.ErrTransferForbidden):
		respondWithAPIError(w, http.StatusNotFound, "transfer_not_found", "No encontramos esa transferencia")
	case errors.Is(err, domain.ErrTransferInvalidTransition):
		respondWithAPIError(w, http.StatusConflict, "invalid_status", "La transferencia ya no está en ese paso")
	default:
		respondTransferError(w, err)
	}
}

// PayTransfer crea el cobro de la reserva con el token del vendedor (POST /v1/transfers/{id}/pay). Devuelve
// {init_point, expires_at, total, currency}; init_point se abre fuera de la WebView.
func (h *TransferHandler) PayTransfer(w http.ResponseWriter, r *http.Request) {
	buyerID, ok := apiUser(w, r)
	if !ok {
		return
	}
	checkout, err := h.transferService.StartCheckout(r.Context(), chi.URLParam(r, "id"), buyerID)
	if err != nil {
		writeCheckoutTransferError(w, err, "No se pudo iniciar el pago")
		return
	}
	respondWithJSON(w, http.StatusOK, checkout)
}

// mercadoPagoPaymentID: los ids de pago de MercadoPago son numéricos. Cualquier otra cosa se rechaza
// antes de armar la URL de consulta.
var mercadoPagoPaymentID = regexp.MustCompile(`^[0-9]{1,30}$`)

// maxWebhookBody: las notificaciones de Mercado Pago son un JSON chico.
const maxWebhookBody = 64 << 10

// mercadoPagoNotificationBody es el cuerpo de una notificación (webhooks v2). user_id es la cuenta de Mercado Pago a
// la que corresponde el pago: la del vendedor. Mercado Pago lo manda como número.
type mercadoPagoNotificationBody struct {
	Action string          `json:"action"`
	Type   string          `json:"type"`
	UserID json.RawMessage `json:"user_id"`
}

func (b mercadoPagoNotificationBody) userID() string {
	raw := strings.Trim(strings.TrimSpace(string(b.UserID)), `"`)
	if !mercadoPagoPaymentID.MatchString(raw) {
		return ""
	}
	return raw
}

// MercadoPagoWebhook (POST /v1/webhooks/mercadopago): valida la firma, guarda la notificación y responde 200 enseguida.
// El pago se consulta y se aplica aparte (ver services/transfer_webhook.go); el cuerpo del webhook nunca decide nada.
func (h *TransferHandler) MercadoPagoWebhook(w http.ResponseWriter, r *http.Request) {
	topic := r.URL.Query().Get("type")
	id := r.URL.Query().Get("data.id")
	if topic == "" || id == "" {
		// Formato viejo (IPN): ?topic=payment&id=123
		topic = r.URL.Query().Get("topic")
		id = r.URL.Query().Get("id")
	}

	if topic == "" || id == "" {
		w.WriteHeader(http.StatusOK)
		return
	}
	if !mercadoPagoPaymentID.MatchString(id) {
		respondWithError(w, http.StatusBadRequest, "id inválido")
		return
	}
	// Solo se aceptan notificaciones firmadas por MercadoPago. Sin MERCADOPAGO_WEBHOOK_SECRET no se acepta ninguna
	// (antes se aceptaban todas); por eso PayTransfer tampoco crea pagos sin el secreto.
	secret := strings.TrimSpace(os.Getenv("MERCADOPAGO_WEBHOOK_SECRET"))
	if secret == "" {
		log.Printf("MercadoPago webhook %s %s rechazado: falta MERCADOPAGO_WEBHOOK_SECRET", topic, id)
		respondWithError(w, http.StatusUnauthorized, "firma inválida")
		return
	}
	if !validMercadoPagoSignature(r.Header.Get("x-signature"), r.Header.Get("x-request-id"), id, secret) {
		respondWithError(w, http.StatusUnauthorized, "firma inválida")
		return
	}

	var body mercadoPagoNotificationBody
	if raw, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBody)); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &body) // sin cuerpo (IPN) queda sin user_id y se anota como no procesable
	}
	notification := domain.PaymentNotification{
		Provider:       domain.PaymentProviderMercadoPago,
		Topic:          topic,
		ResourceID:     id,
		Action:         body.Action,
		ProviderUserID: body.userID(),
		RequestID:      r.Header.Get("x-request-id"),
	}
	if err := h.transferService.ReceivePaymentNotification(r.Context(), notification); err != nil {
		// No se pudo guardar: 500 para que Mercado Pago la reintente. El detalle queda en el log.
		log.Printf("MercadoPago webhook %s %s failed: %v", topic, id, err)
		respondWithError(w, http.StatusInternalServerError, "No se pudo procesar la notificación")
		return
	}

	w.WriteHeader(http.StatusOK)
}

func validMercadoPagoSignature(signature, requestID, dataID, secret string) bool {
	var ts, v1 string
	for _, part := range strings.Split(signature, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "ts":
			ts = strings.TrimSpace(value)
		case "v1":
			v1 = strings.TrimSpace(value)
		}
	}
	if ts == "" || v1 == "" {
		return false
	}
	manifest := "id:" + strings.ToLower(dataID) + ";"
	if requestID != "" {
		manifest += "request-id:" + requestID + ";"
	}
	manifest += "ts:" + ts + ";"
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(manifest))
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(expected), []byte(strings.ToLower(v1)))
}
