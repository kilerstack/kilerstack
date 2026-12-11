select plugin_revenuecat_sync.is_premium('00000000-0000-0000-0000-000000000000'::uuid) is not null
  and (select count(*) from plugin_revenuecat_sync.events) >= 0
