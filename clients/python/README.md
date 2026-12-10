# kilerstack for Python

A Python client for [kilerstack](https://kilerstack.github.io/) projects. It covers auth, REST (PostgREST),
storage, Edge Functions and realtime. It has a blocking client and an `asyncio` client with the same methods.

> The Supabase clients also work with kilerstack. Use this library when you want a Python client with typed
> results, one error hierarchy, and the kilerstack extras (HTTP broadcast, resumable uploads, image transforms).

## Install

The package is not on PyPI yet. Install it from the repository:

```sh
pip install ./clients/python          # from a clone of kilerstack/kilerstack
```

It needs Python 3.10 or newer, and two dependencies:

| Package | Why |
|---|---|
| `httpx` | HTTP for every module, sync and async, with timeouts and a mock transport for tests. |
| `websockets` | The realtime socket. Python has no WebSocket client in the standard library. |

## Quick start

Get the project URL and the anon key from the panel (**Connect**) or with `kilerstack project keys <ref>`.

```python
from kilerstack import create_client

client = create_client("http://127.0.0.1:8000/p/<ref>", "<anon key>")

client.auth.sign_up(email="me@example.com", password="a-long-password")
client.from_("todos").insert({"title": "buy milk"}).execute()
rows = client.from_("todos").select("*").eq("done", False).execute().data
client.close()
```

The async client has the same names. Add `await`:

```python
import asyncio
from kilerstack import create_async_client

async def main():
    async with create_async_client("http://127.0.0.1:8000/p/<ref>", "<anon key>") as client:
        await client.auth.sign_in_with_password(email="me@example.com", password="a-long-password")
        res = await client.from_("todos").select("*").execute()
        print(res.data)

asyncio.run(main())
```

The blocking client runs the async code on a background thread. Realtime callbacks of a blocking client run on
that thread: keep them short, and do not call the client from inside them.

## Modules

### Auth

```python
r = client.auth.sign_up(email="me@example.com", password="pw", data={"nick": "me"})
client.auth.sign_in_with_password(email="me@example.com", password="pw")
client.auth.sign_in_with_otp(email="me@example.com")                       # sends a link or a code
client.auth.verify_otp(type="email", email="me@example.com", token="123456")
url = client.auth.sign_in_with_oauth(provider="google", redirect_to="myapp://cb").url
client.auth.get_session_from_url("myapp://cb#access_token=...&refresh_token=...")
client.auth.update_user(data={"city": "Izmir"})
sub = client.auth.on_auth_state_change(lambda event, session: print(event))
client.auth.sign_out()
```

The client keeps the session, refreshes it before it expires and sends its token with every request.
Pass `ClientOptions(storage=FileStorage("session.json"))` to keep the session between runs.
Admin calls need the `service_role` key: `client.auth.admin.create_user(...)`.

### REST

```python
client.from_("todos").select("id, title, owner(name)").eq("done", False).order("id", desc=True).limit(10).execute()
client.from_("todos").upsert({"id": 1, "title": "x"}, on_conflict="id").execute()
client.from_("todos").select("*", count="exact", head=True).execute().count
client.from_("todos").select("*").eq("id", 1).single().execute().data
client.rpc("add_numbers", {"a": 1, "b": 2}).execute().data
client.schema("other").from_("notes").select("*").execute()
```

`execute()` raises `APIError` (`message`, `code`, `details`, `hint`, `status`). Create the client with
`ClientOptions(raise_on_error=False)` to get `APIResponse(data=None, error=...)` instead.

### Storage

```python
from kilerstack import TransformOptions

client.storage.create_bucket("avatars", public=True)
files = client.storage.from_("avatars")
files.upload("me.png", open("me.png", "rb"), content_type="image/png")
files.download("me.png", transform=TransformOptions(width=64, height=64, resize="fill"))
files.create_signed_url("me.png", 3600)
files.upload_resumable("big/video.mp4", open("video.mp4", "rb"))      # TUS
```

### Functions

```python
res = client.functions.invoke("hello", body={"name": "world"})
res.data, res.status_code
```

Errors: `FunctionsHttpError` (status outside 200-299), `FunctionsRelayError`, `FunctionsFetchError`.

### Realtime

```python
channel = client.realtime.channel("room1", {"broadcast": {"self": True}})
channel.on_broadcast("ping", lambda msg: print(msg["payload"]))
channel.on_postgres_changes("*", lambda change: print(change["eventType"], change["new"]), table="todos")
channel.subscribe()
channel.send_broadcast("ping", {"hello": "world"})
channel.track({"status": "online"})        # presence
```

The socket reconnects with a back-off and joins its channels again.

## Errors

Every error derives from `KilerstackError`: `AuthError`, `APIError`, `StorageError`, `FunctionsError`
(`FunctionsHttpError`, `FunctionsRelayError`, `FunctionsFetchError`), `RealtimeError` and `NetworkError`.
Network error messages leave out the query string of the URL, so keys and tokens stay out of your logs.

## Tests

```sh
python -m venv .venv && .venv/bin/pip install -e ".[dev]"
.venv/bin/pytest tests/unit                      # no server needed

# integration: start a kilerstack server first
KILERSTACK_TEST_ORIGIN=http://127.0.0.1:8000 KILERSTACK_TEST_ADMIN_PASSWORD=... .venv/bin/pytest
```

The integration tests create a temporary project and delete it at the end. The gateway limits sign-up, recovery, OTP and resend requests
to 10 a minute per IP: do not run the suite more than once in a minute.

## License

Apache 2.0.
