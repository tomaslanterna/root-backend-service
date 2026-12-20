package domain

import "time"

// "Buscar a la crew" con el teléfono bloqueado (POST /v1/finder/background, migración 00014).
//
// En iOS 18.4+ una sesión UWB (Nearby Interaction) sigue midiendo en segundo plano si la app tiene una Live Activity
// (la de pasos de la fiesta). La app nativa, durante una fiesta con "voy" y solo con "compartir en las fiestas"
// activado, avisa cada ~30 s que sigue ahí y manda el token UWB que generó para cada integrante. Así quien busca en la
// pantalla abierta la encuentra con precisión aunque la otra persona tenga el teléfono bloqueado en el bolsillo.
//
// Desde la segunda etapa (migración 00017) también manda la última lectura de GPS: la app sigue leyendo la ubicación
// con el teléfono bloqueado solo durante esa ventana, con el permiso "Cuando se usa la app" (iOS muestra el indicador
// azul) y nunca "Siempre". Se guarda en las mismas crews que "compartir en las fiestas", marcada como de segundo plano
// (crew_finder_locations.background): la crew la ve en el radar, pero no cuenta como "live" (pantalla abierta), así que
// sale como Reachable. Mientras alguien de la crew la está localizando (crew_finder_searching), el intervalo baja a
// ~4 s para que los tokens nuevos lleguen rápido.
//
// Desde la tercera etapa (sin migración) el aviso también puede traer las claves del Bluetooth directo
// (CrewFinderBackgroundNearby): con el teléfono bloqueado la app sigue anunciándose y buscando a la crew por Bluetooth y
// se pasan los tokens UWB sin servidor, también sin datos en la fiesta.
const (
	// CrewFinderBackgroundWindow: alguien que avisó desde segundo plano hace menos que esto se puede localizar
	// ("reachable"); también es lo que vive un token mandado desde segundo plano.
	CrewFinderBackgroundWindow = 90 * time.Second
	// CrewFinderSearchingWindow: cuánto dura "te está buscando" sin que la pantalla de quien busca lo renueve.
	CrewFinderSearchingWindow = 30 * time.Second
	// Cada cuánto vuelve a avisar la app: normal, mientras alguien la busca y fuera de una fiesta (o sin el sí).
	CrewFinderBackgroundPoll     = 30 * time.Second
	CrewFinderBackgroundFastPoll = 4 * time.Second
	CrewFinderBackgroundIdlePoll = 10 * time.Minute
	// CrewFinderBackgroundMaxPeers: con cuántas personas arma sesiones UWB un teléfono (las que buscan primero).
	CrewFinderBackgroundMaxPeers = 8
	// CrewFinderNearbyMaxPeers: de cuántas personas de tus crews van las claves del Bluetooth directo en el aviso.
	CrewFinderNearbyMaxPeers = 64
)

// CrewFinderBackgroundNearby: las claves del Bluetooth directo para el teléfono bloqueado (tercera etapa, dic 2026).
// Van solo si la app las pide ("nearby": true, como mucho cada ~10 min) y solo con Active: la app las guarda y sigue
// pasándose tokens UWB por Bluetooth con la crew aunque en la fiesta no haya datos. Peers son quienes te pueden
// buscar: integrantes de tus crews con "compartir en las fiestas" que tienen activado lo mismo en esa crew o comparten
// su ubicación ahora, nunca con un bloqueo.
type CrewFinderBackgroundNearby struct {
	Keys  []CrewFinderNearbyKey      `json:"keys"`
	Peers []CrewFinderNearbyPeerKeys `json:"peers"`
}

// CrewFinderNearbyPeerKeys: con qué claves se identifica una persona de tus crews por Bluetooth.
type CrewFinderNearbyPeerKeys struct {
	UserID string                `json:"userId"`
	Keys   []CrewFinderNearbyKey `json:"keys"`
}

// CrewFinderBackgroundPeer: alguien de tus crews con "compartir en las fiestas" que se puede localizar ahora.
type CrewFinderBackgroundPeer struct {
	UserID string `json:"userId"`
	Name   string `json:"name"`
	// CrewID: una crew que comparten (si comparten varias, la primera).
	CrewID string `json:"crewId"`
	// UWBToken: el token que esta persona generó para vos (base64).
	UWBToken *string `json:"uwbToken"`
	// Live: tiene la pantalla de búsqueda abierta (o abrió la app hace menos de un minuto).
	Live bool `json:"live"`
	// SearchingYou: te está localizando ahora en su pantalla.
	SearchingYou bool `json:"searchingYou"`
}

// CrewFinderBackgroundState es la respuesta de POST /v1/finder/background.
type CrewFinderBackgroundState struct {
	// Active: hay una fiesta con "voy" en la ventana y al menos una crew con "compartir en las fiestas".
	Active bool `json:"active"`
	// Until: hasta cuándo sigue (fin de la fiesta + CrewFinderPartyTail). Null si no está activa.
	Until *time.Time `json:"until"`
	// LocationSaved: se guardó la lectura de GPS que vino en el pedido (en al menos una crew).
	LocationSaved bool `json:"locationSaved"`
	// NextPollMs: cada cuánto volver a avisar.
	NextPollMs int64                      `json:"nextPollMs"`
	Peers      []CrewFinderBackgroundPeer `json:"peers"`
	// Nearby: las claves del Bluetooth directo, solo si se pidieron (ver CrewFinderBackgroundNearby).
	Nearby   *CrewFinderBackgroundNearby `json:"nearby,omitempty"`
	ServerAt time.Time                   `json:"serverTime"`
}
