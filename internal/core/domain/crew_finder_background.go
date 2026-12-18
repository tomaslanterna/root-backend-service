package domain

import "time"

// "Buscar a la crew" con el teléfono bloqueado (POST /v1/finder/background, migración 00014).
//
// En iOS 18.4+ una sesión UWB (Nearby Interaction) sigue midiendo en segundo plano si la app tiene una Live Activity
// (la de pasos de la fiesta). La app nativa, durante una fiesta con "voy" y solo con "compartir en las fiestas"
// activado, avisa cada ~30 s que sigue ahí y manda el token UWB que generó para cada integrante. Así quien busca en la
// pantalla abierta la encuentra con precisión aunque la otra persona tenga el teléfono bloqueado en el bolsillo.
//
// No manda ubicación (el GPS en segundo plano es otra etapa): solo dice "estoy" y pasa tokens. Mientras alguien de la
// crew la está localizando (crew_finder_searching), el intervalo baja a ~4 s para que los tokens nuevos lleguen rápido.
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
)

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
	// NextPollMs: cada cuánto volver a avisar.
	NextPollMs int64                      `json:"nextPollMs"`
	Peers      []CrewFinderBackgroundPeer `json:"peers"`
	ServerAt   time.Time                  `json:"serverTime"`
}
