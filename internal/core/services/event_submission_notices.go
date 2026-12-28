package services

import (
	"context"
	"errors"
	"fmt"

	"root-backend-service/internal/core/ports"
)

// submissionNoticeBatch: cuántos envíos se avisan por vuelta del worker.
const submissionNoticeBatch = 20

// EventSubmissionNotices avisa al equipo por mail cada evento nuevo de "Publicar evento", para que alguien lo revise.
type EventSubmissionNotices struct {
	repo     ports.EventSubmissionNoticeRepository
	notifier ports.EventSubmissionNotifier
}

// NewEventSubmissionNotices: con notifier nil (sin proveedor de email o sin SUPPORT_EMAIL) no manda ni marca nada, y los
// envíos quedan esperando a que se configure.
func NewEventSubmissionNotices(repo ports.EventSubmissionNoticeRepository, notifier ports.EventSubmissionNotifier) *EventSubmissionNotices {
	return &EventSubmissionNotices{repo: repo, notifier: notifier}
}

// Process manda los avisos pendientes. El que falla queda para la próxima vuelta y no frena a los demás.
func (s *EventSubmissionNotices) Process(ctx context.Context) error {
	if s.notifier == nil {
		return nil
	}
	pending, err := s.repo.PendingTeamNotices(ctx, submissionNoticeBatch)
	if err != nil {
		return err
	}
	var failures []error
	for _, submission := range pending {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.notifier.SendEventSubmissionNotification(ctx, submission); err != nil {
			failures = append(failures, fmt.Errorf("event submission %s: %w", submission.ID, err))
			continue
		}
		if err := s.repo.MarkTeamNotified(ctx, submission.ID); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
