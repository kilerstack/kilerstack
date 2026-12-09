-- kilerstack additions to the realtime schema (builtin server only).
--
-- A row in realtime.messages (realtime.send, realtime.broadcast_changes or a
-- direct insert) wakes the builtin server with NOTIFY. The Elixir server reads
-- the same rows through a second replication slot instead; NOTIFY needs no
-- slot, so projects do not compete for a slot name. A payload above ~7 kB, or a
-- binary payload, sends only the key of the row and the server reads the row.
-- The notification is part of the transaction: a rollback (the probe inserts
-- of realtime.authorize) sends nothing.
create or replace function realtime.kilerstack_notify_message() returns trigger
language plpgsql
as $$
declare
  p text;
begin
  if new.extension is distinct from 'broadcast' or coalesce(new.skip_broadcast, false) then
    return null;
  end if;
  p := jsonb_build_object(
    'id', new.id, 'at', new.inserted_at, 'topic', new.topic, 'event', new.event,
    'private', coalesce(new.private, false), 'payload', new.payload)::text;
  if new.binary_payload is not null or octet_length(p) > 7000 then
    p := jsonb_build_object('id', new.id, 'at', new.inserted_at, 'fetch', true)::text;
  end if;
  perform pg_notify('kilerstack_realtime', p);
  return null;
end;
$$;

drop trigger if exists kilerstack_notify_message on realtime.messages;
create trigger kilerstack_notify_message
  after insert on realtime.messages
  for each row execute function realtime.kilerstack_notify_message();
