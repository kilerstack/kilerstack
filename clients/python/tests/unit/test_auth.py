import asyncio
import json
import time

import httpx
import pytest

from kilerstack import (
    AsyncClient,
    AuthError,
    AuthInvalidTokenError,
    AuthSessionMissingError,
    ClientOptions,
    FileStorage,
    MemoryStorage,
    Session,
    decode_jwt,
)

from .conftest import KEY, URL, make_jwt, token_response


def mk(rec, **opts):
    http = httpx.AsyncClient(transport=httpx.MockTransport(rec))
    return AsyncClient(URL, KEY, ClientOptions(http_client=http, **opts))


def test_decode_jwt():
    assert decode_jwt(make_jwt({"sub": "x", "n": 1}))["sub"] == "x"
    for bad in ("nope", "a.b", "a.!!.c"):
        with pytest.raises(AuthInvalidTokenError):
            decode_jwt(bad)


async def test_sign_up_sends_the_right_request(client, rec):
    rec.handler = lambda r: httpx.Response(200, json=token_response())
    res = await client.auth.sign_up(email="a@example.com", password="pw", data={"x": 1}, redirect_to="myapp://cb", captcha_token="cap")
    req = rec.last
    assert req.url.path == "/auth/v1/signup" and req.url.params["redirect_to"] == "myapp://cb"
    assert json.loads(req.content) == {"password": "pw", "data": {"x": 1}, "email": "a@example.com", "gotrue_meta_security": {"captcha_token": "cap"}}
    assert req.headers["authorization"] == f"Bearer {KEY}" and req.headers["apikey"] == KEY
    assert res.session and res.user and res.user.email == "a@example.com"
    # the next request carries the user token
    rec.handler = lambda r: httpx.Response(200, json={"id": "u1"})
    await client.auth.get_user()
    assert rec.last.headers["authorization"] == f"Bearer {res.session.access_token}" and rec.last.url.path == "/auth/v1/user"


async def test_sign_up_with_email_confirmation_returns_no_session(client, rec):
    rec.handler = lambda r: httpx.Response(200, json={"id": "u1", "email": "a@example.com", "aud": "authenticated"})
    res = await client.auth.sign_up(email="a@example.com", password="pw")
    assert res.session is None and res.user.id == "u1"
    assert await client.auth.get_session() is None


async def test_phone_and_validation(client, rec):
    rec.handler = lambda r: httpx.Response(200, json={"id": "u1"})
    await client.auth.sign_up(phone="+905550000000", password="pw", channel="whatsapp")
    assert rec.json()["phone"] == "+905550000000" and rec.json()["channel"] == "whatsapp"
    with pytest.raises(AuthError):
        await client.auth.sign_up(password="pw")
    with pytest.raises(AuthError):
        await client.auth.sign_in_with_password(password="pw")


async def test_error_mapping(client, rec):
    rec.handler = lambda r: httpx.Response(400, json={"code": 400, "error_code": "invalid_credentials", "msg": "Invalid login credentials"})
    with pytest.raises(AuthError) as e:
        await client.auth.sign_in_with_password(email="a@example.com", password="x")
    assert (e.value.message, e.value.status, e.value.code) == ("Invalid login credentials", 400, "invalid_credentials")
    rec.handler = lambda r: httpx.Response(400, json={"error": "invalid_grant", "error_description": "Refresh Token Not Found"})
    with pytest.raises(AuthError) as e2:
        await client.auth.sign_in_with_password(email="a@example.com", password="x")
    assert e2.value.message == "Refresh Token Not Found" and e2.value.code == "invalid_grant"
    rec.handler = lambda r: httpx.Response(500, text="boom")
    with pytest.raises(AuthError) as e3:
        await client.auth.sign_in_with_password(email="a@example.com", password="x")
    assert e3.value.status == 500


async def test_otp_verify_oauth_helpers(client, rec):
    rec.handler = lambda r: httpx.Response(200, json={"message_id": "m1"})
    assert (await client.auth.sign_in_with_otp(email="a@example.com", create_user=False, redirect_to="https://x/cb")).message_id == "m1"
    assert rec.last.url.path == "/auth/v1/otp" and rec.json()["create_user"] is False and rec.last.url.params["redirect_to"] == "https://x/cb"
    rec.handler = lambda r: httpx.Response(200, json=token_response())
    r = await client.auth.verify_otp(type="email", token="123456", email="a@example.com")
    assert rec.json() == {"type": "email", "token": "123456", "email": "a@example.com"} and r.session
    await client.auth.verify_otp(type="magiclink", token_hash="abc")
    assert rec.json() == {"type": "magiclink", "token_hash": "abc"}
    await client.auth.sign_in_with_id_token(provider="google", token="idt", nonce="n")
    assert rec.last.url.params["grant_type"] == "id_token" and rec.json() == {"provider": "google", "id_token": "idt", "nonce": "n"}
    url = client.auth.sign_in_with_oauth(provider="github", redirect_to="myapp://cb", scopes="repo", query_params={"prompt": "consent"}).url
    assert url.startswith("https://proj.example.com/auth/v1/authorize?") and "prompt=consent" in url and "scopes=repo" in url
    await client.auth.reset_password_for_email("a@example.com", redirect_to="https://x/reset")
    assert rec.last.url.path == "/auth/v1/recover" and rec.last.url.params["redirect_to"] == "https://x/reset"
    await client.auth.resend(type="signup", email="a@example.com")
    assert rec.last.url.path == "/auth/v1/resend"


async def test_sign_out_clears_even_when_the_server_refuses(client, rec):
    events = []
    client.auth.on_auth_state_change(lambda e, s: events.append(e))
    rec.handler = lambda r: httpx.Response(200, json=token_response())
    await client.auth.sign_in_with_password(email="a@example.com", password="pw")
    rec.handler = lambda r: httpx.Response(401, json={"msg": "token expired"})
    await client.auth.sign_out(scope="local")
    assert rec.last.url.params["scope"] == "local" and await client.auth.get_session() is None
    assert events == ["SIGNED_IN", "SIGNED_OUT"]


async def test_state_listeners_unsubscribe_and_errors(client, rec):
    seen, async_seen = [], []

    async def alistener(e, s):
        async_seen.append(e)

    def bad(e, s):
        raise RuntimeError("listener bug")

    sub = client.auth.on_auth_state_change(lambda e, s: seen.append((e, s.user.id if s else None)))
    client.auth.on_auth_state_change(alistener)
    client.auth.on_auth_state_change(bad)
    rec.handler = lambda r: httpx.Response(200, json=token_response())
    await client.auth.sign_in_with_password(email="a@example.com", password="pw")
    sub.unsubscribe()
    rec.handler = lambda r: httpx.Response(200, json={"id": "u1", "email": "new@example.com"})
    await client.auth.update_user(email="new@example.com", data={"a": 1})
    assert rec.last.method == "PUT" and rec.json() == {"email": "new@example.com", "data": {"a": 1}}
    assert seen == [("SIGNED_IN", "u1")] and async_seen == ["SIGNED_IN", "USER_UPDATED"]
    assert (await client.auth.get_session()).user.email == "new@example.com"


async def test_session_persists_and_loads(rec):
    store = MemoryStorage()
    rec.handler = lambda r: httpx.Response(200, json=token_response(user_id="u9"))
    a = mk(rec, storage=store, auto_refresh_token=False)
    await a.auth.sign_in_with_password(email="a@example.com", password="pw")
    saved = json.loads(store.get_item("kilerstack.auth.token"))
    assert saved["user"]["id"] == "u9" and saved["refresh_token"] == "r1"
    b = mk(rec, storage=store, auto_refresh_token=False)
    s = await b.auth.get_session()
    assert s and s.user.id == "u9"
    assert await b.auth.access_token() == s.access_token
    await b.auth.sign_out()
    assert store.get_item("kilerstack.auth.token") is None
    store.set_item("kilerstack.auth.token", "not json")
    c = mk(rec, storage=store, auto_refresh_token=False)
    assert await c.auth.get_session() is None and store.get_item("kilerstack.auth.token") is None
    for x in (a, b, c):
        await x.aclose()


def test_file_storage(tmp_path):
    fs = FileStorage(tmp_path / "s.json")
    assert fs.get_item("a") is None
    fs.set_item("a", "1")
    fs.set_item("b", "2")
    fs.remove_item("a")
    assert fs.get_item("a") is None and fs.get_item("b") == "2"
    assert oct((tmp_path / "s.json").stat().st_mode & 0o777) == "0o600"
    (tmp_path / "s.json").write_text("garbage")
    assert fs.get_item("b") is None


async def test_expired_session_is_refreshed_on_read(rec):
    calls = []

    def handler(r):
        calls.append((r.url.path, r.url.params.get("grant_type")))
        return httpx.Response(200, json=token_response(refresh="r2", access=make_jwt({"sub": "u1", "exp": int(time.time()) + 3600})))

    rec.handler = handler
    c = mk(rec, auto_refresh_token=False, persist_session=False)
    old = Session(access_token=make_jwt({"exp": int(time.time()) - 5}), refresh_token="r1", expires_in=3600, expires_at=int(time.time()) - 5)
    await c.auth._set_session(old, None)
    events = []
    c.auth.on_auth_state_change(lambda e, s: events.append(e))
    s = await c.auth.get_session()
    assert s.refresh_token == "r2" and calls == [("/auth/v1/token", "refresh_token")] and events == ["TOKEN_REFRESHED"]
    assert json.loads(rec.requests[0].content) == {"refresh_token": "r1"}
    await c.aclose()


async def test_parallel_reads_refresh_once(rec):
    n = 0

    async def slow() -> None:
        await asyncio.sleep(0.05)

    def handler(r):
        nonlocal n
        n += 1
        return httpx.Response(200, json=token_response(refresh="r2"))

    rec.handler = handler
    c = mk(rec, auto_refresh_token=False, persist_session=False)
    await c.auth._set_session(Session(access_token=make_jwt({"exp": 1}), refresh_token="r1", expires_in=1, expires_at=int(time.time()) - 1), None)
    got = await asyncio.gather(*[c.auth.get_session() for _ in range(5)])
    assert n == 1 and {g.refresh_token for g in got} == {"r2"}
    await c.aclose()


async def test_background_refresh_runs_before_expiry(rec):
    n = []

    def handler(r):
        n.append(r.url.params.get("grant_type"))
        return httpx.Response(200, json=token_response(expires_in=3600, refresh="r2"))

    rec.handler = handler
    c = mk(rec, auto_refresh_token=True, persist_session=False)
    events = []
    c.auth.on_auth_state_change(lambda e, s: events.append(e))
    soon = int(time.time()) + 2
    await c.auth._set_session(Session(access_token=make_jwt({"exp": soon}), refresh_token="r1", expires_in=2, expires_at=soon), None)
    await asyncio.sleep(2.2)
    assert n == ["refresh_token"] and events == ["TOKEN_REFRESHED"]
    await c.aclose()


async def test_refresh_token_refused_signs_out(rec):
    rec.handler = lambda r: httpx.Response(400, json={"error_code": "refresh_token_not_found", "msg": "Invalid Refresh Token"})
    c = mk(rec, auto_refresh_token=False, persist_session=False)
    events = []
    c.auth.on_auth_state_change(lambda e, s: events.append(e))
    await c.auth._set_session(Session(access_token=make_jwt({"exp": 1}), refresh_token="dead", expires_in=1, expires_at=int(time.time()) - 1), None)
    with pytest.raises(AuthError):
        await c.auth.get_session()
    assert await c.auth.get_session() is None and events == ["SIGNED_OUT"]
    await c.aclose()


async def test_set_session_and_get_session_from_url(client, rec):
    exp = int(time.time()) + 3600
    at = make_jwt({"sub": "u1", "exp": exp})
    rec.handler = lambda r: httpx.Response(200, json={"id": "u1", "email": "a@example.com"})
    res = await client.auth.set_session(at, "rt")
    assert rec.last.headers["authorization"] == f"Bearer {at}" and res.session.refresh_token == "rt" and res.user.id == "u1"
    r2 = await client.auth.get_session_from_url(f"myapp://cb#access_token={at}&refresh_token=rt2&provider_token=pt&token_type=bearer")
    assert r2.session.refresh_token == "rt2" and r2.session.provider_token == "pt"
    with pytest.raises(AuthError) as e:
        await client.auth.get_session_from_url("myapp://cb#error=access_denied&error_description=User+said+no")
    assert e.value.message == "User said no"
    with pytest.raises(AuthError):
        await client.auth.get_session_from_url("myapp://cb")


async def test_session_missing(client):
    with pytest.raises(AuthSessionMissingError):
        await client.auth.get_user()
    with pytest.raises(AuthSessionMissingError):
        await client.auth.update_user(data={})
    with pytest.raises(AuthSessionMissingError):
        await client.auth.refresh_session()
    assert await client.auth.get_claims() is None


async def test_anonymous(client, rec):
    rec.handler = lambda r: httpx.Response(200, json={**token_response(), "user": {"id": "anon", "is_anonymous": True}})
    r = await client.auth.sign_in_anonymously(data={"a": 1})
    assert rec.json() == {"data": {"a": 1}} and r.user.is_anonymous
    rec.handler = lambda r: httpx.Response(200, json={"id": "x"})
    with pytest.raises(AuthError):
        await client.auth.sign_in_anonymously()


async def test_admin_uses_the_project_key_not_the_session(client, rec):
    rec.handler = lambda r: httpx.Response(200, json=token_response())
    await client.auth.sign_in_with_password(email="a@example.com", password="pw")
    rec.handler = lambda r: httpx.Response(200, json={"id": "u2", "email": "n@example.com"})
    await client.auth.admin.create_user(email="n@example.com", password="pw", email_confirm=True, user_metadata={"a": 1})
    assert rec.last.url.path == "/auth/v1/admin/users" and rec.last.headers["authorization"] == f"Bearer {KEY}"
    assert rec.json() == {"email": "n@example.com", "password": "pw", "email_confirm": True, "phone_confirm": False, "user_metadata": {"a": 1}}
    await client.auth.admin.delete_user("u2", should_soft_delete=True)
    assert rec.last.method == "DELETE" and rec.json() == {"should_soft_delete": True}
    await client.auth.admin.update_user_by_id("u2", ban_duration="24h")
    assert rec.last.method == "PUT" and rec.last.url.path.endswith("/admin/users/u2")
    rec.handler = lambda r: httpx.Response(
        200,
        json={"users": [{"id": "a"}, {"id": "b"}], "aud": "authenticated"},
        headers={"x-total-count": "42", "link": '<https://x/admin/users?page=2&per_page=2>; rel="next", <https://x/admin/users?page=21&per_page=2>; rel="last"'},
    )
    lst = await client.auth.admin.list_users(page=1, per_page=2)
    assert [u.id for u in lst.users] == ["a", "b"] and (lst.total, lst.next_page, lst.last_page) == (42, 2, 21)
    rec.handler = lambda r: httpx.Response(200, json={"action_link": "https://x/verify?token=t", "email_otp": "123456", "hashed_token": "h", "verification_type": "magiclink", "id": "u"})
    link = await client.auth.admin.generate_link(type="magiclink", email="a@example.com")
    assert link.action_link.endswith("token=t") and link.email_otp == "123456"


async def test_mfa_paths(client, rec):
    rec.handler = lambda r: httpx.Response(200, json=token_response())
    await client.auth.sign_in_with_password(email="a@example.com", password="pw")
    rec.handler = lambda r: httpx.Response(200, json={"id": "f1", "type": "totp", "totp": {"secret": "S"}})
    await client.auth.mfa.enroll(friendly_name="phone", issuer="app")
    assert rec.last.url.path == "/auth/v1/factors" and rec.json() == {"factor_type": "totp", "friendly_name": "phone", "issuer": "app"}
    rec.handler = lambda r: httpx.Response(200, json={"id": "c1"})
    await client.auth.mfa.challenge("f1")
    assert rec.last.url.path == "/auth/v1/factors/f1/challenge"
    rec.handler = lambda r: httpx.Response(200, json=token_response(refresh="r5"))
    v = await client.auth.mfa.verify(factor_id="f1", challenge_id="c1", code="123456")
    assert rec.last.url.path == "/auth/v1/factors/f1/verify" and rec.json() == {"challenge_id": "c1", "code": "123456"} and v.session.refresh_token == "r5"
    rec.handler = lambda r: httpx.Response(200, json={})
    await client.auth.mfa.unenroll("f1")
    assert rec.last.method == "DELETE" and rec.last.url.path == "/auth/v1/factors/f1"
