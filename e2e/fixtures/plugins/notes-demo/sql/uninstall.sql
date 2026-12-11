-- Runs as the plugin login before the schema is dropped.
update public.plugin_e2e_inbox set seen_by_plugin = false;
