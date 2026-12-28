package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	kycservice "root-backend-service/internal/services/kyc"
)

type kycScriptedProvider struct {
	result kycservice.KycResult
	during func()
	calls  int
}

func (p *kycScriptedProvider) AnalyzeIdentity(context.Context, string, string, string, string, string, string, string) (*kycservice.KycResult, error) {
	p.calls++
	if p.during != nil {
		p.during()
	}
	result := p.result
	return &result, nil
}

type kycUserFake struct {
	ports.UserRepository
	user domain.User
	err  error
}

func (f *kycUserFake) GetUserByID(context.Context, string) (*domain.User, error) {
	copied := f.user
	return &copied, f.err
}

func goodKycResult() kycservice.KycResult {
	result := kycservice.KycResult{Status: "APPROVED", MatchScore: 97}
	result.ExtractedData.DocumentNumber = "12345678"
	result.ExtractedData.Country = "UY"
	result.ExtractedData.BirthDate = "2000-05-17"
	return result
}

func kycUserWith(document string) *kycUserFake {
	country := "UY"
	return &kycUserFake{user: domain.User{ID: "owner", Name: "Ana Pérez", DocumentID: &document, Country: &country}}
}

func submitKyc(h *KycHandler) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	h.SubmitSession(res, kycRequest(http.MethodPost, "/submit", "kyc_sess_owner", "owner", nil, ""))
	return res
}

func TestKycSubmitApproves(t *testing.T) {
	h, repo := readyKycHandler(&kycScriptedProvider{result: goodKycResult()})
	users := kycUserWith("1.234.567-8")
	h.userRepo = users
	if res := submitKyc(h); res.Code != http.StatusAccepted || repo.sessions["kyc_sess_owner"].Status != "APPROVED" || repo.approvedAs == nil {
		t.Fatalf("status %d, sesión %s, verificado %v", res.Code, repo.sessions["kyc_sess_owner"].Status, repo.approvedAs != nil)
	}
}

// El modelo dice REJECTED cuando las caras o los datos no coinciden: un puntaje alto no lo tapa.
func TestKycSubmitHonoursTheModelRejection(t *testing.T) {
	result := goodKycResult()
	result.Status = "REJECTED"
	h, repo := readyKycHandler(&kycScriptedProvider{result: result})
	users := kycUserWith("12345678")
	h.userRepo = users
	submitKyc(h)
	if got := repo.sessions["kyc_sess_owner"].Status; got != "FAILED" || repo.approvedAs != nil {
		t.Fatalf("sesión %s, verificado %v", got, repo.approvedAs != nil)
	}
}

// Sin poder leer los datos registrados no hay con qué comparar: antes se aprobaba con cualquier documento.
func TestKycSubmitNeedsTheRegisteredData(t *testing.T) {
	provider := &kycScriptedProvider{result: goodKycResult()}
	h, repo := readyKycHandler(provider)
	users := kycUserWith("99999999")
	users.err = errors.New("db down")
	h.userRepo = users
	res := submitKyc(h)
	if res.Code != http.StatusInternalServerError || repo.approvedAs != nil || provider.calls != 0 || repo.sessions["kyc_sess_owner"].Status != "FACE_UPLOADED" {
		t.Fatalf("status %d, verificado %v, análisis %d, sesión %s", res.Code, repo.approvedAs != nil, provider.calls, repo.sessions["kyc_sess_owner"].Status)
	}
}

// Cambiar el documento del perfil mientras se analiza no puede dejar verificado un documento que nadie revisó.
func TestKycSubmitRejectsDataChangedDuringTheAnalysis(t *testing.T) {
	h, repo := readyKycHandler(&kycScriptedProvider{result: goodKycResult()})
	repo.approveErr = domain.ErrKycIdentityChanged
	h.userRepo = kycUserWith("12345678")
	if res := submitKyc(h); res.Code != http.StatusConflict || repo.approvedAs != nil {
		t.Fatalf("status %d, aprobada %v", res.Code, repo.approvedAs)
	}
	if got := repo.sessions["kyc_sess_owner"].Status; got != "FACE_UPLOADED" {
		t.Fatalf("la sesión tiene que poder reenviarse, quedó %s", got)
	}
}

// La edad de los afters sale de users.dob, que escribe cada persona: tiene que quedar la del documento.
func TestKycSubmitNeedsAndStoresTheDocumentBirthDate(t *testing.T) {
	h, repo := readyKycHandler(&kycScriptedProvider{result: goodKycResult()})
	h.userRepo = kycUserWith("12345678")
	submitKyc(h)
	if repo.approvedAs == nil || repo.approvedAs.BirthDate != "2000-05-17" {
		t.Fatalf("no se guardó la fecha del documento: %+v", repo.approvedAs)
	}
	for _, unread := range []string{"", "17/05/2000", "2099-01-01"} {
		result := goodKycResult()
		result.ExtractedData.BirthDate = unread
		h, repo := readyKycHandler(&kycScriptedProvider{result: result})
		h.userRepo = kycUserWith("12345678")
		res := submitKyc(h)
		if repo.approvedAs != nil || repo.sessions["kyc_sess_owner"].Status != "FAILED" {
			t.Errorf("con fecha %q se aprobó igual", unread)
		}
		if !strings.Contains(res.Body.String(), "fecha de nacimiento") {
			t.Errorf("la respuesta no dice qué falló: %s", res.Body.String())
		}
	}
}

// Un documento verifica una sola cuenta.
func TestKycSubmitRejectsADocumentAlreadyInUse(t *testing.T) {
	h, repo := readyKycHandler(&kycScriptedProvider{result: goodKycResult()})
	repo.approveErr = domain.ErrKycDocumentInUse
	h.userRepo = kycUserWith("12345678")
	res := submitKyc(h)
	if repo.approvedAs != nil || repo.sessions["kyc_sess_owner"].Status != "FAILED" || !strings.Contains(res.Body.String(), "otra cuenta") {
		t.Fatalf("status %d, sesión %s, respuesta %s", res.Code, repo.sessions["kyc_sess_owner"].Status, res.Body.String())
	}
}

// Cada intento son llamadas a Gemini, y probar sin límite es probar hasta que el puntaje alcance.
func TestKycLimitsFailedAttempts(t *testing.T) {
	h, repo, _, _ := newKycTestHandler()
	repo.sessions["kyc_sess_owner"].Status = "FAILED"
	create := func() *httptest.ResponseRecorder {
		res := httptest.NewRecorder()
		h.CreateSession(res, kycRequest(http.MethodPost, "/sessions", "", "owner", nil, ""))
		return res
	}
	repo.recentFailures = kycMaxFailuresPerDay - 1
	if res := create(); res.Code != http.StatusCreated {
		t.Fatalf("todavía le queda un intento: status %d", res.Code)
	}
	repo.recentFailures = kycMaxFailuresPerDay
	if res := create(); res.Code != http.StatusTooManyRequests || len(repo.created) != 1 || !strings.Contains(res.Body.String(), "kyc_attempts") {
		t.Fatalf("status %d, creadas %d, %s", res.Code, len(repo.created), res.Body.String())
	}
}

// Dos envíos a la vez hacen un solo análisis.
func TestKycConcurrentSubmitsAnalyzeOnce(t *testing.T) {
	provider := &kycScriptedProvider{result: goodKycResult()}
	h, repo := readyKycHandler(provider)
	h.userRepo = kycUserWith("12345678")
	repo.onRead = func() { repo.sessions["kyc_sess_owner"].Status = "PROCESSING" }
	if res := submitKyc(h); res.Code != http.StatusConflict || provider.calls != 0 {
		t.Fatalf("status %d, análisis %d", res.Code, provider.calls)
	}
}

// Una foto que termina de subir después del envío no reabre una sesión ya decidida.
func TestKycLateUploadDoesNotReopenASession(t *testing.T) {
	h, repo, _, _ := newKycTestHandler()
	repo.onRead = func() { repo.sessions["kyc_sess_owner"].Status = "FAILED" }
	body, contentType := kycMultipart(t, "faceMedia")
	res := httptest.NewRecorder()
	h.UploadFace(res, kycRequest(http.MethodPost, "/face", "kyc_sess_owner", "owner", body, contentType))
	if res.Code != http.StatusConflict || repo.sessions["kyc_sess_owner"].Status != "FAILED" {
		t.Fatalf("status %d, sesión %s", res.Code, repo.sessions["kyc_sess_owner"].Status)
	}
}

// Si el servidor se reinició en medio de un análisis, la sesión quedaba en PROCESSING y no se podía empezar otra.
func TestKycAbandonedAnalysisAllowsANewSession(t *testing.T) {
	h, repo, _, _ := newKycTestHandler()
	create := func(age time.Duration) int {
		repo.sessions["kyc_sess_owner"].Status = "PROCESSING"
		repo.sessions["kyc_sess_owner"].UpdatedAt = time.Now().UTC().Add(-age)
		res := httptest.NewRecorder()
		h.CreateSession(res, kycRequest(http.MethodPost, "/sessions", "", "owner", nil, ""))
		return res.Code
	}
	if code := create(10 * time.Second); code != http.StatusOK || len(repo.created) != 0 {
		t.Fatalf("un análisis en curso se respeta: status %d, creadas %d", code, len(repo.created))
	}
	if code := create(time.Hour); code != http.StatusCreated || len(repo.created) != 1 {
		t.Fatalf("un análisis abandonado: status %d, creadas %d", code, len(repo.created))
	}
}
