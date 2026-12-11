select (select count(*) from plugin_fcm_push.devices) >= 0 and (select count(*) from plugin_fcm_push.log) >= 0
