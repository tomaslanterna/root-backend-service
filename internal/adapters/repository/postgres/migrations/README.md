# Migraciones de base de datos

El esquema de PostgreSQL se aplica con [goose](https://github.com/pressly/goose) al arrancar la API
(`cmd/api`, flag `-initialize-schema`, activo por defecto). Las versiones aplicadas quedan en la tabla
`goose_db_version`. Un advisory lock de Postgres evita que dos instancias migren a la vez: la segunda
espera y después no encuentra nada pendiente.

## Versiones

| Versión | Archivo | Qué hace |
|---|---|---|
| 1 | `baseline.go` | El esquema que antes cada repositorio aplicaba en cada arranque con `InitSchema`, en el mismo orden. Todo es idempotente: en una base que ya lo tenía no cambia nada, solo registra la versión. |
| 2 | `sql/00002_event_rrpps.sql` | Tabla `event_rrpps` (su `InitSchema` nunca se llamaba al arrancar). |
| 3 | `sql/00003_indices_rendimiento.sql` | Índices para el ranking en vivo, comentarios de posts, feed global, posts de un perfil, lista de chats y bloqueos. `CREATE INDEX CONCURRENTLY` fuera de transacción. |
| 7 | `sql/00007_event_submissions_country.sql` | Columna `country` en `event_submissions`: el país que se elige al mandar un evento. |
| 8 | `sql/00008_notificaciones_de_chat_agrupadas.sql` | Notificaciones de chat agrupadas: una fila por persona y chat (`dedupe_key` `chat:<id>`) que cada mensaje actualiza y sube; junta las filas viejas (una por mensaje). |
| 9 | `sql/00009_eventos_de_prueba.sql` | Eventos de prueba ocultos: `events.test_only` (más un índice parcial) y la tabla `event_testers` (quién puede crearlos y verlos; se carga a mano). |
| 10 | `sql/00010_buscar_a_la_crew.sql` | "Buscar a la crew": `crew_finder_locations` (última ubicación que comparte cada integrante) y `crew_finder_uwb_tokens` (tokens de Nearby Interaction entre pares). |
| 11 | `sql/00011_compartir_en_fiestas.sql` | "Compartir en las fiestas": `crew_finder_auto_share` (quién comparte su ubicación con cada crew al abrir la app durante una fiesta con "voy"). |
| 12 | `sql/00012_links_de_rrpp.sql` | Links de RRPP: `rrpp_event_referrals` (qué RRPP trajo cada "voy"; gana el primero) y `rrpp_signup_referrals` (qué RRPP trajo cada cuenta nueva). |
| 15 | `sql/00015_transferencias_mercado_pago.sql` | Reventa con Mercado Pago Split: estados y columnas nuevas en `transfers` (moneda, precio original, cargos, plazos), `payment_accounts` (cuenta de Mercado Pago de cada vendedor, tokens cifrados), `payments`, `refunds`, `payment_webhook_events` y `transfer_disputes`. Solo agrega. |
| 16 | `sql/00016_tope_por_comprobante.sql` | Tope por comprobante en `transfers`: `proof_order_key` (la compra del comprobante) y `proof_quantity` (entradas de la tanda), con el índice `transfers_proof_order_idx`. Solo agrega. |
| 19 | `sql/00019_link_de_entradas_por_rrpp.sql` | Link de entradas por RRPP: `event_rrpps.ticket_url` (nullable, solo `https://` y hasta 2048 caracteres, con un CHECK `NOT VALID`). Solo agrega. |
| 21 | `sql/00021_bio_del_perfil.sql` | Bio del perfil: `users.bio` (nullable, hasta 150 caracteres con un CHECK `NOT VALID`). Solo agrega. |
| 22 | `sql/00022_crews_sin_consentimiento.sql` | `crew_finder_auto_share_optout.added_by_other`: una crew donde te sumó alguien que no seguís queda fuera de "compartir con todas mis crews". Solo agrega. |
| 23 | `sql/00023_clics_a_entradas.sql` | Tabla `event_ticket_clicks`: cada clic al link de entradas (evento, RRPP si vino por uno, fecha y hora; nunca quién). Solo agrega. |
| 25 | `sql/00025_lugares.sql` | Lugares: `venues` y `venue_aliases`, `events.venue_id` y los triggers que copian los datos de un lugar verificado a sus eventos. Carga Cipriani. Ver `VENUES.md`. |
| 26 | `sql/00026_aviso_de_eventos_enviados.sql` | `event_submissions.team_notified_at`: qué eventos enviados ya se avisaron por mail al equipo. Los que estaban en revisión se avisan al desplegar. Solo agrega. |
| 27 | `sql/00027_lecturas_de_pasos.sql` | Tabla `dance_step_reports`: qué leyó cada teléfono (Salud y podómetro) en la puesta al día de pasos de después de la fiesta, con los pasos antes y después. Se borra a los 90 días. Solo agrega. |

Las tablas base (`users`, `events`, `squads`, `chats`, `messages`, `posts`, `communities`, …) se crearon
a mano antes de que el esquema viviera en el código, así que el baseline asume que existen. Para poder
crear una base desde cero hace falta agregar su definición (a partir de un `pg_dump --schema-only`).

## Agregar un cambio de esquema

1. Crear `sql/NNNNN_descripcion.sql` con el número siguiente (cinco dígitos):

   ```sql
   -- +goose Up
   ALTER TABLE users ADD COLUMN IF NOT EXISTS apodo TEXT;

   -- +goose Down
   ALTER TABLE users DROP COLUMN IF EXISTS apodo;
   ```

2. Cada archivo corre una sola vez y dentro de una transacción. Para algo que no puede ir en una
   transacción (por ejemplo `CREATE INDEX CONCURRENTLY`), poner `-- +goose NO TRANSACTION` al principio.
3. No editar una migración que ya llegó a producción ni los `InitSchema` del baseline: hacer una nueva.
4. Recordar las reglas de `AGENTS.md` (por ejemplo, nada de `''` en columnas `JSONB`).

## Probar

```sh
MIGRATIONS_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres/migrations -v
```

Cada test crea un esquema aleatorio con las tablas base, migra y lo borra al terminar. Comprueba que una
base existente no cambia (salvo `event_rrpps`), que una nueva queda igual a una existente y que varias
instancias en paralelo no chocan.
