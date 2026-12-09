package domain

import (
	"time"
)

type DanceSession struct {
	ID          string    `json:"id"`
	UserID      string    `json:"user_id"`
	EventID     string    `json:"event_id"`
	StepsCount  int       `json:"steps_count"`
	StartTime   time.Time `json:"start_time"`
	EndTime     time.Time `json:"end_time"`
	IsValidated bool      `json:"is_validated"`
	CreatedAt   time.Time `json:"created_at"`
}

// DanceArrival es la llegada de alguien a una fiesta, para contar sus pasos.
type DanceArrival struct {
	// ArrivedAt es la primera vez que live-status lo confirmó en la geocerca.
	ArrivedAt time.Time
	// CountFrom es desde cuándo acepta pasos el backend: el inicio de su sesión de baile (la llegada menos
	// ports.DanceArrivalLookback, nunca antes del inicio de la fiesta). La app cuenta desde acá o más tarde.
	CountFrom time.Time
	// Steps son los pasos que ya tiene guardados.
	Steps int
}
