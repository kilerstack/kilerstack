import base64
import hashlib
import hmac
import struct
import time

import pytest

from kilerstack import (
    AuthError,
    AuthSessionMissingError,
    ClientOptions,
    create_async_client,
    decode_jwt,
)

from .conftest import create_user

pytestmark = [pytest.mark.integration]
PASSWORD = "Passw0rd!pytest-1"


def totp(secret: str, at: float | None = None) -> str:
    key = base64.b32decode(secret.upper() + "=" * (-len(secret) % 8))
    counter = int((at or time.time()) // 30)
    h = hmac.new(key, struct.pack(">Q", counter), hashlib.sha1).digest()
    o = h[-1] & 0x0F
    return f"{(struct.unpack('>I', h[o : o + 4])[0] & 0x7FFFFFFF) % 1_000_000:06d}"


@pytest.fixture
async def client(project):
    c = create_async_client(project.url, project.anon, ClientOptions(persist_session=False))
    yield c
    await c.aclose()


@pytest.fixture
async def service(project):
    c = create_async_client(project.url, project.service, ClientOptions(persist_session=False, auto_refresh_token=False))
    yield c
    await c.aclose()


async def test_sign_up_in_out_and_events(client, uniq):
    events = []
    sub = client.auth.on_auth_state_change(lambda e, s: events.append((e, bool(s))))
    email = f"u-{uniq}@example.com"
    r = await client.auth.sign_up(email=email, password=PASSWORD, data={"nick": "py"})
    assert r.user and r.user.email == email and r.user.user_metadata["nick"] == "py"
    assert r.session and decode_jwt(r.session.access_token)["role"] == "authenticated"
    assert (await client.auth.get_session()).access_token == r.session.access_token
    assert (await client.auth.get_user()).user.id == r.user.id
    await client.auth.sign_out()
    assert await client.auth.get_session() is None
    with pytest.raises(AuthSessionMissingError):
        await client.auth.get_user()
    with pytest.raises(AuthError) as ei:
        await client.auth.sign_in_with_password(email=email, password="wrong-password-123")
    assert ei.value.status == 400 and ei.value.code == "invalid_credentials"
    s = await client.auth.sign_in_with_password(email=email, password=PASSWORD)
    assert s.user.id == r.user.id
    sub.unsubscribe()
    assert events == [("SIGNED_IN", True), ("SIGNED_OUT", False), ("SIGNED_IN", True)]


async def test_update_user_refresh_and_set_session(client, uniq):
    events = []
    client.auth.on_auth_state_change(lambda e, s: events.append(e))
    await client.auth.sign_up(email=f"r-{uniq}@example.com", password=PASSWORD)
    u = await client.auth.update_user(data={"city": "Izmir"})
    assert u.user.user_metadata["city"] == "Izmir"
    old = (await client.auth.get_session()).refresh_token
    r = await client.auth.refresh_session()
    assert r.session.refresh_token != old
    s = r.session
    other = create_async_client(client.url, client.options and client._http.key, ClientOptions(persist_session=False))
    try:
        got = await other.auth.set_session(s.access_token, s.refresh_token)
        assert got.user.id == s.user.id
    finally:
        await other.aclose()
    assert "USER_UPDATED" in events and "TOKEN_REFRESHED" in events


async def test_wrong_signup_and_validation(client, uniq):
    with pytest.raises(AuthError) as e:
        await client.auth.sign_up(email=f"s-{uniq}@example.com", password="x")
    assert e.value.status in (400, 422)
    with pytest.raises(AuthError):
        await client.auth.sign_in_with_password(password="x")


async def test_oauth_url_and_session_from_url(client, project, uniq):
    r = client.auth.sign_in_with_oauth(provider="google", redirect_to="myapp://cb", scopes="email")
    assert r.url.startswith(f"{client.url}/auth/v1/authorize?")
    assert "provider=google" in r.url and "redirect_to=myapp%3A%2F%2Fcb" in r.url
    create_user(project, f"o-{uniq}@example.com")
    s = (await client.auth.sign_in_with_password(email=f"o-{uniq}@example.com", password=PASSWORD)).session
    other = create_async_client(client.url, client._http.key, ClientOptions(persist_session=False))
    try:
        res = await other.auth.get_session_from_url(
            f"myapp://cb#access_token={s.access_token}&refresh_token={s.refresh_token}&expires_in=3600&token_type=bearer"
        )
        assert res.user.email == s.user.email
        with pytest.raises(AuthError):
            await other.auth.get_session_from_url("myapp://cb#error=access_denied&error_description=nope")
    finally:
        await other.aclose()


async def test_reset_password_and_otp_without_smtp(client, uniq):
    # No SMTP in the test project: the server accepts the request and sends nothing.
    await client.auth.reset_password_for_email(f"nobody-{uniq}@example.com")
    with pytest.raises(AuthError):
        await client.auth.verify_otp(type="email", token="000000", email=f"nobody-{uniq}@example.com")


async def test_anonymous_sign_in(client):
    try:
        r = await client.auth.sign_in_anonymously()
    except AuthError as e:
        assert e.status in (400, 403, 422)  # the server may not allow it
        return
    assert r.user.is_anonymous


async def test_admin_user_management(service, uniq):
    email = f"adm-{uniq}@example.com"
    u = (await service.auth.admin.create_user(email=email, password=PASSWORD, email_confirm=True, user_metadata={"a": 1})).user
    assert u.email == email and u.email_confirmed_at
    assert (await service.auth.admin.get_user_by_id(u.id)).user.email == email
    lst = await service.auth.admin.list_users(page=1, per_page=100)
    assert any(x.id == u.id for x in lst.users)
    up = await service.auth.admin.update_user_by_id(u.id, user_metadata={"a": 2})
    assert up.user.user_metadata["a"] == 2
    link = await service.auth.admin.generate_link(type="magiclink", email=email)
    assert "token" in link.action_link and link.email_otp
    await service.auth.admin.delete_user(u.id)
    with pytest.raises(AuthError):
        await service.auth.admin.get_user_by_id(u.id)


async def test_admin_refused_for_anon_key(client):
    with pytest.raises(AuthError) as e:
        await client.auth.admin.list_users()
    assert e.value.status in (401, 403)


async def test_mfa_totp(client, project, uniq):
    create_user(project, f"m-{uniq}@example.com")
    await client.auth.sign_in_with_password(email=f"m-{uniq}@example.com", password=PASSWORD)
    f = await client.auth.mfa.enroll(friendly_name="phone")
    assert f["type"] == "totp" and f["totp"]["secret"]
    assert (await client.auth.mfa.get_authenticator_assurance_level())["current_level"] == "aal1"
    r = await client.auth.mfa.challenge_and_verify(factor_id=f["id"], code=totp(f["totp"]["secret"]))
    assert decode_jwt(r.session.access_token)["aal"] == "aal2"
    assert [x["id"] for x in await client.auth.mfa.list_factors()] == [f["id"]]
    level = await client.auth.mfa.get_authenticator_assurance_level()
    assert level["current_level"] == "aal2"
    await client.auth.mfa.unenroll(f["id"])
    assert await client.auth.mfa.list_factors() == []
