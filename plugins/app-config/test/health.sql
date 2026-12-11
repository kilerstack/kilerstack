select (select count(*) from plugin_app_config.flags) >= 0 and (select count(*) from plugin_app_config.config) >= 0
