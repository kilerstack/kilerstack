select (select count(*) from plugin_account_deletion.requests) >= 0 and (select count(*) from plugin_account_deletion.audit) >= 0
