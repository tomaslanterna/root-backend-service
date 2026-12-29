-- Lugares (venues), dic 2026. Un lugar tiene un solo punto confirmado y sus eventos lo copian: antes cada evento traía
-- sus coordenadas (de la ticketera, del CSV o de OpenStreetMap) y el mismo sitio quedaba con puntos distintos. Cipriani
-- estaba a 1,3 km del real y nadie que llegaba quedaba registrado.
--
-- venues.verified_at dice si el punto está confirmado. SOLO un lugar verificado cambia eventos. events guarda venue_id y
-- además la copia (location, department, city, latitude, longitude, radio): listados, geocerca y pasos la leen de ahí.
--   * Evento nuevo: events_set_venue busca el lugar por nombre (venue_aliases). Verificado: copia sus datos. Si no existe,
--     lo crea sin verificar con el punto que trajo el evento, para revisarlo.
--   * Cambia un lugar verificado (o se verifica): se actualizan sus eventos en curso y próximos, nunca los pasados.
--   * Alias nuevo: los eventos sin lugar con ese nombre quedan unidos.
-- Los eventos de prueba (test_only) no participan: su punto puede ser la casa de alguien. Uso a mano: ver VENUES.md.

-- +goose Up
CREATE TABLE venues (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL CHECK (BTRIM(name) <> '' AND LENGTH(name) <= 255),
    country TEXT NOT NULL CHECK (country IN ('UY', 'AR')),
    department TEXT CHECK (BTRIM(department) <> ''),
    city TEXT CHECK (BTRIM(city) <> ''),
    address TEXT CHECK (BTRIM(address) <> ''),
    latitude NUMERIC(10, 8) CHECK (latitude BETWEEN -90 AND 90),
    longitude NUMERIC(11, 8) CHECK (longitude BETWEEN -180 AND 180),
    geofence_radius_meters INTEGER CHECK (geofence_radius_meters BETWEEN 50 AND 5000),
    verified_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT venues_point_check CHECK ((latitude IS NULL) = (longitude IS NULL)),
    CONSTRAINT venues_verified_check CHECK (verified_at IS NULL OR latitude IS NOT NULL),
    CONSTRAINT venues_id_country_key UNIQUE (id, country)
);

CREATE TABLE venue_aliases (
    country TEXT NOT NULL,
    alias TEXT NOT NULL CHECK (alias <> ''),
    venue_id UUID NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (country, alias),
    FOREIGN KEY (venue_id, country) REFERENCES venues (id, country) ON UPDATE CASCADE ON DELETE CASCADE
);
CREATE INDEX venue_aliases_venue_idx ON venue_aliases (venue_id);

ALTER TABLE events ADD COLUMN venue_id UUID REFERENCES venues (id) ON DELETE SET NULL;
CREATE INDEX events_venue_idx ON events (venue_id) WHERE venue_id IS NOT NULL;

-- Clave de un nombre: minúsculas, sin acentos ni signos. Igual que normalize() del importador (eventimport/text.go).
-- +goose StatementBegin
CREATE FUNCTION root_venue_key(input TEXT) RETURNS TEXT LANGUAGE sql IMMUTABLE AS $fn$
    SELECT BTRIM(regexp_replace(
        translate(LOWER(COALESCE(input, '')), 'áàäâãåéèëêíìïîóòöôõúùüûñçý', 'aaaaaaeeeeiiiiooooouuuuncy'),
        '[^a-z0-9]+', ' ', 'g'))
$fn$;
-- +goose StatementEnd

-- Dos zonas son la misma si coinciden o falta alguna. En events "Maldonado" se guarda como "Punta del Este".
-- +goose StatementBegin
CREATE FUNCTION root_same_zone(a TEXT, b TEXT) RETURNS BOOLEAN LANGUAGE sql IMMUTABLE AS $fn$
    SELECT root_venue_key(a) = '' OR root_venue_key(b) = ''
        OR REPLACE(root_venue_key(a), 'maldonado', 'punta del este') = REPLACE(root_venue_key(b), 'maldonado', 'punta del este')
$fn$;
-- +goose StatementEnd

-- Nombres que no son un lugar: "TBC", "Secret location", "A confirmar" o solo una localidad. No crean un lugar.
-- +goose StatementBegin
CREATE FUNCTION root_venue_unconfirmed(key TEXT) RETURNS BOOLEAN LANGUAGE sql IMMUTABLE AS $fn$
    SELECT key = ''
        OR key ~ '(^| )(tba|tbc|tbd|secret|secreta|secreto|proximamente|to be (confirmed|announced)|(a|por) (confirmar|definir|anunciar))( |$)'
        OR key IN ('uruguay', 'argentina', 'montevideo', 'canelones', 'maldonado', 'rocha', 'colonia', 'punta del este', 'pde',
            'la barra', 'manantiales', 'jose ignacio', 'piriapolis', 'punta ballena', 'san carlos', 'la juanita', 'el chorro',
            'carrasco', 'pocitos', 'ciudad vieja', 'punta carretas', 'ciudad de la costa', 'atlantida', 'la paloma',
            'la pedrera', 'punta del diablo', 'cabo polonio', 'colonia del sacramento', 'carmelo',
            'buenos aires', 'caba', 'capital federal', 'palermo', 'la plata', 'mar del plata', 'rosario', 'cordoba', 'mendoza',
            'bariloche', 'pinamar', 'villa gesell', 'carilo', 'salta', 'tucuman', 'neuquen')
$fn$;
-- +goose StatementEnd

-- Un evento en curso o próximo. date es la hora local sin zona y, sin end_date, dura 7 h (domain.EventDefaultDuration).
-- +goose StatementBegin
CREATE FUNCTION root_event_not_over(p_date TIMESTAMP, p_end TIMESTAMPTZ) RETURNS BOOLEAN LANGUAGE sql STABLE AS $fn$
    SELECT (NOW() AT TIME ZONE 'America/Montevideo') <= CASE
        WHEN p_end IS NOT NULL AND (p_end AT TIME ZONE 'UTC') > p_date THEN (p_end AT TIME ZONE 'UTC')
        ELSE p_date + INTERVAL '7 hours'
    END
$fn$;
-- +goose StatementEnd

-- Copia un lugar verificado a sus eventos en curso y próximos (o solo a p_events). El radio solo pisa el valor por
-- defecto (700 m): uno puesto a mano en el evento queda.
-- +goose StatementBegin
CREATE FUNCTION root_apply_venue(p_venue UUID, p_events UUID[] DEFAULT NULL) RETURNS INTEGER LANGUAGE plpgsql AS $fn$
DECLARE
    n INTEGER;
BEGIN
    UPDATE events e SET
        location = v.name,
        department = COALESCE(v.department, e.department),
        city = COALESCE(v.city, e.city),
        latitude = v.latitude,
        longitude = v.longitude,
        geofence_radius_meters = CASE WHEN COALESCE(e.geofence_radius_meters, 700) = 700
            THEN COALESCE(v.geofence_radius_meters, e.geofence_radius_meters) ELSE e.geofence_radius_meters END
    FROM venues v
    WHERE v.id = p_venue AND v.verified_at IS NOT NULL AND e.venue_id = v.id
      AND (p_events IS NULL OR e.id = ANY(p_events))
      AND NOT e.test_only AND root_event_not_over(e.date, e.end_date);
    GET DIAGNOSTICS n = ROW_COUNT;
    RETURN n;
END
$fn$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION root_events_set_venue() RETURNS TRIGGER LANGUAGE plpgsql AS $fn$
DECLARE
    v venues%ROWTYPE;
    v_key TEXT := root_venue_key(NEW.location);
    v_country TEXT := COALESCE(NULLIF(UPPER(BTRIM(NEW.country)), ''), 'UY');
    -- Un punto incompleto o imposible no frena el alta del evento: el lugar se crea sin él.
    has_point BOOLEAN := COALESCE(NEW.latitude BETWEEN -90 AND 90 AND NEW.longitude BETWEEN -180 AND 180, FALSE);
BEGIN
    IF COALESCE(NEW.test_only, FALSE) THEN
        RETURN NEW;
    END IF;
    IF NEW.venue_id IS NOT NULL THEN
        SELECT * INTO v FROM venues WHERE id = NEW.venue_id;
    ELSIF v_country IN ('UY', 'AR') AND NOT root_venue_unconfirmed(v_key) THEN
        SELECT ve.* INTO v FROM venue_aliases a JOIN venues ve ON ve.id = a.venue_id WHERE a.country = v_country AND a.alias = v_key;
        IF NOT FOUND THEN
            -- Dos altas a la vez en un lugar nuevo no lo crean dos veces.
            PERFORM pg_advisory_xact_lock(hashtext('root_venues'));
            SELECT ve.* INTO v FROM venue_aliases a JOIN venues ve ON ve.id = a.venue_id WHERE a.country = v_country AND a.alias = v_key;
        END IF;
        IF v.id IS NULL THEN
            INSERT INTO venues (name, country, department, city, latitude, longitude)
            VALUES (BTRIM(NEW.location), v_country, NULLIF(BTRIM(NEW.department), ''), NULLIF(BTRIM(NEW.city), ''),
                CASE WHEN has_point THEN NEW.latitude END, CASE WHEN has_point THEN NEW.longitude END)
            RETURNING * INTO v;
        ELSIF NOT root_same_zone(NEW.department, v.department) THEN
            RETURN NEW; -- otro lugar con el mismo nombre en otra zona
        END IF;
    END IF;
    IF v.id IS NULL THEN
        RETURN NEW;
    END IF;
    NEW.venue_id := v.id;
    IF v.verified_at IS NOT NULL THEN
        NEW.location := v.name;
        NEW.department := COALESCE(v.department, NEW.department);
        NEW.city := COALESCE(v.city, NEW.city);
        NEW.latitude := v.latitude;
        NEW.longitude := v.longitude;
        IF COALESCE(NEW.geofence_radius_meters, 700) = 700 THEN
            NEW.geofence_radius_meters := COALESCE(v.geofence_radius_meters, NEW.geofence_radius_meters);
        END IF;
    END IF;
    RETURN NEW;
END
$fn$;
-- +goose StatementEnd
CREATE TRIGGER events_set_venue BEFORE INSERT ON events FOR EACH ROW EXECUTE FUNCTION root_events_set_venue();

-- El alias se guarda normalizado y con el país de su lugar: se puede cargar 'Narbona Wine Lodge' tal cual.
-- +goose StatementBegin
CREATE FUNCTION root_venue_aliases_normalize() RETURNS TRIGGER LANGUAGE plpgsql AS $fn$
BEGIN
    NEW.alias := root_venue_key(NEW.alias);
    SELECT country INTO NEW.country FROM venues WHERE id = NEW.venue_id;
    RETURN NEW;
END
$fn$;
-- +goose StatementEnd
CREATE TRIGGER venue_aliases_normalize BEFORE INSERT OR UPDATE OF alias, venue_id ON venue_aliases
    FOR EACH ROW EXECUTE FUNCTION root_venue_aliases_normalize();

-- Alias nuevo: une los eventos sin lugar que se llaman así.
-- +goose StatementBegin
CREATE FUNCTION root_venue_aliases_link() RETURNS TRIGGER LANGUAGE plpgsql AS $fn$
DECLARE
    linked UUID[];
BEGIN
    WITH u AS (
        UPDATE events e SET venue_id = NEW.venue_id
        FROM venues v
        WHERE v.id = NEW.venue_id AND e.venue_id IS NULL AND NOT e.test_only
          AND COALESCE(NULLIF(UPPER(BTRIM(e.country)), ''), 'UY') = NEW.country
          AND root_venue_key(e.location) = NEW.alias AND root_same_zone(e.department, v.department)
        RETURNING e.id
    )
    SELECT array_agg(id) INTO linked FROM u;
    IF linked IS NOT NULL THEN
        PERFORM root_apply_venue(NEW.venue_id, linked);
    END IF;
    RETURN NULL;
END
$fn$;
-- +goose StatementEnd
CREATE TRIGGER venue_aliases_link AFTER INSERT ON venue_aliases FOR EACH ROW EXECUTE FUNCTION root_venue_aliases_link();

-- +goose StatementBegin
CREATE FUNCTION root_venues_touch() RETURNS TRIGGER LANGUAGE plpgsql AS $fn$
BEGIN
    NEW.updated_at := NOW();
    RETURN NEW;
END
$fn$;
-- +goose StatementEnd
CREATE TRIGGER venues_touch BEFORE UPDATE ON venues FOR EACH ROW EXECUTE FUNCTION root_venues_touch();

-- El nombre de un lugar es también un alias. Si ya es de otro lugar, falla: hay que unirlos (root_merge_venues).
-- Al verificar un lugar, sus eventos copian todo. Al corregir uno ya verificado, cada dato cambia solo en los eventos que
-- todavía tenían el anterior: lo cambiado a mano en un evento queda.
-- +goose StatementBegin
CREATE FUNCTION root_venues_sync() RETURNS TRIGGER LANGUAGE plpgsql AS $fn$
DECLARE
    v_key TEXT := root_venue_key(NEW.name);
    owner UUID;
BEGIN
    IF TG_OP = 'INSERT' OR NEW.name IS DISTINCT FROM OLD.name THEN
        SELECT venue_id INTO owner FROM venue_aliases WHERE country = NEW.country AND alias = v_key;
        IF owner IS NULL THEN
            INSERT INTO venue_aliases (country, alias, venue_id) VALUES (NEW.country, v_key, NEW.id);
        ELSIF owner <> NEW.id THEN
            RAISE EXCEPTION 'el nombre "%" ya es del lugar %', NEW.name, owner
                USING ERRCODE = 'unique_violation', HINT = 'Usar ese lugar o unirlos con root_merge_venues(desde, hacia).';
        END IF;
    END IF;
    IF TG_OP = 'INSERT' OR NEW.verified_at IS NULL THEN
        RETURN NULL;
    END IF;
    IF OLD.verified_at IS NULL THEN
        PERFORM root_apply_venue(NEW.id);
        RETURN NULL;
    END IF;
    IF (NEW.name, NEW.department, NEW.city, NEW.latitude, NEW.longitude, NEW.geofence_radius_meters)
        IS NOT DISTINCT FROM (OLD.name, OLD.department, OLD.city, OLD.latitude, OLD.longitude, OLD.geofence_radius_meters) THEN
        RETURN NULL;
    END IF;
    UPDATE events e SET
        location = CASE WHEN e.location = OLD.name THEN NEW.name ELSE e.location END,
        department = CASE WHEN OLD.department IS NULL OR e.department = OLD.department THEN COALESCE(NEW.department, e.department) ELSE e.department END,
        city = CASE WHEN OLD.city IS NULL OR e.city = OLD.city THEN COALESCE(NEW.city, e.city) ELSE e.city END,
        latitude = CASE WHEN (e.latitude, e.longitude) IS NOT DISTINCT FROM (OLD.latitude, OLD.longitude) THEN NEW.latitude ELSE e.latitude END,
        longitude = CASE WHEN (e.latitude, e.longitude) IS NOT DISTINCT FROM (OLD.latitude, OLD.longitude) THEN NEW.longitude ELSE e.longitude END,
        geofence_radius_meters = CASE WHEN COALESCE(e.geofence_radius_meters, 700) = COALESCE(OLD.geofence_radius_meters, 700)
            THEN COALESCE(NEW.geofence_radius_meters, 700) ELSE e.geofence_radius_meters END
    WHERE e.venue_id = NEW.id AND NOT e.test_only AND root_event_not_over(e.date, e.end_date);
    RETURN NULL;
END
$fn$;
-- +goose StatementEnd
CREATE TRIGGER venues_sync AFTER INSERT OR UPDATE ON venues FOR EACH ROW EXECUTE FUNCTION root_venues_sync();

-- Une dos lugares que son el mismo: p_into se queda con los alias y los eventos de p_from, que se borra. Devuelve cuántos
-- eventos pasaron.
-- +goose StatementBegin
CREATE FUNCTION root_merge_venues(p_from UUID, p_into UUID) RETURNS INTEGER LANGUAGE plpgsql AS $fn$
DECLARE
    moved UUID[];
BEGIN
    IF p_from = p_into OR (SELECT COUNT(DISTINCT id) FROM venues WHERE id IN (p_from, p_into)) <> 2
        OR (SELECT COUNT(DISTINCT country) FROM venues WHERE id IN (p_from, p_into)) <> 1 THEN
        RAISE EXCEPTION 'root_merge_venues: hacen falta dos lugares distintos del mismo país';
    END IF;
    UPDATE venue_aliases SET venue_id = p_into WHERE venue_id = p_from;
    WITH u AS (UPDATE events SET venue_id = p_into WHERE venue_id = p_from RETURNING id)
    SELECT COALESCE(array_agg(id), '{}') INTO moved FROM u;
    DELETE FROM venues WHERE id = p_from;
    PERFORM root_apply_venue(p_into, moved);
    RETURN CARDINALITY(moved);
END
$fn$;
-- +goose StatementEnd

-- Primer lugar verificado: el punto lo pasó el dueño del proyecto el 29/12/2026.
INSERT INTO venues (name, country, department, city, latitude, longitude, verified_at)
VALUES ('Cipriani', 'UY', 'Punta del Este', 'Punta del Este', -34.9429949, -54.9168433, NOW());

-- +goose Down
DROP TRIGGER IF EXISTS events_set_venue ON events;
DROP INDEX IF EXISTS events_venue_idx;
ALTER TABLE events DROP COLUMN IF EXISTS venue_id;
DROP TABLE IF EXISTS venue_aliases;
DROP TABLE IF EXISTS venues;
DROP FUNCTION IF EXISTS root_merge_venues(UUID, UUID);
DROP FUNCTION IF EXISTS root_venues_sync();
DROP FUNCTION IF EXISTS root_venues_touch();
DROP FUNCTION IF EXISTS root_venue_aliases_link();
DROP FUNCTION IF EXISTS root_venue_aliases_normalize();
DROP FUNCTION IF EXISTS root_events_set_venue();
DROP FUNCTION IF EXISTS root_apply_venue(UUID, UUID[]);
DROP FUNCTION IF EXISTS root_event_not_over(TIMESTAMP, TIMESTAMPTZ);
DROP FUNCTION IF EXISTS root_venue_unconfirmed(TEXT);
DROP FUNCTION IF EXISTS root_same_zone(TEXT, TEXT);
DROP FUNCTION IF EXISTS root_venue_key(TEXT);
