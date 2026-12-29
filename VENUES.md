# Lugares (venues)

Cada lugar tiene un solo punto confirmado y sus eventos lo copian. Así, corregir un lugar una vez arregla el detalle, los
listados y la geocerca (llegada y pasos) de sus eventos en curso y próximos. Migración 00025.

## Tablas

- **`venues`**: `name` (el que se muestra), `country` (UY o AR), `department` (la zona del filtro de la app: Maldonado es
  "Punta del Este"), `city`, `address`, `latitude`, `longitude`, `geofence_radius_meters` (vacío = 700 m) y `verified_at`.
- **`venue_aliases`**: las formas de escribir cada lugar, una sola vez por país. El nombre del lugar ya es un alias. Se
  guardan normalizados (sin mayúsculas, acentos ni signos); se pueden cargar tal cual.
- **`events.venue_id`**: el lugar del evento, si tiene.

`events` guarda además la copia de los datos. Las consultas leen `events`, nunca `venues`: la API responde igual que antes.

## Reglas (triggers de la base)

- **Evento nuevo**, por cualquier camino (importador, CSV, "Mandanos tu evento", SQL): se busca el lugar por nombre y país.
  - Verificado: copia nombre, zona, ciudad, punto y radio.
  - Existe sin verificar: solo queda unido.
  - No existe: se crea sin verificar, con el punto que trajo el evento.
  - El mismo nombre en otra zona es otro lugar: el evento queda sin unir.
  - "TBC", "Secret location" o solo una localidad ("La Barra") no crean un lugar (`root_venue_unconfirmed`).
- **Verificar un lugar:** sus eventos en curso y próximos copian todos los datos. El radio solo cambia si era 700.
- **Corregir un lugar verificado:** cada dato cambia solo en los eventos que tenían el anterior. Lo cambiado a mano queda.
- **Los eventos pasados** no cambian nunca. **Los de prueba** (`test_only`) no participan.
- **Editar a mano `events.location`** no busca de nuevo el lugar: hay que cambiar también `venue_id`.

El importador usa el lugar verificado antes que las coordenadas de la ticketera (`Importer.locate`).

## Uso (por SQL)

Lugares sin verificar con eventos próximos, para revisar:

```sql
SELECT v.id, v.name, v.country, v.department, v.latitude, v.longitude, COUNT(*) AS eventos, MIN(e.date) AS primero
FROM venues v JOIN events e ON e.venue_id = v.id
WHERE v.verified_at IS NULL AND root_event_not_over(e.date, e.end_date)
GROUP BY v.id ORDER BY primero;
```

Cargar uno ya confirmado (une los eventos que se llaman así):

```sql
INSERT INTO venues (name, country, department, city, latitude, longitude, verified_at)
VALUES ('Cipriani', 'UY', 'Punta del Este', 'Punta del Este', -34.9429949, -54.9168433, NOW());
```

Verificar uno que ya existe, sumar otra forma de escribirlo y unir dos que son el mismo (queda el segundo):

```sql
UPDATE venues SET latitude = …, longitude = …, verified_at = NOW() WHERE id = '…';
INSERT INTO venue_aliases (venue_id, alias) VALUES ('…', 'Narbona Wine Lodge');
SELECT root_merge_venues('<repetido>', '<el que queda>');
```

Los eventos anteriores a la migración no tienen lugar hasta que se carga el suyo.

## Tests

`SECURITY_TEST_DATABASE_URL=postgres://... go test ./internal/adapters/repository/postgres -run TestVenues -v`
