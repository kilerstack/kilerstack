# llm-proxy

A server-side proxy to an LLM API, so the app never holds the provider key. The app calls `llm-proxy-chat` with the
user's JWT; the plugin checks the request, the user's daily quota (requests and tokens), calls the provider with its
own secret key and logs the tokens. The provider is the Anthropic Messages API; the call is in one file
(`functions/chat/provider.ts`), so another provider is a small change there.

## Install

```sh
kilerstack plugin install llm-proxy --project <ref>
kilerstack plugin secret llm-proxy --project <ref> API_KEY --from-env ANTHROPIC_API_KEY
```

The plugin is "installed, not ready" until `API_KEY` is set. Create the key in the Claude Console (API keys).

## Permissions and why

| Permission | Why |
|---|---|
| `net:api.anthropic.com` | The only host the functions may call: the provider. |
| `read:auth.users(id,email)` | The panel: the e-mails in the user table and the user picker of the quota form. |
| `cron` | The job `retention` (daily, 05:00 UTC) deletes the usage log after `retention_days` and day counters after 90 days. |

The key is a secret of this plugin: only its functions get it (`PLUGIN_LLM_PROXY_API_KEY`), the panel never shows it,
and the plugin never logs it.

## Settings

| Key | Default | What it does |
|---|---|---|
| `API_KEY` (secret) | - | The provider key. Required. |
| `base_url` | `https://api.anthropic.com` | The provider URL. A different host also needs its `net:` permission: install a copy of the manifest that names it (the e2e test does this for its mock). The setting alone cannot open a host. |
| `allowed_models` | `claude-opus-5-5,claude-sonnet-5-5,claude-haiku-5-5` | The models the app may ask for. |
| `default_model` | `claude-opus-5-5` | Used when the app names no model. |
| `max_output_tokens` | `4096` | The largest `max_tokens` a call may ask for (and the default). |
| `max_request_kb` | `32` | The largest request body; larger answers 413. |
| `requests_per_day` | `50` | Calls per user per UTC day, unless the user has an own quota. 0 blocks. |
| `tokens_per_day` | `50000` | Input plus output tokens per user per UTC day. Checked before a call, so the last call of a day can end above it. |
| `refusal_fallback` | `true` | On the models that accept it, the request asks for server-side refusal fallbacks (`fallbacks: "default"`): a policy refusal is answered by a fallback model in the same call. Off: a refusal comes back as `stop_reason: "refusal"`. |
| `retention_days` | `30` | Days of the usage log. |

## Client API

### `POST /functions/v1/llm-proxy-chat` (user JWT)

```json
{ "messages": [{ "role": "user", "content": "Write a haiku about the sea." }],
  "system": "You are a poet.", "max_tokens": 300, "model": "claude-sonnet-5-5" }
```

`messages`: 1-100 messages, roles `user` and `assistant`, the first from the user; `content` is text or a list of
`{"type": "text", "text"}` blocks. Only text is passed on (no images, tools or other fields). `system`, `max_tokens`
and `model` are optional.

```sh
curl -s https://api.example.com/functions/v1/llm-proxy-chat -H "Authorization: Bearer $USER_JWT" -H "apikey: $ANON_KEY" \
  -H 'content-type: application/json' -d '{"messages":[{"role":"user","content":"Hello"}]}'
```

```ts
const { data } = await supabase.functions.invoke('llm-proxy-chat', { body: { messages } })
const text = data.content.filter((b) => b.type === 'text').map((b) => b.text).join('')
```

Answer:

```json
{ "id": "msg_...", "model": "claude-opus-5-5", "content": [{ "type": "text", "text": "..." }], "stop_reason": "end_turn",
  "usage": { "input_tokens": 12, "output_tokens": 48 }, "quota": { "requests_left": 49, "tokens_left": 49940 } }
```

Check `stop_reason` before you show the text: `max_tokens` means the answer was cut, `refusal` means the model
declined. Errors: 400 (input, or the provider refused the request), 401 (no user JWT), 405, 413 (body too large),
429 (`{"error", "quota"}`: the daily quota is used up), 500, 502 (the provider failed or cannot be reached), 503
(the key is not set, or the provider is overloaded or rate limited). Calls are not streamed.

## Panel

The page **LLM usage** (the ui function `llm-proxy-ui`; `/functions/v1/llm-proxy-ui` answers 404): today's requests,
tokens, users, errors and calls over quota; requests and tokens per day for 14 days; the users of the last 7 days with
their usage and quota, with **Edit quota** (a dialog) and **Use defaults**; a form that sets any user's quota; the 20
newest calls (tokens, status, latency, the provider's error); and a **Test prompt** through the same provider code
(it waits at most 8 seconds and is logged as a panel test).

## How it works

- `plugin_llm_proxy.daily (user_id, day, requests, tokens)`: `reserve()` adds a request in one statement only while
  the user is under both limits, so parallel calls cannot pass the request limit. `settle()` adds the tokens and gives
  the request back when the provider never answered.
- `plugin_llm_proxy.usage`: time, user, model, tokens, status (`ok`, `refused`, `error`, `quota`), the provider's
  error, latency. No prompt, no answer.
- `plugin_llm_proxy.quotas`: a user's own limits.

## Another provider

Write a new `call(input, timeoutMs)` in `functions/chat/provider.ts` (and copy the file to `functions/ui/`): it gets
`{model, system, messages, max_tokens}` and returns `{ok, status, content, stop_reason, input_tokens, output_tokens,
error}`. Change `base_url`, `allowed_models`, `default_model` and the `net:` host in a copy of the manifest.

## Limits

- No streaming, tools, images or prompt caching: text in, text out.
- The token quota is checked before a call; one call can go over it by its own size. Cap that with `max_output_tokens`.
- A day is a UTC day.
