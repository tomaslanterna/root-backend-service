package domain

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
)

// Buscar a la crew en la fiesta (PUT/GET/DELETE /v1/crews/{id}/finder, POST .../finder/ping).
//
// Dos etapas: lejos, la ubicación GPS de cada integrante (radar con distancia y flecha); cerca (menos de ~30 m),
// Ultra Wideband con Nearby Interaction de iOS: distancia al centímetro y dirección. UWB funciona entre dos iPhone que
// tienen la pantalla abierta a la vez; cada par necesita intercambiar un "discovery token" que el backend solo
// pasa de mano (crew_finder_uwb_tokens), nunca lo interpreta.
//
// Privacidad: compartir es explícito (la app lo pide antes del primer PUT), solo ven las ubicaciones integrantes de
// la misma crew que también están compartiendo (reciprocidad) y nunca alguien bloqueado en cualquier sentido.
// La ubicación se manda solo con la pantalla abierta y deja de verse CrewFinderLocationTTL después del último envío.
const (
	// CrewFinderLocationTTL: cuánto se sigue viendo la última ubicación de alguien que cerró la pantalla.
	CrewFinderLocationTTL = 30 * time.Minute
	// CrewFinderUWBTokenTTL: un token UWB sin renovar se descarta. La app lo reenvía en cada PUT (cada ~4 s)
	// mientras tiene la sesión abierta; si dejó de llegar, del otro lado ya no hay nadie escuchando.
	CrewFinderUWBTokenTTL = 30 * time.Second
	// CrewFinderMaxAccuracyMeters: una lectura peor que esto no sirve para encontrar a nadie y se ignora.
	CrewFinderMaxAccuracyMeters = 250
	// CrewFinderMaxTokenLength: un NIDiscoveryToken archivado pesa unos cientos de bytes en base64.
	CrewFinderMaxTokenLength = 4096
	// CrewFinderMaxTokens: una crew tiene como mucho 10 personas (TempCrewMaxCapacity), o sea 9 pares.
	CrewFinderMaxTokens = 16
	// CrewFinderPingWindow: como mucho un aviso "te está buscando" por persona, crew y ventana.
	CrewFinderPingWindow = 3 * time.Minute
	// CrewFinderMaxFixAge: una lectura de GPS más vieja que esto no se acepta como ubicación actual.
	CrewFinderMaxFixAge = 10 * time.Minute
	// "Compartir en las fiestas": quien lo activa en una crew comparte su ubicación sola, cada vez que abre la app,
	// desde CrewFinderPartyLead antes del inicio de una fiesta con "voy" (el viaje) hasta CrewFinderPartyTail
	// después del fin. Nunca en segundo plano: iOS no da ubicación sin el permiso "Siempre", que la app no pide.
	CrewFinderPartyLead = 2 * time.Hour
	CrewFinderPartyTail = time.Hour
)

var (
	// ErrCrewFinderNotMember: la crew no existe o no sos parte (mismo 404 para no revelar cuál).
	ErrCrewFinderNotMember = errors.New("crew not found or not a member")
	// ErrCrewFinderPeer: la otra persona no está en la crew o hay un bloqueo entre ustedes.
	ErrCrewFinderPeer = errors.New("that person is not available in this crew")
	ErrCrewFinderSelf = errors.New("cannot ping yourself")
)

// CrewFinderFix es una lectura de GPS que manda la app.
type CrewFinderFix struct {
	Latitude  float64
	Longitude float64
	Accuracy  float64
	// ObservedAt: cuándo se tomó la lectura (cero = ahora).
	ObservedAt time.Time
}

// Valid dice si la lectura puede ser real.
func (f CrewFinderFix) Valid() bool {
	if math.IsNaN(f.Latitude) || math.IsNaN(f.Longitude) || math.IsNaN(f.Accuracy) {
		return false
	}
	if f.Latitude < -90 || f.Latitude > 90 || f.Longitude < -180 || f.Longitude > 180 {
		return false
	}
	if f.Latitude == 0 && f.Longitude == 0 {
		return false
	}
	return f.Accuracy > 0 && f.Accuracy <= CrewFinderMaxAccuracyMeters
}

// CrewFinderToken es el discovery token de Nearby Interaction que From generó para hablar con To (base64).
type CrewFinderToken struct {
	ToUserID string
	Token    string
}

// CrewFinderLocation es la última ubicación de alguien de la crew.
type CrewFinderLocation struct {
	Latitude  float64   `json:"lat"`
	Longitude float64   `json:"lng"`
	Accuracy  float64   `json:"accuracy"`
	At        time.Time `json:"at"`
}

// CrewFinderMember es un integrante de la crew visto desde quien busca.
type CrewFinderMember struct {
	UserID    string  `json:"userId"`
	Name      string  `json:"name"`
	Username  string  `json:"username"`
	AvatarURL *string `json:"avatarUrl"`
	// Sharing: tiene la ubicación compartida ahora (se ve aunque vos no compartas, sin la ubicación).
	Sharing bool `json:"sharing"`
	// Live: tiene la pantalla abierta (mandó algo hace menos de un minuto).
	Live bool `json:"live"`
	// Location: solo si vos también compartís.
	Location *CrewFinderLocation `json:"location"`
	// UWBToken: el token que esta persona generó para vos (base64). Con él tu iPhone mide la distancia exacta.
	UWBToken *string `json:"uwbToken"`
	// NearbyKeys: con qué claves se identifica esta persona por Bluetooth (ver CrewFinderNearbyKeys). Solo si las dos
	// comparten.
	NearbyKeys []CrewFinderNearbyKey `json:"nearbyKeys,omitempty"`
	// LastSeenAt: último envío desde la pantalla o, con el teléfono bloqueado, desde la app (null si no comparte).
	LastSeenAt *time.Time `json:"lastSeenAt"`
	// SeenInBackground: el último envío vino de la app con el teléfono bloqueado (POST /v1/finder/background con
	// ubicación): comparte, pero no cuenta como Live. No sale en el JSON: para la app es Reachable sin Live.
	SeenInBackground bool `json:"-"`
	// AutoShare: activó "compartir en las fiestas" en esta crew.
	AutoShare bool `json:"autoShare"`
	// Reachable: no tiene la pantalla abierta pero su app sigue avisando (por ejemplo con el teléfono bloqueado en una
	// fiesta, ver crew_finder_background.go): se la puede localizar por UWB.
	Reachable bool `json:"reachable"`
	// SearchingYou: te está localizando ahora en su pantalla.
	SearchingYou bool `json:"searchingYou"`
}

// CrewFinderViewer: lo que se sabe de quien pide el estado.
type CrewFinderViewer struct {
	// Sharing: tiene una ubicación vigente en la crew (abrió la pantalla o la mandó sola en una fiesta).
	Sharing bool
	// AutoShare: activó "compartir en las fiestas" en esta crew.
	AutoShare bool
}

// CrewFinderState es la respuesta de GET y PUT /v1/crews/{id}/finder.
type CrewFinderState struct {
	CrewID  string `json:"crewId"`
	Sharing bool   `json:"sharing"`
	// AutoShare: activaste "compartir en las fiestas" en esta crew.
	AutoShare bool               `json:"autoShare"`
	Members   []CrewFinderMember `json:"members"`
	ServerAt  time.Time          `json:"serverTime"`
	// Nearby: tus claves para el Bluetooth directo (solo si compartís).
	Nearby *CrewFinderNearby `json:"nearby,omitempty"`
}

// Bluetooth directo (dic 2026): con la pantalla abierta, dos iPhone de la misma crew se pasan los tokens UWB por
// Bluetooth, sin esperar al backend (conecta antes y anda aunque en la fiesta no haya datos). Para reconocerse sin
// decir quiénes son, cada teléfono anuncia una etiqueta que cambia cada 5 minutos, calculada con una clave propia
// del día; el backend le da a cada uno su clave y las de la crew que comparte (las mismas reglas que los tokens).
// Las claves salen de un secreto del servidor: no se guardan.

// CrewFinderNearbyKey es la clave (16 bytes en base64) con la que alguien se identifica por Bluetooth un día (UTC).
type CrewFinderNearbyKey struct {
	Day string `json:"day"`
	Key string `json:"key"`
}

// CrewFinderNearby: tus claves para el Bluetooth directo.
type CrewFinderNearby struct {
	Keys []CrewFinderNearbyKey `json:"keys"`
}

// CrewFinderNearbyKeyBytes: 16 bytes alcanzan para una clave de HMAC y la respuesta queda chica (va en cada PUT).
const CrewFinderNearbyKeyBytes = 16

// CrewFinderNearbySecret: el secreto de las claves. CREW_FINDER_NEARBY_SECRET si está; si no, uno derivado de
// JWT_SECRET (con otra etiqueta, así una clave nunca sirve para firmar sesiones). nil si no hay ninguno.
func CrewFinderNearbySecret(explicit, jwtSecret string) []byte {
	if explicit = strings.TrimSpace(explicit); explicit != "" {
		return []byte(explicit)
	}
	if jwtSecret == "" {
		return nil
	}
	mac := hmac.New(sha256.New, []byte(jwtSecret))
	mac.Write([]byte("root.crew-finder.nearby.v1"))
	return mac.Sum(nil)
}

// CrewFinderNearbyKeys: las claves de userID para hoy y mañana (UTC). Mañana también, así una fiesta que cruza la
// medianoche UTC (21 h en Uruguay) sigue andando aunque el teléfono se quede sin datos.
func CrewFinderNearbyKeys(secret []byte, userID string, now time.Time) []CrewFinderNearbyKey {
	if len(secret) == 0 {
		return nil
	}
	day := now.UTC()
	keys := make([]CrewFinderNearbyKey, 0, 2)
	for i := 0; i < 2; i++ {
		d := day.AddDate(0, 0, i).Format("2006-01-02")
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte("nearby|" + strings.ToLower(userID) + "|" + d))
		keys = append(keys, CrewFinderNearbyKey{Day: d, Key: base64.StdEncoding.EncodeToString(mac.Sum(nil)[:CrewFinderNearbyKeyBytes])})
	}
	return keys
}

// CrewFinderLiveWindow: alguien que mandó algo hace menos que esto tiene la pantalla abierta.
const CrewFinderLiveWindow = time.Minute

// CrewFinderPingDedupeKey agrupa los avisos de una persona a otra por ventana de CrewFinderPingWindow.
func CrewFinderPingDedupeKey(crewID, actorID string, now time.Time) string {
	bucket := now.Unix() / int64(CrewFinderPingWindow/time.Second)
	return "crew.finder_ping:" + crewID + ":" + actorID + ":" + strconv.FormatInt(bucket, 10)
}
