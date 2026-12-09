-- kilerstack meta DB: custom auth e-mail templates. GoTrue fetches a template from a URL,
-- so kilerstack stores the text here and serves it at /p/<ref>/_tpl/<slug> (gateway).
create table if not exists auth_email_templates (
  ref        text not null,
  slug       text not null,
  subject    text not null default '',
  body       text not null default '',
  updated_at timestamptz not null default now(),
  primary key (ref, slug)
);
