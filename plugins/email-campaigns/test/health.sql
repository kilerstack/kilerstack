select (select count(*) from plugin_email_campaigns.audience(false)) >= 0 and (select count(*) from plugin_email_campaigns.link_key) = 1
