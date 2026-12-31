package postgres

import (
	"strconv"

	"root-backend-service/internal/core/ports"
)

// Fragmentos de SQL que comparten live-status y el sync de pasos para hablar de la misma ventana de la fiesta.
// Todos esperan la fiesta con alias `e` (events). Los esquemas `badges_test_%` de los tests guardan las fechas
// como instantes reales; en producción `events.date` es la hora local nominal de Montevideo.

// danceEventStartSQL es el inicio real de la fiesta (timestamptz).
const danceEventStartSQL = `(CASE WHEN current_schema() LIKE 'badges_test_%' THEN e.date ELSE e.date AT TIME ZONE 'America/Montevideo' END)`

// danceCountingStartSQL es desde cuándo cuentan los pasos de alguien: su llegada (la primera vez que live-status lo
// confirmó en la geocerca, `a.confirmed_at`) menos ports.DanceArrivalLookback, porque quien llega con la app cerrada
// queda confirmado recién al abrirla. Nunca antes del inicio de la fiesta. Sin asistencia (`a` nulo), el inicio.
// Espera `event_attendance` con alias `a` (LEFT JOIN).
var danceCountingStartSQL = `GREATEST(` + danceEventStartSQL + `, COALESCE(a.confirmed_at - INTERVAL '` +
	strconv.Itoa(int(ports.DanceArrivalLookback.Seconds())) + ` seconds', '-infinity'::timestamptz))`

// danceCatchUpStartSQL es desde cuándo cuentan los pasos en la puesta al día de después de la fiesta: el inicio de la
// fiesta. En vivo hay que estimar a qué hora llegaste (danceCountingStartSQL); acá ya se sabe que estuviste, y quien
// abrió la app recién a mitad de la noche perdía todo lo de más de una hora antes. Sigue valiendo la llegada menos
// ports.DanceArrivalLookback en dos casos: si antes llegaste a otra fiesta esa misma jornada (los mismos pasos contarían
// en las dos) y si la asistencia se cargó a mano (nadie te vio ahí). Espera `event_attendance` con alias `a`.
var danceCatchUpStartSQL = `(CASE
	WHEN a.source <> 'geofence' OR EXISTS (
		SELECT 1 FROM event_attendance prev
		WHERE prev.user_id = a.user_id AND prev.event_id <> a.event_id AND prev.source = 'geofence'
		  AND prev.confirmed_at < a.confirmed_at
		  AND prev.confirmed_at >= ` + danceEventStartSQL + ` - INTERVAL '12 hours')
	THEN ` + danceCountingStartSQL + `
	ELSE ` + danceEventStartSQL + `
END)`

// eventDefaultEndSQL: un evento sin end_date termina 7 h después de empezar (domain.EventDefaultDuration; el test
// TestEventDefaultEndSQLMatchesDomain los mantiene iguales). Lo usan live-status, pasos, listado, crews temporales,
// avisos y afters. Es una constante (no hoursInterval) porque se concatena en otras constantes.
const eventDefaultEndSQL = "INTERVAL '7 hours'"

// danceWindowOpenSQL dice si la fiesta todavía acepta pasos: hasta su fin (end_date, o inicio + 7 h, igual que
// live-status) más el margen `$graceParam` (un interval). `graceParam` es el número de parámetro, por ejemplo "$9".
func danceWindowOpenSQL(graceParam string) string {
	return `(CASE
		WHEN current_schema() LIKE 'badges_test_%' THEN NOW() <= (CASE
			WHEN e.end_date IS NOT NULL AND e.end_date > e.date THEN e.end_date + INTERVAL '3 hours'
			ELSE e.date + ` + eventDefaultEndSQL + `
		END) + ` + graceParam + `::interval
		ELSE (NOW() AT TIME ZONE 'America/Montevideo') <= (CASE
			WHEN e.end_date IS NOT NULL AND (e.end_date AT TIME ZONE 'UTC') > e.date THEN (e.end_date AT TIME ZONE 'UTC')
			ELSE e.date + ` + eventDefaultEndSQL + `
		END) + ` + graceParam + `::interval
	END)`
}

// danceEventEndSQL es el fin real de la fiesta (timestamptz): end_date, o inicio + 7 h, igual que live-status y
// danceWindowOpenSQL (sin el margen).
const danceEventEndSQL = `(CASE
	WHEN current_schema() LIKE 'badges_test_%' THEN (CASE
		WHEN e.end_date IS NOT NULL AND e.end_date > e.date THEN e.end_date + INTERVAL '3 hours'
		ELSE e.date + ` + eventDefaultEndSQL + `
	END)
	ELSE (CASE
		WHEN e.end_date IS NOT NULL AND (e.end_date AT TIME ZONE 'UTC') > e.date THEN (e.end_date AT TIME ZONE 'UTC')
		ELSE e.date + ` + eventDefaultEndSQL + `
	END) AT TIME ZONE 'America/Montevideo'
END)`

// danceDistanceSQL es la distancia en metros entre la fiesta `e` y el punto ($lat, $lng), con la misma fórmula que
// live-status.
func danceDistanceSQL(latParam, lngParam string) string {
	return `(6371000 * acos(LEAST(1.0, GREATEST(-1.0,
		cos(radians(` + latParam + `)) * cos(radians(e.latitude)) * cos(radians(e.longitude) - radians(` + lngParam + `)) +
		sin(radians(` + latParam + `)) * sin(radians(e.latitude))))))`
}
