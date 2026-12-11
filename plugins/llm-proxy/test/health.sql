select (select count(*) from plugin_llm_proxy.usage) >= 0 and (select count(*) from plugin_llm_proxy.quotas) >= 0
