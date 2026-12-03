package handlers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	kycservice "root-backend-service/internal/services/kyc"

	"google.golang.org/api/googleapi"
)

type kycFailingProvider struct {
	err         error
	calls       int
	hadDeadline bool
}

func (f *kycFailingProvider) AnalyzeIdentity(ctx context.Context, _, _, _, _, _, _, _ string) (*kycservice.KycResult, error) {
	f.calls++
	_, f.hadDeadline = ctx.Deadline()
	if f.err == context.DeadlineExceeded {
		<-ctx.Done()
		return nil, fmt.Errorf("error generando contenido con Gemini: %w", ctx.Err())
	}
	return nil, f.err
}

func readyKycHandler(provider kycservice.KycProviderService) (*KycHandler, *kycRepoFake) {
	repo := &kycRepoFake{sessions: map[string]*domain.KycSession{
		"kyc_sess_owner": {ID: "kyc_sess_owner", UserID: "owner", Status: "FACE_UPLOADED", DocFrontURL: "kyc/a/doc_front.jpg", FaceURL: "kyc/a/face.jpg"},
	}}
	return NewKycHandler(&kycS3Fake{}, provider, repo, nil), repo
}

// Cuota de Gemini, 5xx, timeouts o red: la sesión vuelve al estado anterior y se responde 503 para reintentar.
func TestKycSubmitTransientFailureKeepsTheSessionRetryable(t *testing.T) {
	cases := map[string]error{
		"gemini 429":       fmt.Errorf("error generando contenido con Gemini: %w", &googleapi.Error{Code: http.StatusTooManyRequests, Message: "RESOURCE_EXHAUSTED"}),
		"gemini 503":       fmt.Errorf("error generando contenido con Gemini: %w", &googleapi.Error{Code: http.StatusServiceUnavailable}),
		"analysis timeout": context.DeadlineExceeded,
	}
	for name, providerErr := range cases {
		t.Run(name, func(t *testing.T) {
			provider := &kycFailingProvider{err: providerErr}
			h, repo := readyKycHandler(provider)
			h.analyzeTimeout = 20 * time.Millisecond
			res := httptest.NewRecorder()
			h.SubmitSession(res, kycRequest(http.MethodPost, "/submit", "kyc_sess_owner", "owner", nil, ""))

			if res.Code != http.StatusServiceUnavailable || !strings.Contains(res.Body.String(), "Intentá de nuevo") {
				t.Fatalf("status %d body %s", res.Code, res.Body.String())
			}
			session := repo.sessions["kyc_sess_owner"]
			if session.Status != "FACE_UPLOADED" || session.FailureReason != "" {
				t.Fatalf("a transient failure must not reject the session: %+v", session)
			}
			if !provider.hadDeadline {
				t.Fatal("the analysis must run with its own timeout")
			}
			// Se puede volver a enviar.
			retry := &kycProviderFake{}
			h.kycProvider = retry
			res = httptest.NewRecorder()
			h.SubmitSession(res, kycRequest(http.MethodPost, "/submit", "kyc_sess_owner", "owner", nil, ""))
			if res.Code != http.StatusAccepted || retry.calls != 1 {
				t.Fatalf("retry: status %d, analyses %d", res.Code, retry.calls)
			}
		})
	}
}

// Un error que no es pasajero (respuesta ilegible del modelo) sigue rechazando la sesión, como antes.
func TestKycSubmitPermanentFailureStillRejects(t *testing.T) {
	h, repo := readyKycHandler(&kycFailingProvider{err: errors.New("no se encontró JSON en la respuesta de Gemini")})
	res := httptest.NewRecorder()
	h.SubmitSession(res, kycRequest(http.MethodPost, "/submit", "kyc_sess_owner", "owner", nil, ""))
	if res.Code != http.StatusInternalServerError || repo.sessions["kyc_sess_owner"].Status != "REJECTED" {
		t.Fatalf("status %d session %+v", res.Code, repo.sessions["kyc_sess_owner"])
	}
}

func TestKycUploadsRejectBodiesOverTheLimit(t *testing.T) {
	oversized := func(field string, size int) (*bytes.Buffer, string) {
		var buf bytes.Buffer
		form := multipart.NewWriter(&buf)
		part, _ := form.CreateFormFile(field, "photo.jpg")
		_, _ = part.Write(bytes.Repeat([]byte{0xFF}, size))
		_ = form.Close()
		return &buf, form.FormDataContentType()
	}
	h, _, s3, _ := newKycTestHandler()
	cases := []struct {
		name    string
		handler http.HandlerFunc
		field   string
		size    int
	}{
		{"face", h.UploadFace, "faceMedia", maxKycImageBytes + (2 << 20)},
		{"document", h.UploadDocument, "frontImage", 2*maxKycImageBytes + (2 << 20)},
	}
	for _, tc := range cases {
		body, contentType := oversized(tc.field, tc.size)
		res := httptest.NewRecorder()
		tc.handler(res, kycRequest(http.MethodPost, "/"+tc.field, "kyc_sess_owner", "owner", body, contentType))
		if res.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("%s: status %d, want 413", tc.name, res.Code)
		}
	}
	if len(s3.keys) != 0 {
		t.Fatalf("oversized uploads reached S3: %v", s3.keys)
	}
}
