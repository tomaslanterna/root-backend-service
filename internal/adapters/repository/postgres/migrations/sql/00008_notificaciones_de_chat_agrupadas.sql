-- Notificaciones de chat agrupadas por conversación (como Instagram/WhatsApp).
-- Antes cada mensaje de un chat creaba una fila en el centro de notificaciones: 500 mensajes de una crew
-- tapaban todo lo demás (el centro muestra las últimas 30). Ahora hay UNA fila por persona y chat
-- (dedupe_key 'chat:<chat_id>'): cada mensaje nuevo la actualiza (título, último mensaje, contador en
-- data.count) y la sube arriba (created_at = NOW()). Si ya estaba leída, el contador vuelve a 1.
-- En una crew el título es el nombre de la crew y el cuerpo "Quien: mensaje". El push sigue igual
-- (push_jobs, un aviso por mensaje que iOS/Android apilan por chat).
-- Leer el chat marca su notificación como leída (messageRepository.MarkMessagesRead/AcknowledgeMessages).

-- +goose Up
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION root_push_message_enqueue() RETURNS trigger AS $$
 DECLARE
  v_crew TEXT;
  v_sender TEXT;
  v_preview TEXT;
 BEGIN
  IF NEW.type IN ('text','image') THEN
   INSERT INTO push_jobs(device_id,user_id,token,message_id)
   SELECT d.id,d.user_id,d.token,NEW.id FROM push_devices d
   JOIN chat_participants cp ON cp.user_id=d.user_id AND cp.chat_id=NEW.chat_id
   WHERE d.user_id<>NEW.sender_id ON CONFLICT DO NOTHING;

   SELECT NULLIF(TRIM(s.name),'') INTO v_crew FROM squads s WHERE s.chat_room_id=NEW.chat_id ORDER BY s.id LIMIT 1;
   SELECT COALESCE(NULLIF(TRIM(u.name),''),NULLIF(TRIM(u.username),'')) INTO v_sender FROM users u WHERE u.id=NEW.sender_id;
   v_preview := CASE WHEN NEW.type='image' THEN '📷 Envió una foto'
    ELSE COALESCE(NULLIF(TRIM(NEW.content),''),'Tenés un mensaje nuevo.') END;

   INSERT INTO notifications(id,user_id,type,category,title,body,data,dedupe_key,scheduled_at,created_at)
   SELECT gen_random_uuid(),cp.user_id,'chat.message','messages',
    LEFT(COALESCE(v_crew,v_sender,'Nuevo mensaje'),120),
    LEFT(CASE WHEN v_crew IS NOT NULL THEN COALESCE(v_sender,'Alguien')||': '||v_preview ELSE v_preview END,400),
    jsonb_build_object('chat_id',NEW.chat_id::text,'message_id',NEW.id::text,'count','1',
     'chat_kind',CASE WHEN v_crew IS NOT NULL THEN 'crew' ELSE 'chat' END),
    'chat:'||NEW.chat_id::text,NOW(),NOW()
   FROM chat_participants cp
   WHERE cp.chat_id=NEW.chat_id AND cp.user_id<>NEW.sender_id
   ON CONFLICT (user_id,dedupe_key) WHERE dedupe_key IS NOT NULL DO UPDATE SET
    title=EXCLUDED.title,
    body=EXCLUDED.body,
    data=EXCLUDED.data||jsonb_build_object('count',
     CASE WHEN notifications.read_at IS NULL
      THEN (COALESCE(NULLIF(notifications.data->>'count',''),'1')::int+1)::text ELSE '1' END),
    read_at=NULL,
    scheduled_at=NOW(),
    created_at=NOW();
  END IF;
  RETURN NEW;
 END; $$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- Las filas viejas (una por mensaje) se juntan en una por persona y chat: queda la más nueva, con el
-- contador de las que seguían sin leer, y se borran las demás.
WITH ranked AS (
 SELECT id,user_id,data->>'chat_id' AS chat_id,read_at,
  ROW_NUMBER() OVER (PARTITION BY user_id,data->>'chat_id' ORDER BY created_at DESC,id) AS rn,
  COUNT(*) FILTER (WHERE read_at IS NULL) OVER (PARTITION BY user_id,data->>'chat_id') AS unread
 FROM notifications
 WHERE type='chat.message' AND data->>'chat_id' IS NOT NULL
), keep AS (
 UPDATE notifications n SET dedupe_key='chat:'||r.chat_id,
  data=n.data||jsonb_build_object('count',GREATEST(r.unread,1)::text)
 FROM ranked r WHERE n.id=r.id AND r.rn=1
 RETURNING n.id
)
DELETE FROM notifications n USING ranked r
WHERE n.id=r.id AND r.rn>1 AND NOT EXISTS (SELECT 1 FROM keep WHERE keep.id=n.id);

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION root_push_message_enqueue() RETURNS trigger AS $$
 BEGIN
  IF NEW.type IN ('text','image') THEN
   INSERT INTO push_jobs(device_id,user_id,token,message_id)
   SELECT d.id,d.user_id,d.token,NEW.id FROM push_devices d
   JOIN chat_participants cp ON cp.user_id=d.user_id AND cp.chat_id=NEW.chat_id
   WHERE d.user_id<>NEW.sender_id ON CONFLICT DO NOTHING;
   INSERT INTO notifications(id,user_id,type,category,title,body,data,dedupe_key,scheduled_at)
   SELECT gen_random_uuid(),cp.user_id,'chat.message','messages',
    COALESCE(NULLIF(TRIM(sender.name),''),NULLIF(TRIM(sender.username),''),'Nuevo mensaje'),
    CASE WHEN NEW.type='image' THEN '📷 Envió una foto' ELSE LEFT(COALESCE(NULLIF(TRIM(NEW.content),''),'Tenés un mensaje nuevo.'),500) END,
    jsonb_build_object('chat_id',NEW.chat_id::text,'message_id',NEW.id::text),
    'chat.message:'||NEW.id::text||':'||cp.user_id::text,NOW()
   FROM chat_participants cp LEFT JOIN users sender ON sender.id=NEW.sender_id
   WHERE cp.chat_id=NEW.chat_id AND cp.user_id<>NEW.sender_id ON CONFLICT DO NOTHING;
  END IF;
  RETURN NEW;
 END; $$ LANGUAGE plpgsql;
-- +goose StatementEnd
