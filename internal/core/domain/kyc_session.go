package domain

import (
	"errors"
	"time"
)

// ErrKycSessionChanged: otro pedido cambió la sesión en el medio (se envió, o ya tiene resultado).
var ErrKycSessionChanged = errors.New("kyc session changed concurrently")

// ErrKycIdentityChanged: el nombre, el documento o el país del perfil cambiaron mientras se analizaba.
var ErrKycIdentityChanged = errors.New("registered identity changed during the kyc analysis")

// ErrKycDocumentInUse: el documento ya verificó otra cuenta.
var ErrKycDocumentInUse = errors.New("document already verified another account")

// KycIdentity son los datos de una persona: los que cargó en el perfil o los que se leyeron de su documento (solo ahí
// viene BirthDate, "AAAA-MM-DD").
type KycIdentity struct{ Name, Document, Country, BirthDate string }

type KycSession struct {
	ID              string    `json:"id"`
	UserID          string    `json:"user_id"`
	Status          string    `json:"status"` // CREATED, DOCUMENT_UPLOADED, FACE_UPLOADED, PROCESSING, APPROVED, REJECTED, MANUAL_REVIEW
	DocumentType    string    `json:"document_type"`
	DocumentCountry string    `json:"document_country"`
	DocFrontURL     string    `json:"doc_front_url"`
	DocBackURL      string    `json:"doc_back_url"`
	FaceURL         string    `json:"face_url"`
	MatchScore      float64   `json:"match_score"`
	ExtractedData   string    `json:"extracted_data"`
	FailureReason   string    `json:"failure_reason"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}
