select (plugin_audit_log.verify(1000) ->> 'ok')::boolean
