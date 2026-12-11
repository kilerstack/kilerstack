-- Functions that belong to a plugin (docs/plugins.md, Phase 1).
--   owner     the plugin id; null for a normal function. The functions API
--             refuses to change or delete an owned function: the plugin owns it.
--   disabled  the function answers 503 (a disabled plugin)
alter table function_settings add column if not exists owner text;
alter table function_settings add column if not exists disabled boolean not null default false;
