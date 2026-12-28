package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
	"root-backend-service/internal/core/domain"
	"root-backend-service/internal/core/ports"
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
	return updateKycSession(ctx, r.db, session, from...)
}

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error)
}

func updateKycSession(ctx context.Context, db sqlExecer, session *domain.KycSession, from ...string) error {
	query := `
		UPDATE kyc_sessions
		SET status = $1, doc_front_url = COALESCE(NULLIF($2, ''), doc_front_url),
		    doc_back_url = COALESCE(NULLIF($3, ''), doc_back_url), face_url = COALESCE(NULLIF($4, ''), face_url),
		    match_score = $5, extracted_data = NULLIF($6, '')::jsonb, failure_reason = $7, updated_at = $8
		WHERE id = $9 AND status = ANY($10)
	`
	res, err := db.ExecContext(ctx, query,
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

// kycDocumentKeySQL deja solo letras y números en mayúsculas: el mismo documento se lee "1.234.567-8" o "12345678".
func kycDocumentKeySQL(value string) string {
	return `UPPER(regexp_replace(COALESCE(` + value + `, ''), '[^0-9A-Za-z]', '', 'g'))`
}

// ApproveSession: ver ports.KycRepository. Antes la sesión y el perfil se guardaban por separado: entre la comparación
// y el guardado se podía cambiar el documento, y nada impedía verificar varias cuentas con el mismo.
func (r *kycRepository) ApproveSession(ctx context.Context, session *domain.KycSession, registered, document domain.KycIdentity) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin kyc approval: %w", err)
	}
	defer tx.Rollback()

	// El lock es por documento: dos cuentas que se verifican a la vez con el mismo pasan de a una.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('kyc-document:' || UPPER($1::text) || ':' || `+kycDocumentKeySQL("$2::text")+`, 0))`,
		document.Country, document.Document); err != nil {
		return fmt.Errorf("locking kyc document: %w", err)
	}
	var current domain.KycIdentity
	err = tx.QueryRowContext(ctx, `SELECT COALESCE(name, ''), COALESCE(document_id, ''), COALESCE(country, '')
		FROM users WHERE id = $1::uuid AND deleted_at IS NULL FOR UPDATE`, session.UserID).Scan(&current.Name, &current.Document, &current.Country)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.ErrUserNotFound
	}
	if err != nil {
		return fmt.Errorf("reading registered identity: %w", err)
	}
	if current.Name != registered.Name || current.Document != registered.Document || current.Country != registered.Country {
		return domain.ErrKycIdentityChanged
	}
	// Una cuenta eliminada libera el documento, salvo que esté suspendida: si no, se volvía con otra cuenta.
	var used bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM kyc_sessions k JOIN users u ON u.id = k.user_id
		WHERE k.status = 'APPROVED' AND k.user_id <> $1::uuid
		  AND ((u.deleted_at IS NULL AND COALESCE(u.is_kyc_verified, FALSE)) OR u.suspended_at IS NOT NULL)
		  AND UPPER(COALESCE(k.extracted_data->>'Country', '')) = UPPER($2::text)
		  AND `+kycDocumentKeySQL("k.extracted_data->>'DocumentNumber'")+` = `+kycDocumentKeySQL("$3::text")+`)`,
		session.UserID, document.Country, document.Document).Scan(&used); err != nil {
		return fmt.Errorf("checking kyc document: %w", err)
	}
	if used {
		return domain.ErrKycDocumentInUse
	}
	if err := updateKycSession(ctx, tx, session, "PROCESSING"); err != nil {
		return err
	}
	// La fecha declarada se reemplaza por la del documento (es la que decide el +18 de los afters). El número solo se
	// completa si no había uno: el registrado ya se comparó.
	if _, err := tx.ExecContext(ctx, `UPDATE users SET is_kyc_verified = TRUE, dob = $2,
			country = COALESCE(NULLIF(UPPER($3), ''), country),
			document_id = CASE WHEN COALESCE(document_id, '') !~ '[0-9]' THEN $4 ELSE document_id END, updated_at = NOW()
		WHERE id = $1::uuid`, session.UserID, document.BirthDate, document.Country, document.Document); err != nil {
		return fmt.Errorf("marking user verified: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing kyc approval: %w", err)
	}
	return nil
}

func (r *kycRepository) CountFailedSessions(ctx context.Context, userID string, since time.Time) (int, error) {
	var n int
	// created_at es TIMESTAMP en UTC (CreateSession).
	err := r.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM kyc_sessions
		WHERE user_id = $1::uuid AND status IN ('FAILED', 'REJECTED') AND created_at >= $2::timestamptz AT TIME ZONE 'UTC'`, userID, since).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("counting failed kyc sessions: %w", err)
	}
	return n, nil
}
