package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
	user     domain.User
	err      error
	verified bool
}

func (f *kycUserFake) GetUserByID(context.Context, string) (*domain.User, error) {
	copied := f.user
	return &copied, f.err
}

func (f *kycUserFake) UpdateUserKycStatus(context.Context, string, bool, string) error {
	f.verified = true
	return nil
}

func goodKycResult() kycservice.KycResult {
	result := kycservice.KycResult{Status: "APPROVED", MatchScore: 97}
	result.ExtractedData.DocumentNumber = "12345678"
	result.ExtractedData.Country = "UY"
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
	if res := submitKyc(h); res.Code != http.StatusAccepted || repo.sessions["kyc_sess_owner"].Status != "APPROVED" || !users.verified {
		t.Fatalf("status %d, sesión %s, verificado %v", res.Code, repo.sessions["kyc_sess_owner"].Status, users.verified)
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
	if got := repo.sessions["kyc_sess_owner"].Status; got != "FAILED" || users.verified {
		t.Fatalf("sesión %s, verificado %v", got, users.verified)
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
	if res.Code != http.StatusInternalServerError || users.verified || provider.calls != 0 || repo.sessions["kyc_sess_owner"].Status != "FACE_UPLOADED" {
		t.Fatalf("status %d, verificado %v, análisis %d, sesión %s", res.Code, users.verified, provider.calls, repo.sessions["kyc_sess_owner"].Status)
	}
}

// Cambiar el documento del perfil mientras se analiza no puede dejar verificado un documento que nadie revisó.
func TestKycSubmitRejectsDataChangedDuringTheAnalysis(t *testing.T) {
	users := kycUserWith("12345678")
	other := "55555555"
	h, repo := readyKycHandler(&kycScriptedProvider{result: goodKycResult(), during: func() { users.user.DocumentID = &other }})
	h.userRepo = users
	if res := submitKyc(h); res.Code != http.StatusConflict || users.verified {
		t.Fatalf("status %d, verificado %v", res.Code, users.verified)
	}
	if got := repo.sessions["kyc_sess_owner"].Status; got != "FACE_UPLOADED" {
		t.Fatalf("la sesión tiene que poder reenviarse, quedó %s", got)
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
