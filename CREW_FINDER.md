# Buscar a la crew en la fiesta

Pantalla `/crews/[id]/find` de la app. Dos etapas:

1. **Lejos, GPS.** Cada integrante que abre la pantalla comparte su ubicación; la app dibuja un radar y una flecha
   (rumbo menos brújula). Precisión de 5 a 15 m al aire libre, peor bajo techo.
2. **Cerca, Ultra Wideband (Nearby Interaction de iOS).** Entre dos iPhone 11 o posteriores con la pantalla abierta a
   la vez: distancia al centímetro y dirección. Alcance real de unos 10 a 30 m con línea de vista. En iPhone 14 y
   posteriores la dirección entre dos iPhone suele necesitar la cámara (ARKit, `isCameraAssistanceEnabled`); la app
   la usa solo del lado de quien busca. Cada par intercambia un *discovery token* que el backend solo pasa de mano.

## Privacidad

- Compartir es explícito: la app lo explica y pide un toque antes del primer `PUT`.
- Solo integrantes de la misma crew (`squad_members`), y solo ven ubicaciones y tokens quienes **también** comparten.
- Nunca entre personas con un bloqueo en cualquier sentido (`user_blocks`).
- Solo con la pantalla abierta (nunca en segundo plano). La última ubicación se sigue viendo 30 min
  (`domain.CrewFinderLocationTTL`) o hasta `DELETE`.

## Endpoints (sesión obligatoria; 404 `crew_not_found` si no sos de la crew)

### `GET /v1/crews/{id}/finder`

Estado sin compartir: quién comparte, sin ubicaciones ni tokens si vos no compartís.

### `PUT /v1/crews/{id}/finder`

La pantalla lo llama cada ~4 s. Empieza o renueva lo que compartís y devuelve el estado (una sola request).

```json
{"lat": -34.9, "lng": -56.16, "accuracy": 6, "observedAt": "2026-12-15T02:10:00Z",
 "uwb": [{"userId": "<uuid>", "token": "<base64>"}]}
```

- Sin `lat`/`lng`/`accuracy` solo renueva (adentro sin GPS). Van los tres juntos.
- `accuracy` > 250 m se ignora (no es error). Coordenadas imposibles o `observedAt` de más de 10 min o en el futuro: 400.
- `uwb`: el token que este teléfono generó para cada amigo (máx. 16, base64, ≤ 4096). Para alguien que no es de la
  crew se ignora. Un token que no se reenvía en 30 s deja de entregarse (`CrewFinderUWBTokenTTL`).

Respuesta (también de `GET`):

```json
{"crewId": "...", "sharing": true, "autoShare": false, "serverTime": "...",
 "members": [{"userId", "name", "username", "avatarUrl", "sharing": true, "live": true,
   "location": {"lat", "lng", "accuracy", "at"} | null,
   "uwbToken": "<base64 que esa persona generó para vos>" | null,
   "lastSeenAt": "..." | null, "autoShare": false}]}
```

`live` = mandó algo hace menos de un minuto (tiene la pantalla abierta). Primero quienes comparten, del más reciente.

### `DELETE /v1/crews/{id}/finder` → 204

Deja de compartir: borra tu ubicación y los tokens tuyos y para vos en esa crew.

### `POST /v1/crews/{id}/finder/ping` `{"userId"}` → 202

Push "X te está buscando" (`crew.finder_ping`, categoría `crews`, `data.crew_id` y `data.user_id` de quien busca; la app
abre `/crews/{crew_id}/find?u={user_id}`). Como mucho uno por persona cada 3 min (`dedupe_key` por ventana). 404
`member_not_found` si la otra persona no está en la crew o hay un bloqueo; 400 si sos vos.

### Compartir en las fiestas (migración 00011)

En la fiesta nadie anda con el celular en la mano, así que se puede dar el permiso antes: quien activa "Compartir mi
ubicación con la crew durante las fiestas" en una crew comparte su ubicación con ella **cada vez que abre la app**
durante una fiesta con "voy", sin entrar a la pantalla de búsqueda.

- `PUT /v1/crews/{id}/finder/auto` `{"enabled": true|false}` → el estado (con `autoShare`). Apagarlo borra en el acto
  la ubicación y los tokens que tenías en esa crew. Tabla `crew_finder_auto_share`.
- `POST /v1/finder/auto-share` `{"lat","lng","accuracy","observedAt"}` → `{"crews": n}`. La app lo manda al abrirse,
  al volver a primer plano y cada ~2 min con la app abierta. Guarda la lectura (mismas reglas que el `PUT`, sin `uwb`)
  en cada crew con el interruptor prendido, **solo** si tenés una fiesta con "voy" desde 2 h antes del inicio (el
  viaje, `CrewFinderPartyLead`) hasta 1 h después del fin (`CrewFinderPartyTail`). Si no, `{"crews": 0}`. Sin
  ubicación, 400; `accuracy` > 250 m se ignora (`0`).
- **Un solo sí para todas las crews (migración 00013, dic 2026):** `GET /v1/finder/auto-share` → `{"enabled"}` y
  `PUT /v1/finder/auto-share` `{"enabled": true|false}` → `{"enabled"}`. Prendido, comparte en todas tus crews, también
  las que se sumen después (`crew_finder_auto_share_all`); apagar una crew a mano con `PUT .../finder/auto` la deja
  afuera (`crew_finder_auto_share_optout`) y volver a prenderla saca esa marca. Apagar el global borra todo: la marca,
  las crews sueltas, las excepciones, las ubicaciones y los tokens. Una crew comparte si tiene su fila propia o si está
  el global sin excepción (`crewFinderAutoSQL`). El `POST` y las reglas de la fiesta no cambian.
- Esa ubicación cuenta como compartir: se ve 30 min y te deja ver la de los demás (reciprocidad).
- Nunca en segundo plano ni con permiso "Siempre" (Apple rechazó la app por eso): con la app cerrada no se actualiza.

## Código

`domain/crew_finder.go`, `ports/crew_finder.go`, `services/crew_finder_service.go`,
`postgres/crew_finder_repository.go`, `handlers/crew_finder_handler.go`, migraciones `00010_buscar_a_la_crew.sql` y `00011_compartir_en_fiestas.sql`.
Lo vencido se borra en cada `PUT` de la crew (sin job aparte).

Tests: `crew_finder_service_test.go`, `crew_finder_handler_test.go` y opt-in
`CREW_FINDER_TEST_DATABASE_URL=... go test ./internal/adapters/repository/postgres -run TestCrewFinderPostgres`.

App: `src/hooks/useCrewFinder.ts`, `src/lib/crewFinder.ts`, `src/lib/rootFinder.ts` y el plugin nativo
`ios/App/App/RootFinder.swift` (root-web-app).
