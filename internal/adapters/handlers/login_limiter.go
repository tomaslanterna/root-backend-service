package handlers

import (
	"strings"
	"sync"
	"time"
)

// loginFailureLimiter frena la prueba de contraseñas contra una cuenta: después de maxFailures intentos fallidos
// para el mismo email dentro de window, ese email recibe 429 hasta que la ventana vence. Un login correcto lo
// limpia. Es por instancia y en memoria (como el caché de sesiones): con varias instancias el tope se multiplica,
// pero pasa de "infinito" a unos pocos intentos por minuto. Cuenta por email y no por IP porque detrás del
// balanceador todas las requests llegan con la misma IP (ver M14 en Conocimiento/11).
type loginFailureLimiter struct {
	maxFailures int
	window      time.Duration
	maxEntries  int
	now         func() time.Time

	mu      sync.Mutex
	entries map[string]loginFailures
}

type loginFailures struct {
	count int
	since time.Time
}

func newLoginFailureLimiter() *loginFailureLimiter {
	return &loginFailureLimiter{maxFailures: 10, window: 15 * time.Minute, maxEntries: 100000, now: time.Now, entries: map[string]loginFailures{}}
}

func loginLimiterKey(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// Blocked indica si el email agotó los intentos de la ventana actual.
func (l *loginFailureLimiter) Blocked(email string) bool {
	key := loginLimiterKey(email)
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[key]
	if !ok {
		return false
	}
	if l.now().Sub(entry.since) >= l.window {
		delete(l.entries, key)
		return false
	}
	return entry.count >= l.maxFailures
}

func (l *loginFailureLimiter) Fail(email string) {
	key := loginLimiterKey(email)
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[key]
	if !ok || now.Sub(entry.since) >= l.window {
		if !ok && len(l.entries) >= l.maxEntries {
			for k, e := range l.entries {
				if now.Sub(e.since) >= l.window {
					delete(l.entries, k)
				}
			}
			if len(l.entries) >= l.maxEntries {
				l.entries = map[string]loginFailures{}
			}
		}
		entry = loginFailures{since: now}
	}
	entry.count++
	l.entries[key] = entry
}

func (l *loginFailureLimiter) Succeed(email string) {
	l.mu.Lock()
	delete(l.entries, loginLimiterKey(email))
	l.mu.Unlock()
}
