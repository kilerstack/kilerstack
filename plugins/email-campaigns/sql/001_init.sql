-- Runs as the plugin login with search_path = plugin_email_campaigns.

create table if not exists campaigns (
  id              bigint generated always as identity primary key,
  name            text not null check (length(name) between 1 and 120),
  status          text not null default 'draft' check (status in ('draft', 'sending', 'paused', 'done', 'cancelled')),
  default_locale  text not null default 'en' check (default_locale ~ '^[a-z]{2}$'),
  exclude_premium boolean not null default true,
  tested_hash     text not null default '',   -- content_hash() of the last test mail
  tested_to       text not null default '',
  pause_reason    text not null default '',
  approved_by     text not null default '',
  approved_at     timestamptz,
  finished_at     timestamptz,
  created_at      timestamptz not null default now()
);

create table if not exists texts (
  campaign_id bigint not null references campaigns (id) on delete cascade,
  locale      text not null check (locale ~ '^[a-z]{2}$'),
  subject     text not null check (length(subject) between 1 and 200 and subject !~ '[\r\n]'),
  html        text not null check (length(html) between 1 and 45000),
  primary key (campaign_id, locale)
);

-- One row per user of an approved campaign: the queue and the log. It holds no
-- address. status: queued, sending (claimed), sent, failed (refused), skipped
-- (no longer allowed, or cancelled), unknown (the connection broke after the
-- text went out: it may have arrived, so it is never sent again).
create table if not exists recipients (
  id              bigint generated always as identity primary key,
  campaign_id     bigint not null references campaigns (id) on delete cascade,
  user_id         uuid,
  locale          text not null,
  status          text not null default 'queued' check (status in ('queued', 'sending', 'sent', 'failed', 'skipped', 'unknown')),
  attempts        integer not null default 0,
  next_at         timestamptz not null default now(),
  claimed_at      timestamptz,
  sent_at         timestamptz,
  unsubscribed_at timestamptz,
  error           text not null default '',
  unique (campaign_id, user_id)
);
create index if not exists recipients_due on recipients (id) where status in ('queued', 'sending');
create index if not exists recipients_claimed on recipients (claimed_at) where claimed_at is not null;

-- Addresses that never get a campaign, as a SHA-256 of the lower-case address:
-- the block survives when the account is deleted, the address does not.
create table if not exists blocked (
  email_hash text primary key check (email_hash ~ '^[0-9a-f]{64}$'),
  reason     text not null check (reason in ('bounce', 'complaint', 'request')),
  created_at timestamptz not null default now()
);

-- Signs the unsubscribe links. Made once: an old mail must keep a working link.
create table if not exists link_key (
  id    boolean primary key default true check (id),
  value text not null
);
insert into link_key (value) values (encode(sha256(convert_to(gen_random_uuid()::text || gen_random_uuid()::text, 'utf8')), 'hex'))
  on conflict (id) do nothing;

create or replace function email_hash(p_email text) returns text
language sql immutable set search_path = plugin_email_campaigns, pg_temp as $$
  select encode(sha256(convert_to(lower(trim(p_email)), 'utf8')), 'hex')
$$;

create or replace function consent_key() returns text
language sql stable set search_path = plugin_email_campaigns, pg_temp as $$
  select coalesce(nullif(trim(plugin_email_campaigns.setting('consent_key')), ''), 'marketing_email')
$$;

-- audience: who may get a campaign now. Only an explicit {"granted": true}
-- counts as consent. p_exclude_premium needs the plugin revenuecat-sync; when
-- it is missing or disabled the call fails, so a subscriber never slips through.
create or replace function audience(p_exclude_premium boolean, p_user uuid default null)
returns table (user_id uuid, email text, locale text)
language plpgsql stable set search_path = plugin_email_campaigns, pg_temp as $$
declare
  k text := plugin_email_campaigns.consent_key();
  sql text := $q$
    select u.id, u.email::text, lower(left(coalesce(u.raw_user_meta_data -> $1 ->> 'locale', ''), 2))
      from auth.users u
     where ($2 is null or u.id = $2)
       and u.raw_user_meta_data -> $1 -> 'granted' = 'true'::jsonb
       and coalesce(u.email, '') <> '' and u.email_confirmed_at is not null
       and not coalesce(u.is_anonymous, false) and u.deleted_at is null
       and (u.banned_until is null or u.banned_until < now())
       and not exists (select from plugin_email_campaigns.blocked b where b.email_hash = plugin_email_campaigns.email_hash(u.email))$q$;
begin
  if p_exclude_premium then
    begin
      if to_regprocedure('plugin_revenuecat_sync.is_premium(uuid, text)') is null then
        raise insufficient_privilege;
      end if;
      perform plugin_revenuecat_sync.is_premium('00000000-0000-0000-0000-000000000000'::uuid, null::text);
    exception when insufficient_privilege or invalid_schema_name or undefined_function then
      raise exception 'Leaving out subscribers needs the plugin revenuecat-sync, installed and enabled.' using errcode = 'P0001';
    end;
    sql := sql || ' and not plugin_revenuecat_sync.is_premium(u.id, null::text)';
  end if;
  return query execute sql using k, p_user;
end
$$;

-- content_hash changes with every edit, so an approval needs a test of exactly this text.
create or replace function content_hash(p_id bigint) returns text
language sql stable set search_path = plugin_email_campaigns, pg_temp as $$
  select encode(sha256(convert_to(c.default_locale || coalesce((select jsonb_agg(jsonb_build_array(t.locale, t.subject, t.html) order by t.locale)::text
    from plugin_email_campaigns.texts t where t.campaign_id = c.id), ''), 'utf8')), 'hex')
    from plugin_email_campaigns.campaigns c where c.id = p_id
$$;

-- approve freezes the audience and starts the send. p_expected is the number
-- the person saw and confirmed; another number refuses.
create or replace function approve(p_id bigint, p_expected integer, p_by text) returns integer
language plpgsql set search_path = plugin_email_campaigns, pg_temp as $$
declare
  c plugin_email_campaigns.campaigns;
  n integer;
begin
  select * into c from plugin_email_campaigns.campaigns where id = p_id for update;
  if not found or c.status <> 'draft' then
    raise exception 'Only a draft can be approved.';
  end if;
  if c.tested_hash = '' or c.tested_hash <> plugin_email_campaigns.content_hash(p_id) then
    raise exception 'Send a test mail of this version first.';
  end if;
  if not exists (select from plugin_email_campaigns.texts t where t.campaign_id = p_id and t.locale = c.default_locale) then
    raise exception 'The default language % has no text.', c.default_locale;
  end if;
  insert into plugin_email_campaigns.recipients (campaign_id, user_id, locale)
    select p_id, a.user_id, coalesce((select t.locale from plugin_email_campaigns.texts t where t.campaign_id = p_id and t.locale = a.locale), c.default_locale)
      from plugin_email_campaigns.audience(c.exclude_premium) a;
  get diagnostics n = row_count;
  if n = 0 then
    raise exception 'Nobody may get this campaign.';
  end if;
  if n is distinct from p_expected then
    raise exception 'The audience changed from % to % people. Check it and approve again.', p_expected, n;
  end if;
  update plugin_email_campaigns.campaigns set status = 'sending', approved_by = left(p_by, 120), approved_at = now() where id = p_id;
  return n;
end
$$;

-- due: is there anything to send now? (deliver opens no SMTP connection without it.)
create or replace function due() returns boolean
language sql stable set search_path = plugin_email_campaigns, pg_temp as $$
  select exists (select from plugin_email_campaigns.recipients r join plugin_email_campaigns.campaigns c on c.id = r.campaign_id
                  where r.status = 'queued' and r.next_at <= now() and c.status = 'sending')
     and (select count(*) from plugin_email_campaigns.recipients where claimed_at > now() - interval '24 hours')
         < coalesce(nullif(plugin_email_campaigns.setting('per_day'), '')::numeric, 200)
$$;

-- claim takes the next recipient, after checking consent, blocks and the
-- subscription again. It commits before the mail goes out: a crash leaves the
-- row 'sending', which tidy() turns into 'unknown', never into a second mail.
create or replace function claim()
returns table (id bigint, campaign_id bigint, user_id uuid, email text, attempts integer, locale text, subject text, html text)
language plpgsql set search_path = plugin_email_campaigns, pg_temp as $$
#variable_conflict use_column
declare
  r record;
  mail text;
begin
  perform pg_advisory_xact_lock(hashtext('plugin_email_campaigns.claim'));
  while plugin_email_campaigns.due() loop
    select x.id, x.campaign_id, x.user_id, x.locale, c.exclude_premium into r
      from plugin_email_campaigns.recipients x join plugin_email_campaigns.campaigns c on c.id = x.campaign_id
     where x.status = 'queued' and x.next_at <= now() and c.status = 'sending'
     order by x.id limit 1 for update of x skip locked;
    exit when not found;
    select a.email into mail from plugin_email_campaigns.audience(r.exclude_premium, r.user_id) a;
    if mail is null then
      update plugin_email_campaigns.recipients x set status = 'skipped', error = 'no longer in the audience' where x.id = r.id;
      continue;
    end if;
    return query
      update plugin_email_campaigns.recipients x set status = 'sending', attempts = x.attempts + 1, claimed_at = now(), error = ''
        from plugin_email_campaigns.texts t
       where x.id = r.id and t.campaign_id = r.campaign_id and t.locale = r.locale
      returning x.id, x.campaign_id, x.user_id, mail, x.attempts, t.locale, t.subject, t.html;
    return;
  end loop;
end
$$;

-- tidy: rows of a run that died, and campaigns with nothing left to send.
create or replace function tidy() returns void
language sql set search_path = plugin_email_campaigns, pg_temp as $$
  update plugin_email_campaigns.recipients set status = 'unknown', error = 'the run stopped before the server answered'
   where status = 'sending' and claimed_at < now() - interval '10 minutes';
  update plugin_email_campaigns.campaigns c set status = 'done', finished_at = now()
   where c.status = 'sending' and not exists (select from plugin_email_campaigns.recipients r where r.campaign_id = c.id and r.status in ('queued', 'sending'));
$$;

-- unsubscribe writes the refusal where the app reads and writes the consent,
-- so the switch in the app shows it and the user can turn it on again there.
create or replace function unsubscribe(p_user uuid, p_recipient bigint) returns void
language plpgsql set search_path = plugin_email_campaigns, pg_temp as $$
declare
  k text := plugin_email_campaigns.consent_key();
begin
  update auth.users set raw_user_meta_data = coalesce(raw_user_meta_data, '{}'::jsonb) || jsonb_build_object(k,
      case when jsonb_typeof(raw_user_meta_data -> k) = 'object' then raw_user_meta_data -> k else '{}'::jsonb end
      || jsonb_build_object('granted', false, 'at', to_char(now() at time zone 'utc', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), 'source', 'email'))
   where id = p_user and raw_user_meta_data -> k -> 'granted' is distinct from 'false'::jsonb;
  update plugin_email_campaigns.recipients set unsubscribed_at = coalesce(unsubscribed_at, now()) where id = p_recipient and user_id = p_user;
end
$$;

-- The trigger on auth.users: a deleted user leaves the queue; the counts stay.
create or replace function on_user_delete() returns trigger
language plpgsql security definer set search_path = plugin_email_campaigns, pg_temp as $$
begin
  update plugin_email_campaigns.recipients set status = case when status = 'queued' then 'skipped' else status end, user_id = null where user_id = old.id;
  return old;
end
$$;
