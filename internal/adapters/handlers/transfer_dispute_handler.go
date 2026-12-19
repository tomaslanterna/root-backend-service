package handlers

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	coreServices "root-backend-service/internal/core/services"

	"github.com/go-chi/chi/v5"
)

// Disputas (B10). Comprador y vendedor mandan texto y hasta 5 archivos (multipart: el texto en "reason" o "reply" y
// los archivos en "files"); también se acepta JSON sin archivos.

// maxDisputeUploadBytes: el total de un pedido con evidencia (cada archivo sigue con el tope de 10 MB).
const maxDisputeUploadBytes = 30 << 20

// readDisputeForm lee el texto (campo `field`) y los archivos. Responde el error y devuelve ok=false si algo no sirve.
func readDisputeForm(w http.ResponseWriter, r *http.Request, field string) (string, []domain.TicketUpload, bool) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		var body map[string]string
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
			respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "No se pudo leer el pedido")
			return "", nil, false
		}
		return body[field], nil, true
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxDisputeUploadBytes)
	if err := r.ParseMultipartForm(maxTransferProofBytes); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondWithAPIError(w, http.StatusRequestEntityTooLarge, "file_too_large", "Los archivos pesan más de 30 MB en total")
			return "", nil, false
		}
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "No se pudo leer el pedido")
		return "", nil, false
	}
	defer r.MultipartForm.RemoveAll()
	headers := r.MultipartForm.File["files"]
	if len(headers) > domain.TransferDisputeMaxFiles {
		respondWithAPIError(w, http.StatusBadRequest, "too_many_files", "Podés adjuntar hasta 5 archivos")
		return "", nil, false
	}
	files := make([]domain.TicketUpload, 0, len(headers))
	for _, header := range headers {
		file, err := header.Open()
		if err != nil {
			respondWithAPIError(w, http.StatusBadRequest, "invalid_file", "No se pudo leer un archivo")
			return "", nil, false
		}
		data, contentType, ext, err := readProofUpload(file)
		file.Close()
		if err != nil {
			status, msg := imageUploadErrorStatus(err)
			if errors.Is(err, errImageUnsupported) {
				msg = "Formato no soportado: subí PDF o imágenes (JPG, PNG o WebP)"
			}
			respondWithAPIError(w, status, "invalid_file", msg)
			return "", nil, false
		}
		files = append(files, domain.TicketUpload{Data: data, ContentType: contentType, Ext: ext})
	}
	return r.FormValue(field), files, true
}

// OpenDispute: POST /v1/transfers/{id}/dispute (comprador).
func (h *TransferHandler) OpenDispute(w http.ResponseWriter, r *http.Request) {
	buyerID, ok := apiUser(w, r)
	if !ok {
		return
	}
	reason, files, ok := readDisputeForm(w, r, "reason")
	if !ok {
		return
	}
	dispute, err := h.transferService.OpenDispute(r.Context(), chi.URLParam(r, "id"), buyerID, reason, files)
	if err != nil {
		respondDisputeError(w, err)
		return
	}
	respondWithJSON(w, http.StatusCreated, dispute)
}

// ReplyDispute: POST /v1/transfers/{id}/dispute/reply (vendedor, una vez, en 48 h).
func (h *TransferHandler) ReplyDispute(w http.ResponseWriter, r *http.Request) {
	sellerID, ok := apiUser(w, r)
	if !ok {
		return
	}
	reply, files, ok := readDisputeForm(w, r, "reply")
	if !ok {
		return
	}
	dispute, err := h.transferService.ReplyDispute(r.Context(), chi.URLParam(r, "id"), sellerID, reply, files)
	if err != nil {
		respondDisputeError(w, err)
		return
	}
	respondWithJSON(w, http.StatusOK, dispute)
}

// GetDispute: GET /v1/transfers/{id}/dispute (comprador o vendedor).
func (h *TransferHandler) GetDispute(w http.ResponseWriter, r *http.Request) {
	viewerID, ok := apiUser(w, r)
	if !ok {
		return
	}
	dispute, err := h.transferService.GetDispute(r.Context(), chi.URLParam(r, "id"), viewerID)
	if err != nil {
		respondDisputeError(w, err)
		return
	}
	respondWithJSON(w, http.StatusOK, dispute)
}

// AdminListDisputes: GET /v1/admin/transfers/disputes?status=open|resolved (solo ADMIN).
func (h *TransferHandler) AdminListDisputes(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	if status != "" && status != "open" && status != "resolved" {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_status", "status es open o resolved")
		return
	}
	cases, err := h.transferService.ListDisputes(r.Context(), status != "resolved")
	if err != nil {
		respondDisputeError(w, err)
		return
	}
	respondWithJSON(w, http.StatusOK, map[string]interface{}{"disputes": cases})
}

// AdminResolveDispute: POST /v1/admin/transfers/{id}/resolve {resolution: refund|release, note} (solo ADMIN). Queda
// anotado quién decidió y por qué.
func (h *TransferHandler) AdminResolveDispute(w http.ResponseWriter, r *http.Request) {
	adminID, ok := apiUser(w, r)
	if !ok {
		return
	}
	var body struct {
		Resolution string `json:"resolution"`
		Note       string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil {
		respondWithAPIError(w, http.StatusBadRequest, "invalid_request", "No se pudo leer el pedido")
		return
	}
	dispute, err := h.transferService.ResolveDispute(r.Context(), chi.URLParam(r, "id"), adminID, body.Resolution, body.Note)
	if err != nil {
		respondDisputeError(w, err)
		return
	}
	respondWithJSON(w, http.StatusOK, dispute)
}

func respondDisputeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, coreServices.ErrDisputesUnavailable):
		respondWithAPIError(w, http.StatusServiceUnavailable, "unavailable", "Los reclamos todavía no están disponibles")
	case errors.Is(err, domain.ErrTransferNotFound) || errors.Is(err, domain.ErrTransferForbidden):
		respondWithAPIError(w, http.StatusNotFound, "transfer_not_found", "No encontramos esa transferencia")
	case errors.Is(err, domain.ErrDisputeNotFound):
		respondWithAPIError(w, http.StatusNotFound, "dispute_not_found", "Esa transferencia no tiene reclamos")
	case errors.Is(err, domain.ErrTransferInvalidTransition):
		respondWithAPIError(w, http.StatusConflict, "invalid_status", "La transferencia ya no está en ese paso")
	case errors.Is(err, domain.ErrDisputeWindowClosed):
		respondWithAPIError(w, http.StatusConflict, "dispute_window_closed", "Ya pasó el plazo para reclamar")
	case errors.Is(err, domain.ErrDisputeReplyClosed):
		respondWithAPIError(w, http.StatusConflict, "reply_window_closed", "Ya no se puede responder este reclamo")
	case errors.Is(err, domain.ErrDisputeAlreadyReplied):
		respondWithAPIError(w, http.StatusConflict, "already_replied", "Ya respondiste este reclamo")
	case errors.Is(err, domain.ErrDisputeAlreadyResolved):
		respondWithAPIError(w, http.StatusConflict, "already_resolved", "El reclamo ya está resuelto")
	case errors.Is(err, domain.ErrDisputeInvalidText):
		respondWithAPIError(w, http.StatusBadRequest, "invalid_text", "El texto es muy corto o muy largo")
	case errors.Is(err, domain.ErrDisputeTooManyFiles):
		respondWithAPIError(w, http.StatusBadRequest, "too_many_files", "Podés adjuntar hasta 5 archivos")
	case errors.Is(err, domain.ErrDisputeInvalidResolution):
		respondWithAPIError(w, http.StatusBadRequest, "invalid_resolution", "resolution es refund o release")
	case errors.Is(err, domain.ErrPaymentNotFound), errors.Is(err, domain.ErrRefundAccountChanged), errors.Is(err, domain.ErrPaymentAccountReconnect):
		log.Printf("transfers: resolving dispute: %v", err)
		respondWithAPIError(w, http.StatusConflict, "refund_unavailable", "No se puede devolver el pago automáticamente: revisalo a mano en Mercado Pago")
	case errors.Is(err, ports.ErrPaymentProviderUnavailable):
		respondWithAPIError(w, http.StatusBadGateway, "provider_unavailable", "Mercado Pago no responde, probá de nuevo en un rato")
	default:
		respondTransferError(w, err)
	}
}
