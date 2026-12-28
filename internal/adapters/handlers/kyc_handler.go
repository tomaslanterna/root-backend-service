package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	kycservice "root-backend-service/internal/services/kyc"
	s3service "root-backend-service/internal/services/s3"

	"github.com/go-chi/chi/v5"
)

type KycHandler struct {
	s3Service     s3service.S3Service
	kycProvider   kycservice.KycProviderService
	repo          ports.KycRepository
	userRepo      ports.UserRepository
	notifications ports.NotificationPublisher
	// analyzeTimeout limita el análisis (descarga de S3 + Gemini). Tiene que ser menor que HTTP_WRITE_TIMEOUT (30 s).
	analyzeTimeout time.Duration
}

// kycAnalyzeTimeout: Gemini con dos fotos suele tardar entre 5 y 15 s. Con 25 s queda margen para guardar el
// resultado y responder antes del WriteTimeout del servidor (30 s). /submit no lleva el deadline general de 15 s.
const kycAnalyzeTimeout = 25 * time.Second

// kycRetryMessage se muestra cuando el análisis falló por algo pasajero (cuota de Gemini, red, timeout): la sesión
// no se rechaza y se puede volver a enviar.
const kycRetryMessage = "No pudimos verificar tu identidad en este momento. Intentá de nuevo en unos minutos."

// kycMaxFailuresPerDay: cada intento son dos o tres fotos para Gemini, y sin tope se podía probar hasta que el puntaje
// alcanzara.
const kycMaxFailuresPerDay = 5

func NewKycHandler(s3Service s3service.S3Service, kycProvider kycservice.KycProviderService, repo ports.KycRepository, userRepo ports.UserRepository, publishers ...ports.NotificationPublisher) *KycHandler {
	handler := &KycHandler{
		s3Service:   s3Service,
		kycProvider: kycProvider,
		repo:        repo,
		userRepo:    userRepo,

		analyzeTimeout: kycAnalyzeTimeout,
	}
	if len(publishers) > 0 {
		handler.notifications = publishers[0]
	}
	return handler
}

// kycUserID devuelve el usuario autenticado (lo pone AuthMiddleware). Responde 401 si no hay.
func kycUserID(w http.ResponseWriter, r *http.Request) (string, bool) {
	userID, _ := r.Context().Value(UserIDKey).(string)
	if userID == "" {
		respondWithJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return "", false
	}
	return userID, true
}

// ownedSession carga la sesión KYC de la URL solo si pertenece al usuario autenticado. Una sesión ajena
// responde 404 igual que una inexistente, para no revelar qué IDs existen.
func (h *KycHandler) ownedSession(w http.ResponseWriter, r *http.Request) (*domain.KycSession, bool) {
	userID, ok := kycUserID(w, r)
	if !ok {
		return nil, false
	}
	sessionID := chi.URLParam(r, "id")
	if sessionID == "" {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "session id is required"})
		return nil, false
	}
	session, err := h.repo.GetSessionByID(r.Context(), sessionID)
	if err != nil || session == nil || session.UserID != userID {
		respondWithJSON(w, http.StatusNotFound, map[string]string{"error": "Session not found"})
		return nil, false
	}
	return session, true
}

// CreateSession initializes a new KYC session for the authenticated user. Any userId in the body is ignored.
func (h *KycHandler) CreateSession(w http.ResponseWriter, r *http.Request) {
	userID, ok := kycUserID(w, r)
	if !ok {
		return
	}

	sessionID := fmt.Sprintf("kyc_sess_%d", time.Now().UnixNano())

	// 1. Check if user already has an active or approved session
	lastSession, err := h.repo.GetLastSessionByUserID(r.Context(), userID)
	if err == nil && lastSession != nil {
		// If approved, don't allow new sessions
		if lastSession.Status == "APPROVED" {
			respondWithJSON(w, http.StatusConflict, map[string]string{"error": "User already has an approved KYC session"})
			return
		}

		// If in progress, return the existing one (or you could return an error)
		if kycSessionInProgress(lastSession) {
			resp := map[string]interface{}{
				"sessionId": lastSession.ID,
				"status":    lastSession.Status,
				"message":   "Returned existing active session",
				"expiresAt": lastSession.CreatedAt.Add(24 * time.Hour).Format(time.RFC3339),
			}
			respondWithJSON(w, http.StatusOK, resp)
			return
		}
	}

	failures, err := h.repo.CountFailedSessions(r.Context(), userID, time.Now().Add(-24*time.Hour))
	if err != nil {
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to read previous sessions"})
		return
	}
	if failures >= kycMaxFailuresPerDay {
		message := "Hiciste varios intentos seguidos. Probá de nuevo mañana."
		respondWithJSON(w, http.StatusTooManyRequests, map[string]interface{}{"status": http.StatusTooManyRequests, "code": "kyc_attempts", "message": message, "error": message})
		return
	}

	session := &domain.KycSession{
		ID:              sessionID,
		UserID:          userID,
		Status:          "CREATED",
		DocumentType:    "ID_CARD",
		DocumentCountry: "URY",
	}

	errSession := h.repo.CreateSession(r.Context(), session)
	if errSession != nil {
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to create session in DB"})
		return
	}

	resp := map[string]interface{}{
		"sessionId": sessionID,
		"status":    "CREATED",
		"expiresAt": time.Now().Add(24 * time.Hour).Format(time.RFC3339),
	}
	respondWithJSON(w, http.StatusCreated, resp)
}

// maxKycImageBytes: las fotos del flujo KYC llegan como JPEG desde el canvas. Se guardan solo si el
// contenido es realmente una imagen, con una key fija (sin el nombre que manda el cliente).
const maxKycImageBytes = 10 << 20

// parseKycMultipart limita el body (`files` fotos de hasta maxKycImageBytes, más 1 MB para el resto del formulario) y
// lo parsea. Un body más grande responde 413; otro error de formato, 400 como antes.
func parseKycMultipart(w http.ResponseWriter, r *http.Request, files int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, files*maxKycImageBytes+(1<<20))
	if err := r.ParseMultipartForm(maxKycImageBytes); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondWithJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "Max file size is 10MB"})
			return false
		}
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Max file size is 10MB"})
		return false
	}
	return true
}

// UploadDocument handles the upload of the ID card images
func (h *KycHandler) UploadDocument(w http.ResponseWriter, r *http.Request) {
	session, ok := h.ownedSession(w, r)
	if !ok {
		return
	}
	if !kycSessionEditable(session.Status) {
		respondWithJSON(w, http.StatusConflict, map[string]string{"error": "Esta verificación ya se envió"})
		return
	}
	sessionID := session.ID

	// Frente y dorso en el mismo pedido.
	if !parseKycMultipart(w, r, 2) {
		return
	}

	file, _, err := r.FormFile("frontImage")
	if err == nil {
		defer file.Close()
		data, contentType, ext, readErr := readImageUpload(file, maxKycImageBytes, false)
		if readErr != nil {
			status, msg := imageUploadErrorStatus(readErr)
			respondWithJSON(w, status, map[string]string{"error": msg})
			return
		}
		key := fmt.Sprintf("kyc/%s/doc_front.%s", sessionID, ext)
		_, s3Err := h.s3Service.UploadToS3(r.Context(), bytes.NewReader(data), key, contentType)
		if s3Err != nil {
			respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to upload front document to S3"})
			return
		}
		session.DocFrontURL = key
	}

	backFile, _, errBack := r.FormFile("backImage")
	if errBack == nil {
		defer backFile.Close()
		data, contentType, ext, readErr := readImageUpload(backFile, maxKycImageBytes, false)
		if readErr != nil {
			status, msg := imageUploadErrorStatus(readErr)
			respondWithJSON(w, status, map[string]string{"error": msg})
			return
		}
		key := fmt.Sprintf("kyc/%s/doc_back.%s", sessionID, ext)
		_, s3Err := h.s3Service.UploadToS3(r.Context(), bytes.NewReader(data), key, contentType)
		if s3Err != nil {
			respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to upload back document to S3"})
			return
		}
		session.DocBackURL = key
	}

	if err != nil && errBack != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "Debes adjuntar al menos frontImage o backImage"})
		return
	}

	session.Status = "DOCUMENT_UPLOADED"
	if errUpdate := h.repo.UpdateSession(r.Context(), session, kycEditableStatuses...); errUpdate != nil {
		if errors.Is(errUpdate, domain.ErrKycSessionChanged) {
			respondWithJSON(w, http.StatusConflict, map[string]string{"error": "Esta verificación ya se envió"})
			return
		}
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update session in DB"})
		return
	}

	resp := map[string]interface{}{
		"message": "Document uploaded and saved successfully",
		"status":  session.Status,
	}
	respondWithJSON(w, http.StatusOK, resp)
}

// UploadFace handles the upload of the selfie/liveness video
func (h *KycHandler) UploadFace(w http.ResponseWriter, r *http.Request) {
	session, ok := h.ownedSession(w, r)
	if !ok {
		return
	}
	if !kycSessionEditable(session.Status) {
		respondWithJSON(w, http.StatusConflict, map[string]string{"error": "Esta verificación ya se envió"})
		return
	}
	sessionID := session.ID

	if !parseKycMultipart(w, r, 1) {
		return
	}

	file, _, err := r.FormFile("faceMedia")
	if err != nil {
		respondWithJSON(w, http.StatusBadRequest, map[string]string{"error": "faceMedia file is required"})
		return
	}
	defer file.Close()
	data, contentType, ext, readErr := readImageUpload(file, maxKycImageBytes, false)
	if readErr != nil {
		status, msg := imageUploadErrorStatus(readErr)
		respondWithJSON(w, status, map[string]string{"error": msg})
		return
	}

	key := fmt.Sprintf("kyc/%s/face.%s", sessionID, ext)
	_, s3Err := h.s3Service.UploadToS3(r.Context(), bytes.NewReader(data), key, contentType)
	if s3Err != nil {
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to upload face media to S3"})
		return
	}

	session.FaceURL = key
	session.Status = "FACE_UPLOADED"
	if errUpdate := h.repo.UpdateSession(r.Context(), session, kycEditableStatuses...); errUpdate != nil {
		if errors.Is(errUpdate, domain.ErrKycSessionChanged) {
			respondWithJSON(w, http.StatusConflict, map[string]string{"error": "Esta verificación ya se envió"})
			return
		}
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update session in DB"})
		return
	}

	resp := map[string]interface{}{
		"message": "Face media uploaded successfully",
		"status":  session.Status,
	}
	respondWithJSON(w, http.StatusOK, resp)
}

// kycEditableStatuses: la sesión todavía no se envió.
var kycEditableStatuses = []string{"CREATED", "DOCUMENT_UPLOADED", "FACE_UPLOADED"}

// kycSessionEditable: solo una sesión que todavía no se envió acepta fotos nuevas o un envío.
func kycSessionEditable(status string) bool { return slices.Contains(kycEditableStatuses, status) }

// kycAbandonedAfter: un análisis tarda 25 s como mucho. Una sesión que sigue en PROCESSING mucho después quedó a medias
// (el servidor se reinició), y sin esto la persona no se podía verificar nunca más.
const kycAbandonedAfter = 10 * time.Minute

func kycSessionInProgress(session *domain.KycSession) bool {
	if session.Status == "PROCESSING" {
		return time.Since(session.UpdatedAt) < kycAbandonedAfter
	}
	return kycSessionEditable(session.Status)
}

func (h *KycHandler) registeredIdentity(ctx context.Context, userID string) (domain.KycIdentity, error) {
	var identity domain.KycIdentity
	if h.userRepo == nil {
		return identity, nil
	}
	user, err := h.userRepo.GetUserByID(ctx, userID)
	if err != nil {
		return identity, err
	}
	if user == nil {
		return identity, errors.New("user not found")
	}
	identity.Name = user.Name
	if user.DocumentID != nil {
		identity.Document = *user.DocumentID
	}
	if user.Country != nil {
		identity.Country = *user.Country
	}
	return identity, nil
}

// reopenSession vuelve la sesión al estado de antes del envío (con las fotos ya subidas), aunque el pedido se haya
// cancelado, para que se pueda reenviar.
func (h *KycHandler) reopenSession(ctx context.Context, session *domain.KycSession, status string) error {
	session.Status = status
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return h.repo.UpdateSession(ctx, session, "PROCESSING")
}

// kycDigits deja solo los dígitos ("1.234.567-8" → "12345678").
func kycDigits(value string) string {
	var b strings.Builder
	for _, r := range value {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// kycSameDocument compara el documento registrado con el leído. Sin documento registrado no hay con qué comparar.
func kycSameDocument(expected, extracted string) bool {
	expected = kycDigits(expected)
	return expected == "" || expected == kycDigits(extracted)
}

// kycSameCountry compara el país registrado (ISO alfa-2) con el del documento. Sin país registrado no hay con qué comparar.
func kycSameCountry(expected, extracted string) bool {
	expected = strings.TrimSpace(expected)
	return expected == "" || strings.EqualFold(expected, strings.TrimSpace(extracted))
}

// SubmitSession triggers the evaluation
func (h *KycHandler) SubmitSession(w http.ResponseWriter, r *http.Request) {
	session, ok := h.ownedSession(w, r)
	if !ok {
		return
	}
	sessionID := session.ID

	// Antes se podía enviar cualquier sesión, en cualquier estado: sin fotos, ya aprobada o ya rechazada, cuantas
	// veces se quisiera (cada envío es una llamada a Gemini, y reintentar hasta que el puntaje pase de 90).
	if !kycSessionEditable(session.Status) || session.DocFrontURL == "" || session.FaceURL == "" {
		respondWithJSON(w, http.StatusConflict, map[string]string{"error": "La verificación no está lista para enviarse"})
		return
	}

	// Los datos registrados se leen antes de analizar: sin ellos no hay con qué comparar el documento.
	registered, err := h.registeredIdentity(r.Context(), session.UserID)
	if err != nil {
		log.Printf("kyc submit %s: reading registered data: %v", sessionID, err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to read user data"})
		return
	}

	// Pasa a PROCESSING solo si sigue sin enviarse: dos envíos a la vez hacen un solo análisis.
	previousStatus := session.Status
	session.Status = "PROCESSING"
	if err := h.repo.UpdateSession(r.Context(), session, kycEditableStatuses...); err != nil {
		if errors.Is(err, domain.ErrKycSessionChanged) {
			respondWithJSON(w, http.StatusConflict, map[string]string{"error": "Esta verificación ya se envió"})
			return
		}
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update session in DB"})
		return
	}

	analyzeCtx, cancelAnalyze := context.WithTimeout(r.Context(), h.analyzeTimeout)
	result, err := h.kycProvider.AnalyzeIdentity(analyzeCtx, sessionID, session.DocFrontURL, session.DocBackURL, session.FaceURL, registered.Name, registered.Document, registered.Country)
	cancelAnalyze()
	if err != nil && kycservice.IsTransientError(err) {
		// Cuota de Gemini, red o timeout: no es un rechazo. La sesión vuelve al estado anterior (con las fotos ya
		// subidas) para que la persona pueda reenviarla. Se guarda aunque el pedido se haya cancelado.
		errUpdate := h.reopenSession(r.Context(), session, previousStatus)
		log.Printf("kyc submit %s: análisis no disponible, la sesión vuelve a %s: %v", sessionID, previousStatus, err)
		if errUpdate != nil {
			log.Printf("kyc submit %s: restoring status: %v", sessionID, errUpdate)
			respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update session in DB"})
			return
		}
		w.Header().Set("Retry-After", "60")
		respondWithJSON(w, http.StatusServiceUnavailable, map[string]string{"error": kycRetryMessage})
		return
	}
	if err != nil {
		session.Status = "REJECTED"
		session.FailureReason = err.Error()
		if errUpdate := h.repo.UpdateSession(r.Context(), session, "PROCESSING"); errUpdate != nil {
			log.Printf("kyc submit %s: saving rejection: %v", sessionID, errUpdate)
		}
		// El motivo queda en la base y en el log; al cliente no le llega el error interno (S3, Gemini, JSON).
		log.Printf("kyc submit %s: %v", sessionID, err)
		respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Error analizando identidad"})
		return
	}

	// El puntaje lo decide el modelo, pero el número de documento y el país se comparan acá: no alcanza con que el
	// modelo "diga" que coinciden (lo puede inducir un texto en la foto o en los datos del perfil).
	document := domain.KycIdentity{
		Name:      result.ExtractedData.FullName,
		Document:  strings.TrimSpace(result.ExtractedData.DocumentNumber),
		Country:   strings.ToUpper(strings.TrimSpace(result.ExtractedData.Country)),
		BirthDate: strings.TrimSpace(result.ExtractedData.BirthDate),
	}
	approved := result.MatchScore >= 90 && !strings.EqualFold(strings.TrimSpace(result.Status), "REJECTED") &&
		kycDigits(document.Document) != "" && kycSameDocument(registered.Document, document.Document) &&
		kycSameCountry(registered.Country, document.Country)
	reason := ""
	if approved && !domain.ValidDob(document.BirthDate, time.Now()) {
		// La fecha del documento es la que queda en el perfil (de ahí sale la edad para los afters): sin ella no se aprueba.
		approved, reason = false, "No pudimos leer la fecha de nacimiento del documento. Sacá las fotos de nuevo, con buena luz y sin reflejos."
	}
	session.MatchScore = result.MatchScore
	extractedJSON, _ := json.Marshal(result.ExtractedData)
	session.ExtractedData = string(extractedJSON)

	if approved {
		session.Status = "APPROVED"
		err := h.repo.ApproveSession(r.Context(), session, registered, document)
		switch {
		case err == nil:
		case errors.Is(err, domain.ErrKycIdentityChanged):
			// El análisis tarda: si en el medio cambió el documento, el nombre o el país del perfil, lo revisado ya no es lo
			// que quedaría verificado.
			log.Printf("kyc submit %s: registered data changed during the analysis", sessionID)
			session.MatchScore, session.ExtractedData = 0, ""
			if err := h.reopenSession(r.Context(), session, previousStatus); err != nil {
				log.Printf("kyc submit %s: restoring status: %v", sessionID, err)
			}
			respondWithJSON(w, http.StatusConflict, map[string]string{"error": "Tus datos cambiaron mientras los revisábamos. Enviá la verificación de nuevo."})
			return
		case errors.Is(err, domain.ErrKycDocumentInUse):
			approved, reason = false, "Ese documento ya verificó otra cuenta de root. Si es tuyo, escribinos a soporte."
		default:
			log.Printf("kyc submit %s: approving: %v", sessionID, err)
			respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "No se pudo guardar la verificación"})
			return
		}
	}
	if !approved {
		session.Status, session.FailureReason = "FAILED", reason
		if err := h.repo.UpdateSession(r.Context(), session, "PROCESSING"); err != nil {
			respondWithJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to update session in DB"})
			return
		}
	}
	if h.notifications != nil {
		approved := session.Status == "APPROVED"
		title, body := "Verificación pendiente", "No pudimos verificar tu identidad. Revisá los datos e intentá nuevamente."
		if approved {
			title, body = "Identidad verificada", "Tu perfil ya cuenta con la verificación de identidad."
		}
		_ = h.notifications.Publish(r.Context(), domain.NotificationInput{UserID: session.UserID, Type: "kyc.status", Category: domain.NotificationAccount,
			Title: title, Body: body, Data: map[string]string{"status": session.Status}, DedupeKey: "kyc.status:" + session.ID + ":" + session.Status})
	}

	resp := map[string]interface{}{
		"message": "Verification completed",
		"status":  session.Status,
		"score":   session.MatchScore,
	}
	if reason != "" {
		resp["reason"] = reason
	}
	respondWithJSON(w, http.StatusAccepted, resp)
}

// GetStatus returns the current status of the KYC session
func (h *KycHandler) GetStatus(w http.ResponseWriter, r *http.Request) {
	session, ok := h.ownedSession(w, r)
	if !ok {
		return
	}

	var extractedData map[string]interface{}
	if session.ExtractedData != "" {
		json.Unmarshal([]byte(session.ExtractedData), &extractedData)
	}

	resp := map[string]interface{}{
		"sessionId":     session.ID,
		"status":        session.Status,
		"matchScore":    session.MatchScore,
		"extractedData": extractedData,
		"failureReason": session.FailureReason,
	}
	respondWithJSON(w, http.StatusOK, resp)
}
