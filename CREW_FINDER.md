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
- Con la pantalla abierta, o con la app nativa en una fiesta con "compartir en las fiestas" (también bloqueado, solo
  UWB, ver abajo). La última ubicación se sigue viendo 30 min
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
   "nearbyKeys": [{"day": "2026-12-18", "key": "<base64, 16 bytes>"}, {"day": "2026-12-19", "key": "..."}],
   "lastSeenAt": "..." | null, "autoShare": false}],
 "nearby": {"keys": [{"day": "2026-12-18", "key": "..."}, {"day": "2026-12-19", "key": "..."}]}}
```

`live` = mandó algo hace menos de un minuto (tiene la pantalla abierta). Primero quienes comparten, del más reciente.
`nearby` (tus claves) y `nearbyKeys` (las de cada integrante que comparte o tiene "compartir en las fiestas") vienen
solo si vos compartís: ver "Bluetooth directo".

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
- **Que te sumen no es un sí (migración 00022, dic 2026):** sumar a alguien a una crew no le pide permiso, así que si esa
  persona no sigue a quien la suma, la crew queda como excepción (`added_by_other`) y no recibe su ubicación hasta que la
  active ahí a mano. Volver a prender "todas mis crews" no borra esas excepciones.
- Esa ubicación cuenta como compartir: se ve 30 min y te deja ver la de los demás (reciprocidad).
- Nunca en segundo plano ni con permiso "Siempre" (Apple rechazó la app por eso): con la app cerrada no se actualiza.

## Bluetooth directo (dic 2026)

Con la pantalla abierta, dos iPhone de la misma crew se pasan los tokens UWB por Bluetooth, además de por el `PUT`:
conecta antes (sin esperar el ida y vuelta con el servidor) y sigue andando si en la fiesta se caen los datos. El
backend solo da las claves; no ve nada de lo que pasa por Bluetooth.

- **Claves:** `domain.CrewFinderNearbyKeys`: `HMAC-SHA256(secreto, "nearby|" + userId en minúsculas + "|" + día UTC)`,
  primeros 16 bytes, para hoy y mañana (una fiesta que cruza la medianoche UTC sigue andando sin datos). No se
  guardan. El secreto es `CREW_FINDER_NEARBY_SECRET` o, si no está, uno derivado de `JWT_SECRET`
  (`domain.CrewFinderNearbySecret`). Cambiar cualquiera de los dos cambia todas las claves (no rompe nada: la app
  las recibe en cada `PUT`).
- **Quién recibe qué:** las mismas reglas que los tokens. Tus claves y las de cada integrante que comparte o activó
  "compartir en las fiestas" en esa crew (desde la tercera etapa: así se lo reconoce aunque tenga el teléfono
  bloqueado y en la fiesta no haya datos para pedir el estado otra vez), solo si vos compartís; nunca con un bloqueo.
- **Protocolo (`RootFinder.swift`, app):** servicio `D2B12E02-D90E-427E-8A76-99D3916C4245`, con la pantalla abierta y,
  desde la tercera etapa, también con el teléfono bloqueado (ver "Bluetooth directo con el teléfono bloqueado").
  - Etiqueta: `HMAC-SHA256(clave del día, "root-hello" || ventana)` (16 bytes), ventana = segundos Unix / 300 en 8
    bytes big endian. Cambia cada 5 min y sin la clave no dice de quién es.
  - Característica `A28071C6-ED83-4DA6-9BE8-862DB12912EB` (lectura): `0x01 || etiqueta`.
  - Característica `48434997-D069-482F-B8E3-DA663D36971C` (escritura): `0x01 || etiqueta de quien manda || mac ||
    token`, con `mac = HMAC-SHA256(clave de quien manda, "root-offer" || etiqueta leída del otro || token)` (16
    bytes). Va en partes: cada escritura empieza con un byte `1` (primera), `2` (última) o `3` (única).
  - Quien recibe reconoce la etiqueta con las claves de la crew (ventana actual ± 1), verifica la mac y le pasa el
    token a la página como si hubiera llegado del backend. Alguien de afuera de la crew no puede mandar un token
    válido ni saber quién es quién.
  - Respuesta (tercera etapa, dic 2026): característica `3F6FEBCA-38FB-450A-8E9B-9F2351DC7EE6` (notificación). Quien
    escribe se suscribe; cuando su token es válido, quien lo recibe le notifica el suyo con el mismo formato
    (`0x01 || su etiqueta || mac || token`, firmado para la etiqueta de quien escribió), en partes con el mismo byte
    de inicio/fin. Así alcanza con que uno encuentre al otro: quien busca con la pantalla abierta encuentra al que tiene
    el teléfono bloqueado y los dos tokens viajan en esa conexión. Los builds anteriores no la tienen y siguen solo con
    la escritura.

## Con el teléfono bloqueado (migración 00014, dic 2026)

En iOS 18.4+ una sesión UWB sigue en segundo plano si la app tiene una Live Activity (la de pasos de la fiesta). La app
nativa (no la página, que se congela al bloquear) avisa que sigue ahí y pasa sus tokens:

- `POST /v1/finder/background` `{"uwb":[{"userId","token"}]}` → `{"active","until","nextPollMs","peers":[{"userId","name",
  "crewId","uwbToken","live","searchingYou"}],"serverTime"}`. Solo con una fiesta con "voy" en la ventana de "compartir
  en las fiestas" (2 h antes a 1 h después) y alguna crew con ese interruptor; si no, `active:false`, no guarda nada y
  `nextPollMs` de 10 min. Anota a quien llama en `crew_finder_background` y guarda sus tokens con `background=TRUE`
  (viven `CrewFinderBackgroundWindow`, 90 s, en vez de 30 s). `peers`: integrantes de tus crews con el interruptor que
  tienen la pantalla abierta o también avisan desde segundo plano, sin bloqueos, quienes te buscan primero, máx. 8.
  `nextPollMs`: 30 s, o 4 s mientras alguien te busca. Desde la migración 00017 también acepta la ubicación (ver
  "GPS con el teléfono bloqueado").
- `PUT /v1/crews/{id}/finder` acepta `"searching": "<userId>"` (a quién localiza la pantalla; `""` = a nadie, sin el
  campo no cambia). A esa persona le llega `searchingYou` 30 s (`crew_finder_searching`).
- Los integrantes del estado suman `reachable` (no tiene la pantalla abierta pero su app avisó desde segundo plano hace
  menos de 90 s y comparte en las fiestas en esta crew: se la puede localizar por UWB) y `searchingYou`.
- El push `crew.finder_ping` va con `content-available: 1`: además del aviso, despierta la app unos segundos (si no se
  cerró a mano) para que reciba el token de quien busca.
- "Dejar de compartir" y apagar el sí global también borran la búsqueda y el aviso de segundo plano.

## Bluetooth directo con el teléfono bloqueado (tercera etapa, dic 2026, sin migración)

Pedido por Mathi el 20/12. En la misma ventana (fiesta con "voy" y "compartir en las fiestas") la app de iOS sigue
anunciándose y buscando a la crew por Bluetooth con el teléfono bloqueado (modos `bluetooth-central` y
`bluetooth-peripheral`): quien busca con la pantalla abierta se conecta, le escribe su token y recibe el del otro en
la misma conexión (ver "Respuesta" en "Bluetooth directo"), sin esperar el aviso de 30 s ni el push, y también sin
datos.

- `POST /v1/finder/background` acepta `"nearby": true` (la app no tiene claves o son de hace más de ~10 min) y, si está
  `active`, responde además `"nearby": {"keys": [{"day","key"}], "peers": [{"userId", "keys": [{"day","key"}]}]}`: tus
  claves de hoy y mañana UTC y las de quienes te pueden buscar (integrantes de las crews donde tenés el interruptor que
  también lo tienen en esa crew o comparten su ubicación ahora, sin bloqueos, máx. 64, `NearbyPeers`). Sin el campo,
  sin `active` o sin secreto no viene. La consulta extra corre solo cuando se pide.
- La app las guarda (por cuenta, hasta `until`) y prende el Bluetooth en segundo plano con ellas; al volver
  `active:false`, al cerrar sesión o al terminar la ventana las borra y lo apaga.

## GPS con el teléfono bloqueado (migración 00017, dic 2026)

Segunda etapa, aprobada por Mathi el 18/12. Durante la misma ventana (fiesta con "voy", 2 h antes a 1 h después, y
"compartir en las fiestas" activado) la app nativa de iOS sigue leyendo el GPS con el teléfono bloqueado: modo de
segundo plano `location` con el permiso **"Cuando se usa la app"** (iOS muestra el indicador azul), nunca "Siempre".
Arranca solo si la app se abre en la ventana y se corta sola al terminar.

- `POST /v1/finder/background` acepta `"lat","lng","accuracy","observedAt"` (opcionales, van juntos, mismas reglas que
  el `PUT`). La app los manda solo con el teléfono bloqueado o en segundo plano; con la app abierta la ubicación sigue
  yendo por `POST /v1/finder/auto-share` y el `PUT` de la pantalla.
- Se guarda en `crew_finder_locations` de cada crew donde comparte en las fiestas, con `background = TRUE`. El `PUT` y
  `auto-share` la vuelven a `FALSE` (siempre manda el último envío).
- La crew la ve en el radar como cualquier ubicación compartida, pero la persona **no** sale `live` (no tiene la
  pantalla abierta): sale `reachable`, y para las apps en segundo plano tampoco es `live` (no arman sesiones UWB entre
  dos teléfonos bloqueados). Lo mismo dura 30 min visible.
- Una lectura vieja (> 10 min), imprecisa (> 250 m) o incompleta no frena el aviso: se ignora y la respuesta trae
  `"locationSaved": false` (`true` si se guardó en al menos una crew).
- Apagar el interruptor o "Dejar de compartir" la borra como siempre; con `active:false` la app deja de leer el GPS.

## Código

`domain/crew_finder.go`, `ports/crew_finder.go`, `services/crew_finder_service.go`,
`postgres/crew_finder_repository.go`, `postgres/crew_finder_background_repository.go`, `handlers/crew_finder_handler.go`,
migraciones `00010_buscar_a_la_crew.sql`, `00011_compartir_en_fiestas.sql`, `00013_compartir_en_todas_las_crews.sql`,
`00014_buscar_con_el_telefono_bloqueado.sql` y `00017_gps_con_el_telefono_bloqueado.sql`.
Lo vencido se borra en cada `PUT` de la crew (sin job aparte).

Tests: `crew_finder_service_test.go`, `crew_finder_handler_test.go` y opt-in
`CREW_FINDER_TEST_DATABASE_URL=... go test ./internal/adapters/repository/postgres -run TestCrewFinderPostgres`.

App: `src/hooks/useCrewFinder.ts`, `src/lib/crewFinder.ts`, `src/lib/rootFinder.ts` y el plugin nativo
`ios/App/App/RootFinder.swift` (root-web-app).
