# Changelog

## 1.0.0

- First version: the function `chat` (user JWT) passes text messages to the Anthropic Messages API with the key of
  the plugin, with a body limit, allowed models, a cap on output tokens and a daily quota of requests and tokens per
  user (atomic). A usage log without text, server-side refusal fallbacks, a retention job, and the panel page
  **LLM usage** (stats, a chart, users with their quotas, quota edits, the newest calls, a test prompt).
