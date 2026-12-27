package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
	"time"

	"github.com/lib/pq"
)

type kycRepository struct {
	db *sql.DB
}

func NewKycRepository(db *sql.DB) ports.KycRepository {
	return &kycRepository{
		db: db,
	}
}



func (r *kycRepository) CreateSession(ctx context.Context, session *domain.KycSession) error {
	query := `
		INSERT INTO kyc_sessions (id, user_id, status, document_type, document_country, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`
	_, err := r.db.ExecContext(ctx, query,
		session.ID,
		session.UserID,
		session.Status,
		session.DocumentType,
		session.DocumentCountry,
		time.Now().UTC(),
		time.Now().UTC(),
	)
	return err
}

func (r *kycRepository) GetSessionByID(ctx context.Context, id string) (*domain.KycSession, error) {
	query := `
		SELECT id, user_id, status, document_type, document_country, 
		       COALESCE(doc_front_url, ''), COALESCE(doc_back_url, ''), COALESCE(face_url, ''), 
		       COALESCE(match_score, 0), COALESCE(extracted_data::text, ''), COALESCE(failure_reason, ''), 
		       created_at, updated_at
		FROM kyc_sessions
		WHERE id = $1
	`
	row := r.db.QueryRowContext(ctx, query, id)

	var session domain.KycSession
	err := row.Scan(
		&session.ID, &session.UserID, &session.Status, &session.DocumentType, &session.DocumentCountry,
		&session.DocFrontURL, &session.DocBackURL, &session.FaceURL,
		&session.MatchScore, &session.ExtractedData, &session.FailureReason,
		&session.CreatedAt, &session.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("session not found")
		}
		return nil, err
	}

	return &session, nil
}

func (r *kycRepository) UpdateSession(ctx context.Context, session *domain.KycSession, from ...string) error {
	query := `
		UPDATE kyc_sessions
		SET status = $1, doc_front_url = COALESCE(NULLIF($2, ''), doc_front_url),
		    doc_back_url = COALESCE(NULLIF($3, ''), doc_back_url), face_url = COALESCE(NULLIF($4, ''), face_url),
		    match_score = $5, extracted_data = NULLIF($6, '')::jsonb, failure_reason = $7, updated_at = $8
		WHERE id = $9 AND status = ANY($10)
	`
	res, err := r.db.ExecContext(ctx, query,
		session.Status,
		session.DocFrontURL,
		session.DocBackURL,
		session.FaceURL,
		session.MatchScore,
		session.ExtractedData,
		session.FailureReason,
		time.Now().UTC(),
		session.ID,
		pq.Array(from),
	)
	if err != nil {
		return err
	}
	changed, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return domain.ErrKycSessionChanged
	}
	return nil
}

func (r *kycRepository) GetLastSessionByUserID(ctx context.Context, userID string) (*domain.KycSession, error) {
	query := `
		SELECT id, user_id, status, document_type, document_country, 
		       COALESCE(doc_front_url, ''), COALESCE(doc_back_url, ''), COALESCE(face_url, ''), 
		       COALESCE(match_score, 0), COALESCE(extracted_data::text, ''), COALESCE(failure_reason, ''), 
		       created_at, updated_at
		FROM kyc_sessions
		WHERE user_id = $1
		ORDER BY created_at DESC
		LIMIT 1
	`
	row := r.db.QueryRowContext(ctx, query, userID)

	var session domain.KycSession
	err := row.Scan(
		&session.ID, &session.UserID, &session.Status, &session.DocumentType, &session.DocumentCountry,
		&session.DocFrontURL, &session.DocBackURL, &session.FaceURL,
		&session.MatchScore, &session.ExtractedData, &session.FailureReason,
		&session.CreatedAt, &session.UpdatedAt,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("session not found")
		}
		return nil, err
	}

	return &session, nil
}
