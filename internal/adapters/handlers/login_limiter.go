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

// Allow anota un intento y dice si se puede probar la contraseña. Se cuenta ANTES de probarla: contando solo después
// de fallar, cien pedidos a la vez pasaban todos antes de que se anotara el primero. Un login correcto lo limpia.
func (l *loginFailureLimiter) Allow(email string) bool {
	key := loginLimiterKey(email)
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	entry, ok := l.entries[key]
	if !ok && len(l.entries) >= l.maxEntries {
		l.makeRoom(now)
	}
	if !ok || now.Sub(entry.since) >= l.window {
		entry = loginFailures{since: now}
	}
	if entry.count >= l.maxFailures {
		return false
	}
	entry.count++
	l.entries[key] = entry
	return true
}

// makeRoom saca una entrada vencida o que todavía no llegó al tope. Antes se vaciaba todo: con emails inventados se
// desbloqueaba la cuenta atacada. Solo mira unas cuantas, para no recorrer el mapa entero en cada pedido.
func (l *loginFailureLimiter) makeRoom(now time.Time) {
	const probes = 64
	candidate, seen := "", 0
	for key, entry := range l.entries {
		if now.Sub(entry.since) >= l.window {
			delete(l.entries, key)
			return
		}
		if entry.count < l.maxFailures {
			candidate = key
		}
		if seen++; candidate != "" || seen >= probes {
			break
		}
	}
	if candidate == "" {
		for key := range l.entries {
			candidate = key
			break
		}
	}
	delete(l.entries, candidate)
}

func (l *loginFailureLimiter) Succeed(email string) {
	l.mu.Lock()
	delete(l.entries, loginLimiterKey(email))
	l.mu.Unlock()
}
