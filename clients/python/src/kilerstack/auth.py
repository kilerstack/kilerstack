"""Auth: ``/auth/v1`` (the GoTrue API of a kilerstack project)."""

from __future__ import annotations

import asyncio
import base64
import inspect
import json
import logging
import os
import time
import uuid
from collections.abc import Awaitable, Callable, Mapping
from dataclasses import dataclass, field
from typing import Any, Literal, Protocol
from urllib.parse import parse_qsl, urlencode, urlparse

from ._http import HttpClient
from .errors import (
    AuthError,
    AuthInvalidTokenError,
    AuthSessionMissingError,
    KilerstackError,
    NetworkError,
)

log = logging.getLogger("kilerstack.auth")

AuthEvent = Literal["SIGNED_IN", "SIGNED_OUT", "TOKEN_REFRESHED", "USER_UPDATED"]
AuthCallback = Callable[[str, "Session | None"], Awaitable[None] | None]

#: Refresh this many seconds before the token expires.
EXPIRY_MARGIN = 60
STORAGE_KEY = "kilerstack.auth.token"


# ---- types ----------------------------------------------------------------


@dataclass
class User:
    id: str
    aud: str = ""
    role: str = ""
    email: str | None = None
    phone: str | None = None
    app_metadata: dict[str, Any] = field(default_factory=dict)
    user_metadata: dict[str, Any] = field(default_factory=dict)
    identities: list[dict[str, Any]] = field(default_factory=list)
    factors: list[dict[str, Any]] = field(default_factory=list)
    email_confirmed_at: str | None = None
    phone_confirmed_at: str | None = None
    confirmed_at: str | None = None
    last_sign_in_at: str | None = None
    created_at: str | None = None
    updated_at: str | None = None
    is_anonymous: bool = False
    raw: dict[str, Any] = field(default_factory=dict, repr=False)

    @classmethod
    def from_dict(cls, d: Mapping[str, Any]) -> User:
        return cls(
            id=str(d.get("id", "")),
            aud=d.get("aud") or "",
            role=d.get("role") or "",
            email=d.get("email") or None,
            phone=d.get("phone") or None,
            app_metadata=dict(d.get("app_metadata") or {}),
            user_metadata=dict(d.get("user_metadata") or {}),
            identities=list(d.get("identities") or []),
            factors=list(d.get("factors") or []),
            email_confirmed_at=d.get("email_confirmed_at"),
            phone_confirmed_at=d.get("phone_confirmed_at"),
            confirmed_at=d.get("confirmed_at"),
            last_sign_in_at=d.get("last_sign_in_at"),
            created_at=d.get("created_at"),
            updated_at=d.get("updated_at"),
            is_anonymous=bool(d.get("is_anonymous", False)),
            raw=dict(d),
        )


@dataclass
class Session:
    access_token: str
    refresh_token: str
    expires_in: int
    expires_at: int
    token_type: str = "bearer"
    user: User | None = None
    provider_token: str | None = None
    provider_refresh_token: str | None = None

    def to_dict(self) -> dict[str, Any]:
        return {
            "access_token": self.access_token,
            "refresh_token": self.refresh_token,
            "expires_in": self.expires_in,
            "expires_at": self.expires_at,
            "token_type": self.token_type,
            "provider_token": self.provider_token,
            "provider_refresh_token": self.provider_refresh_token,
            "user": self.user.raw if self.user else None,
        }

    @classmethod
    def from_dict(cls, d: Mapping[str, Any]) -> Session:
        expires_in = int(d.get("expires_in") or 0)
        expires_at = d.get("expires_at")
        if not expires_at:
            claims = _try_decode(d["access_token"])
            expires_at = claims.get("exp") if claims else None
        if not expires_at:
            expires_at = int(time.time()) + expires_in
        if not expires_in:
            expires_in = max(0, int(expires_at) - int(time.time()))
        u = d.get("user")
        return cls(
            access_token=d["access_token"],
            refresh_token=d.get("refresh_token") or "",
            expires_in=expires_in,
            expires_at=int(expires_at),
            token_type=d.get("token_type") or "bearer",
            user=User.from_dict(u) if u else None,
            provider_token=d.get("provider_token"),
            provider_refresh_token=d.get("provider_refresh_token"),
        )

    @property
    def expired(self) -> bool:
        return self.expires_at <= time.time()


@dataclass
class AuthResponse:
    user: User | None
    session: Session | None


@dataclass
class UserResponse:
    user: User


@dataclass
class OAuthResponse:
    provider: str
    url: str


@dataclass
class OtpResponse:
    message_id: str | None = None


@dataclass
class UserList:
    users: list[User]
    total: int | None = None
    next_page: int | None = None
    last_page: int | None = None


@dataclass
class GenerateLinkResponse:
    action_link: str
    email_otp: str | None
    hashed_token: str | None
    redirect_to: str | None
    verification_type: str | None
    user: User


@dataclass
class AuthSubscription:
    id: str
    _remove: Callable[[str], None] = field(repr=False)

    def unsubscribe(self) -> None:
        self._remove(self.id)


# ---- session storage ------------------------------------------------------


class SessionStorage(Protocol):
    """Where the session is kept between runs. Implement these three methods to plug in your own."""

    def get_item(self, key: str) -> str | None: ...
    def set_item(self, key: str, value: str) -> None: ...
    def remove_item(self, key: str) -> None: ...


class MemoryStorage:
    """The default. The session lives as long as the client."""

    def __init__(self) -> None:
        self._d: dict[str, str] = {}

    def get_item(self, key: str) -> str | None:
        return self._d.get(key)

    def set_item(self, key: str, value: str) -> None:
        self._d[key] = value

    def remove_item(self, key: str) -> None:
        self._d.pop(key, None)


class FileStorage:
    """Keeps all items in one JSON file (mode 0600). Good for scripts and CLIs."""

    def __init__(self, path: str | os.PathLike[str]) -> None:
        self.path = os.fspath(path)

    def _read(self) -> dict[str, str]:
        try:
            with open(self.path, encoding="utf-8") as f:
                d = json.load(f)
            return d if isinstance(d, dict) else {}
        except (OSError, ValueError):
            return {}

    def _write(self, d: dict[str, str]) -> None:
        fd = os.open(self.path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
        with os.fdopen(fd, "w", encoding="utf-8") as f:
            json.dump(d, f)

    def get_item(self, key: str) -> str | None:
        return self._read().get(key)

    def set_item(self, key: str, value: str) -> None:
        d = self._read()
        d[key] = value
        self._write(d)

    def remove_item(self, key: str) -> None:
        d = self._read()
        if d.pop(key, None) is not None:
            self._write(d)


# ---- helpers --------------------------------------------------------------


def decode_jwt(token: str) -> dict[str, Any]:
    """Read the claims of a JWT. It does **not** check the signature."""
    parts = token.split(".")
    if len(parts) != 3:
        raise AuthInvalidTokenError("Invalid JWT structure")
    try:
        pad = "=" * (-len(parts[1]) % 4)
        claims = json.loads(base64.urlsafe_b64decode(parts[1] + pad))
    except (ValueError, UnicodeDecodeError) as e:
        raise AuthInvalidTokenError("Invalid JWT payload") from e
    if not isinstance(claims, dict):
        raise AuthInvalidTokenError("Invalid JWT payload")
    return claims


def _try_decode(token: str) -> dict[str, Any] | None:
    try:
        return decode_jwt(token)
    except AuthInvalidTokenError:
        return None


def _auth_error(r: Any) -> AuthError:
    msg = f"Auth request failed ({r.status_code})"
    code: str | None = None
    try:
        b = r.json()
    except ValueError:
        b = None
    if isinstance(b, dict):
        msg = b.get("msg") or b.get("error_description") or b.get("message") or b.get("error") or msg
        c = b.get("error_code") or b.get("code") or b.get("error")
        code = str(c) if c is not None else None
    return AuthError(str(msg), status=r.status_code, code=code)


def _captcha(token: str | None) -> dict[str, Any]:
    return {"gotrue_meta_security": {"captcha_token": token}} if token else {}


# ---- the module -----------------------------------------------------------


class AsyncAuth:
    """Sign-in, sign-up and session handling. Reach it as ``client.auth``."""

    _ks_proxy = True

    def __init__(
        self,
        *,
        url: str,
        http: HttpClient,
        storage: SessionStorage | None = None,
        storage_key: str = STORAGE_KEY,
        auto_refresh_token: bool = True,
        persist_session: bool = True,
    ) -> None:
        self._url = url.rstrip("/")
        self._http = http
        self._storage: SessionStorage = storage or MemoryStorage()
        self._storage_key = storage_key
        self.auto_refresh_token = auto_refresh_token
        self.persist_session = persist_session
        self._session: Session | None = None
        self._loaded = False
        self._lock = asyncio.Lock()
        self._listeners: dict[str, AuthCallback] = {}
        self._refresh_task: asyncio.Task[None] | None = None
        self.mfa = AsyncAuthMFA(self)
        self.admin = AsyncAuthAdmin(self)

    # -- low level --

    async def _req(
        self,
        method: str,
        path: str,
        *,
        params: Any = None,
        body: Any = None,
        token: str | None | bool = False,
    ) -> Any:
        """Call the auth API. ``token=False`` sends the project key, ``True`` the session token."""
        if token is False:
            bearer: str | bool | None = self._http.key
        else:
            bearer = token
        kw: dict[str, Any] = {}
        if body is not None:
            kw["json"] = body
        r = await self._http.request(method, f"{self._url}{path}", params=params, token=bearer, **kw)
        if r.status_code >= 400:
            raise _auth_error(r)
        if not r.content:
            return None
        try:
            return r.json()
        except ValueError as e:
            raise AuthError("The auth service sent an answer that is not JSON", status=r.status_code) from e

    async def _user_req(self, method: str, path: str, *, params: Any = None, body: Any = None) -> Any:
        s = await self.get_session()
        if s is None:
            raise AuthSessionMissingError()
        return await self._req(method, path, params=params, body=body, token=s.access_token)

    # -- session state --

    async def _load(self) -> None:
        if self._loaded:
            return
        self._loaded = True
        if not self.persist_session:
            return
        raw = self._storage.get_item(self._storage_key)
        if not raw:
            return
        try:
            self._session = Session.from_dict(json.loads(raw))
        except (ValueError, KeyError, TypeError):
            log.warning("ignoring a stored session that cannot be read")
            self._storage.remove_item(self._storage_key)
            return
        if self.auto_refresh_token and self._session.refresh_token:
            self._schedule_refresh()

    async def access_token(self) -> str:
        """The token for the next request: the session token, or the project key."""
        s = await self.get_session()
        return s.access_token if s else self._http.key

    async def get_session(self) -> Session | None:
        """The current session. A token that is expired, or close to it, is refreshed first."""
        await self._load()
        s = self._session
        if s is None:
            return None
        left = s.expires_at - time.time()
        if s.refresh_token and (left <= 0 or (self.auto_refresh_token and left < EXPIRY_MARGIN)):
            try:
                return await self._refresh(s.refresh_token)
            except AuthError:
                if left <= 0:
                    raise
                return self._session
        if left <= 0:
            return None
        return s

    async def _set_session(self, s: Session, event: str | None) -> None:
        self._session = s
        self._loaded = True
        if self.persist_session:
            self._storage.set_item(self._storage_key, json.dumps(s.to_dict()))
        if self.auto_refresh_token and s.refresh_token:
            self._schedule_refresh()
        if event:
            await self._emit(event, s)

    async def _clear(self, event: str | None = "SIGNED_OUT") -> None:
        had = self._session is not None
        self._session = None
        self._loaded = True
        self._cancel_refresh()
        if self.persist_session:
            self._storage.remove_item(self._storage_key)
        if event and had:
            await self._emit(event, None)

    # -- events --

    def on_auth_state_change(self, callback: AuthCallback) -> AuthSubscription:
        """Call ``callback(event, session)`` on SIGNED_IN, SIGNED_OUT, TOKEN_REFRESHED and USER_UPDATED."""
        sid = uuid.uuid4().hex
        self._listeners[sid] = callback
        return AuthSubscription(sid, self._remove_listener)

    def _remove_listener(self, sid: str) -> None:
        self._listeners.pop(sid, None)

    async def _emit(self, event: str, session: Session | None) -> None:
        for cb in list(self._listeners.values()):
            try:
                res = cb(event, session)
                if inspect.isawaitable(res):
                    await res
            except Exception:  # a broken listener must not break sign-in
                log.exception("auth state listener failed")

    # -- refresh --

    def _cancel_refresh(self) -> None:
        t, self._refresh_task = self._refresh_task, None
        if t and not t.done() and t is not asyncio.current_task():
            t.cancel()

    def _schedule_refresh(self) -> None:
        self._cancel_refresh()
        s = self._session
        if s is None or not s.refresh_token:
            return
        try:
            loop = asyncio.get_running_loop()
        except RuntimeError:
            return
        margin = min(EXPIRY_MARGIN, max(1.0, s.expires_in / 3)) if s.expires_in else EXPIRY_MARGIN
        delay = max(1.0, s.expires_at - time.time() - margin)
        self._refresh_task = loop.create_task(self._refresh_later(delay))

    async def _refresh_later(self, delay: float) -> None:
        try:
            await asyncio.sleep(delay)
            s = self._session
            if s is None:
                return
            for attempt in range(5):
                try:
                    await self._refresh(s.refresh_token)
                    return
                except NetworkError:
                    await asyncio.sleep(min(30, 2 ** (attempt + 1)))
                except AuthError:
                    log.warning("the refresh token was refused: signing out")
                    await self._clear()
                    return
        except asyncio.CancelledError:
            raise
        except Exception:
            log.exception("background refresh failed")

    async def _refresh(self, refresh_token: str) -> Session:
        async with self._lock:
            cur = self._session
            # Another task may have refreshed while this one waited for the lock.
            if cur and cur.refresh_token != refresh_token and cur.expires_at - time.time() > EXPIRY_MARGIN:
                return cur
            try:
                d = await self._req("POST", "/token", params={"grant_type": "refresh_token"}, body={"refresh_token": refresh_token})
            except AuthError as e:
                if e.status in (400, 401, 403):
                    await self._clear()
                raise
            s = Session.from_dict(d)
            await self._set_session(s, "TOKEN_REFRESHED")
            return s

    async def refresh_session(self, refresh_token: str | None = None) -> AuthResponse:
        """Get a new token pair now. Without an argument it uses the current session."""
        await self._load()
        rt = refresh_token or (self._session.refresh_token if self._session else None)
        if not rt:
            raise AuthSessionMissingError()
        s = await self._refresh_force(rt)
        return AuthResponse(s.user, s)

    async def _refresh_force(self, rt: str) -> Session:
        async with self._lock:
            d = await self._req("POST", "/token", params={"grant_type": "refresh_token"}, body={"refresh_token": rt})
            s = Session.from_dict(d)
            await self._set_session(s, "TOKEN_REFRESHED")
            return s

    async def set_session(self, access_token: str, refresh_token: str) -> AuthResponse:
        """Use a token pair from elsewhere (an OAuth redirect, another process)."""
        claims = decode_jwt(access_token)
        exp = int(claims.get("exp") or 0)
        if exp and exp <= time.time():
            s = await self._refresh_force(refresh_token)
            return AuthResponse(s.user, s)
        user = User.from_dict(await self._req("GET", "/user", token=access_token))
        s = Session(
            access_token=access_token,
            refresh_token=refresh_token,
            expires_in=max(0, exp - int(time.time())),
            expires_at=exp or int(time.time()) + 3600,
            user=user,
        )
        await self._set_session(s, "SIGNED_IN")
        return AuthResponse(user, s)

    async def close(self) -> None:
        """Stop the background refresh. The session stays in the storage."""
        self._cancel_refresh()

    # -- sign up and in --

    def _result(self, d: Any) -> tuple[User | None, Session | None]:
        if isinstance(d, dict) and d.get("access_token"):
            s = Session.from_dict(d)
            return s.user, s
        if isinstance(d, dict) and d.get("user"):
            return User.from_dict(d["user"]), None
        if isinstance(d, dict) and d.get("id"):
            return User.from_dict(d), None
        return None, None

    async def sign_up(
        self,
        *,
        password: str,
        email: str | None = None,
        phone: str | None = None,
        data: Mapping[str, Any] | None = None,
        redirect_to: str | None = None,
        channel: Literal["sms", "whatsapp"] = "sms",
        captcha_token: str | None = None,
    ) -> AuthResponse:
        """Create a user. With e-mail confirmation on, the answer has a user and no session."""
        if not email and not phone:
            raise AuthError("Give an email or a phone number", status=400, code="validation_failed")
        body: dict[str, Any] = {"password": password, "data": dict(data or {}), **_captcha(captcha_token)}
        if email:
            body["email"] = email
        else:
            body["phone"] = phone
            body["channel"] = channel
        d = await self._req("POST", "/signup", params={"redirect_to": redirect_to} if redirect_to else None, body=body)
        user, session = self._result(d)
        if session:
            await self._set_session(session, "SIGNED_IN")
        return AuthResponse(user, session)

    async def sign_in_with_password(
        self, *, password: str, email: str | None = None, phone: str | None = None, captcha_token: str | None = None
    ) -> AuthResponse:
        if not email and not phone:
            raise AuthError("Give an email or a phone number", status=400, code="validation_failed")
        body: dict[str, Any] = {"password": password, **_captcha(captcha_token)}
        body["email" if email else "phone"] = email or phone
        d = await self._req("POST", "/token", params={"grant_type": "password"}, body=body)
        s = Session.from_dict(d)
        await self._set_session(s, "SIGNED_IN")
        return AuthResponse(s.user, s)

    async def sign_in_with_otp(
        self,
        *,
        email: str | None = None,
        phone: str | None = None,
        create_user: bool = True,
        data: Mapping[str, Any] | None = None,
        redirect_to: str | None = None,
        channel: Literal["sms", "whatsapp"] = "sms",
        captcha_token: str | None = None,
    ) -> OtpResponse:
        """Send a magic link or a one-time code. Finish with :meth:`verify_otp`."""
        if not email and not phone:
            raise AuthError("Give an email or a phone number", status=400, code="validation_failed")
        body: dict[str, Any] = {"create_user": create_user, "data": dict(data or {}), **_captcha(captcha_token)}
        if email:
            body["email"] = email
        else:
            body["phone"] = phone
            body["channel"] = channel
        d = await self._req("POST", "/otp", params={"redirect_to": redirect_to} if redirect_to else None, body=body)
        return OtpResponse(message_id=(d or {}).get("message_id") if isinstance(d, dict) else None)

    async def verify_otp(
        self,
        *,
        type: Literal["signup", "magiclink", "recovery", "invite", "email", "email_change", "sms", "phone_change"],
        token: str | None = None,
        token_hash: str | None = None,
        email: str | None = None,
        phone: str | None = None,
        redirect_to: str | None = None,
        captcha_token: str | None = None,
    ) -> AuthResponse:
        """Check a code (``token`` with ``email`` or ``phone``) or a link hash (``token_hash``)."""
        body: dict[str, Any] = {"type": type, **_captcha(captcha_token)}
        if token_hash:
            body["token_hash"] = token_hash
        else:
            body["token"] = token
            if email:
                body["email"] = email
            if phone:
                body["phone"] = phone
        d = await self._req("POST", "/verify", params={"redirect_to": redirect_to} if redirect_to else None, body=body)
        user, session = self._result(d)
        if session:
            await self._set_session(session, "SIGNED_IN")
        return AuthResponse(user, session)

    async def sign_in_with_id_token(
        self, *, provider: str, token: str, access_token: str | None = None, nonce: str | None = None
    ) -> AuthResponse:
        """Sign in with an ID token that a native SDK (Google, Apple) gave you."""
        body = {"provider": provider, "id_token": token, "access_token": access_token, "nonce": nonce}
        d = await self._req("POST", "/token", params={"grant_type": "id_token"}, body={k: v for k, v in body.items() if v})
        s = Session.from_dict(d)
        await self._set_session(s, "SIGNED_IN")
        return AuthResponse(s.user, s)

    def sign_in_with_oauth(
        self,
        *,
        provider: str,
        redirect_to: str | None = None,
        scopes: str | None = None,
        query_params: Mapping[str, str] | None = None,
    ) -> OAuthResponse:
        """Build the URL that starts an OAuth sign-in. Open it in a browser. No request is sent.

        The server redirects back to ``redirect_to`` with the tokens in the URL fragment.
        Give that URL to :meth:`get_session_from_url`.
        """
        q: dict[str, str] = {"provider": provider}
        if redirect_to:
            q["redirect_to"] = redirect_to
        if scopes:
            q["scopes"] = scopes
        if query_params:
            q.update(query_params)
        return OAuthResponse(provider, f"{self._url}/authorize?{urlencode(q)}")

    async def get_session_from_url(self, url: str) -> AuthResponse:
        """Finish an OAuth or magic-link sign-in from the URL the server redirected to."""
        u = urlparse(url)
        params = dict(parse_qsl(u.fragment)) or dict(parse_qsl(u.query))
        if "error" in params or "error_description" in params:
            raise AuthError(params.get("error_description") or params.get("error") or "Sign-in failed", code=params.get("error_code") or params.get("error"))
        if "access_token" not in params:
            raise AuthError("The URL has no access_token", status=400, code="no_token")
        res = await self.set_session(params["access_token"], params.get("refresh_token", ""))
        if res.session:
            res.session.provider_token = params.get("provider_token")
            res.session.provider_refresh_token = params.get("provider_refresh_token")
        return res

    async def sign_in_anonymously(self, *, data: Mapping[str, Any] | None = None, captcha_token: str | None = None) -> AuthResponse:
        """Create an anonymous user. The server must allow it."""
        d = await self._req("POST", "/signup", body={"data": dict(data or {}), **_captcha(captcha_token)})
        user, session = self._result(d)
        if not session:
            raise AuthError("The server did not return a session", status=400)
        await self._set_session(session, "SIGNED_IN")
        return AuthResponse(user, session)

    async def sign_out(self, *, scope: Literal["global", "local", "others"] = "global") -> None:
        """End the session. The local session is always removed, even if the server cannot be reached."""
        await self._load()
        s = self._session
        err: AuthError | None = None
        if s is not None:
            try:
                await self._req("POST", "/logout", params={"scope": scope}, token=s.access_token)
            except AuthError as e:
                if e.status not in (401, 403, 404):
                    err = e
            except NetworkError:
                pass
        if scope != "others":
            await self._clear()
        if err:
            raise err

    # -- user --

    async def get_user(self, jwt: str | None = None) -> UserResponse:
        """Ask the server for the user. Without ``jwt`` it uses the session token."""
        if jwt:
            d = await self._req("GET", "/user", token=jwt)
        else:
            d = await self._user_req("GET", "/user")
        return UserResponse(User.from_dict(d))

    async def update_user(
        self,
        *,
        email: str | None = None,
        phone: str | None = None,
        password: str | None = None,
        data: Mapping[str, Any] | None = None,
        nonce: str | None = None,
    ) -> UserResponse:
        body = {k: v for k, v in {"email": email, "phone": phone, "password": password, "data": dict(data) if data is not None else None, "nonce": nonce}.items() if v is not None}
        d = await self._user_req("PUT", "/user", body=body)
        user = User.from_dict(d)
        if self._session:
            self._session.user = user
            await self._set_session(self._session, "USER_UPDATED")
        return UserResponse(user)

    async def reset_password_for_email(self, email: str, *, redirect_to: str | None = None, captcha_token: str | None = None) -> None:
        await self._req(
            "POST", "/recover", params={"redirect_to": redirect_to} if redirect_to else None, body={"email": email, **_captcha(captcha_token)}
        )

    async def resend(
        self,
        *,
        type: Literal["signup", "email_change", "sms", "phone_change"],
        email: str | None = None,
        phone: str | None = None,
        redirect_to: str | None = None,
        captcha_token: str | None = None,
    ) -> OtpResponse:
        body: dict[str, Any] = {"type": type, **_captcha(captcha_token)}
        body["email" if email else "phone"] = email or phone
        d = await self._req("POST", "/resend", params={"redirect_to": redirect_to} if redirect_to else None, body=body)
        return OtpResponse(message_id=(d or {}).get("message_id") if isinstance(d, dict) else None)

    # -- claims --

    async def get_claims(self) -> dict[str, Any] | None:
        """The claims of the session token. Read from the token, no signature check, no request."""
        s = await self.get_session()
        return decode_jwt(s.access_token) if s else None


class AsyncAuthMFA:
    """Multi-factor authentication with TOTP apps. Reach it as ``client.auth.mfa``."""

    _ks_proxy = True

    def __init__(self, auth: AsyncAuth) -> None:
        self._a = auth

    async def enroll(self, *, friendly_name: str | None = None, issuer: str | None = None) -> dict[str, Any]:
        """Start a TOTP enrollment. The answer has ``id`` and ``totp`` (``qr_code``, ``secret``, ``uri``)."""
        body = {"factor_type": "totp", "friendly_name": friendly_name, "issuer": issuer}
        return await self._a._user_req("POST", "/factors", body={k: v for k, v in body.items() if v})  # type: ignore[no-any-return]

    async def challenge(self, factor_id: str) -> dict[str, Any]:
        return await self._a._user_req("POST", f"/factors/{factor_id}/challenge")  # type: ignore[no-any-return]

    async def verify(self, *, factor_id: str, challenge_id: str, code: str) -> AuthResponse:
        """Check a code. On success the session gets a new token with ``aal2``."""
        d = await self._a._user_req("POST", f"/factors/{factor_id}/verify", body={"challenge_id": challenge_id, "code": code})
        s = Session.from_dict(d)
        await self._a._set_session(s, "SIGNED_IN")
        return AuthResponse(s.user, s)

    async def challenge_and_verify(self, *, factor_id: str, code: str) -> AuthResponse:
        ch = await self.challenge(factor_id)
        return await self.verify(factor_id=factor_id, challenge_id=ch["id"], code=code)

    async def unenroll(self, factor_id: str) -> None:
        await self._a._user_req("DELETE", f"/factors/{factor_id}")

    async def list_factors(self) -> list[dict[str, Any]]:
        u = await self._a.get_user()
        return [f for f in u.user.factors if f.get("status") == "verified"]

    async def get_authenticator_assurance_level(self) -> dict[str, Any]:
        """``{"current_level", "next_level", "current_authentication_methods"}`` from the session token."""
        s = await self._a.get_session()
        if s is None:
            raise AuthSessionMissingError()
        claims = decode_jwt(s.access_token)
        current = claims.get("aal") or "aal1"
        verified = [f for f in ((await self._a.get_user()).user.factors) if f.get("status") == "verified"]
        nxt = "aal2" if verified else current
        return {"current_level": current, "next_level": nxt, "current_authentication_methods": claims.get("amr") or []}


class AsyncAuthAdmin:
    """User management. It needs the ``service_role`` key. Reach it as ``client.auth.admin``.

    Never use these calls in code that runs on a user's device.
    """

    _ks_proxy = True

    def __init__(self, auth: AsyncAuth) -> None:
        self._a = auth

    async def _call(self, method: str, path: str, *, params: Any = None, body: Any = None) -> Any:
        # The admin API checks the key of the project, not the session token.
        return await self._a._req(method, f"/admin{path}", params=params, body=body, token=False)

    async def list_users(self, *, page: int = 1, per_page: int = 50) -> UserList:
        r = await self._a._http.request(
            "GET", f"{self._a._url}/admin/users", params={"page": page, "per_page": per_page}, token=self._a._http.key
        )
        if r.status_code >= 400:
            raise _auth_error(r)
        d = r.json()
        users = [User.from_dict(u) for u in (d.get("users") if isinstance(d, dict) else d) or []]
        total = int(r.headers["x-total-count"]) if r.headers.get("x-total-count", "").isdigit() else None
        nxt = last = None
        for part in r.headers.get("link", "").split(","):
            if 'rel="next"' in part and "page=" in part:
                nxt = int(part.split("page=")[1].split("&")[0].split(">")[0])
            if 'rel="last"' in part and "page=" in part:
                last = int(part.split("page=")[1].split("&")[0].split(">")[0])
        return UserList(users, total, nxt, last)

    async def get_user_by_id(self, user_id: str) -> UserResponse:
        return UserResponse(User.from_dict(await self._call("GET", f"/users/{user_id}")))

    async def create_user(
        self,
        *,
        email: str | None = None,
        phone: str | None = None,
        password: str | None = None,
        email_confirm: bool = False,
        phone_confirm: bool = False,
        user_metadata: Mapping[str, Any] | None = None,
        app_metadata: Mapping[str, Any] | None = None,
        ban_duration: str | None = None,
    ) -> UserResponse:
        body: dict[str, Any] = {
            "email": email,
            "phone": phone,
            "password": password,
            "email_confirm": email_confirm,
            "phone_confirm": phone_confirm,
            "user_metadata": dict(user_metadata) if user_metadata is not None else None,
            "app_metadata": dict(app_metadata) if app_metadata is not None else None,
            "ban_duration": ban_duration,
        }
        d = await self._call("POST", "/users", body={k: v for k, v in body.items() if v is not None})
        return UserResponse(User.from_dict(d))

    async def update_user_by_id(self, user_id: str, **attributes: Any) -> UserResponse:
        """Change a user. Keys: ``email``, ``phone``, ``password``, ``email_confirm``, ``user_metadata``, ``app_metadata``, ``ban_duration``."""
        d = await self._call("PUT", f"/users/{user_id}", body=attributes)
        return UserResponse(User.from_dict(d))

    async def delete_user(self, user_id: str, *, should_soft_delete: bool = False) -> None:
        await self._call("DELETE", f"/users/{user_id}", body={"should_soft_delete": should_soft_delete})

    async def invite_user_by_email(self, email: str, *, data: Mapping[str, Any] | None = None, redirect_to: str | None = None) -> UserResponse:
        d = await self._call("POST", "/invite", params={"redirect_to": redirect_to} if redirect_to else None, body={"email": email, "data": dict(data or {})})
        return UserResponse(User.from_dict(d))

    async def generate_link(
        self,
        *,
        type: Literal["signup", "invite", "magiclink", "recovery", "email_change_current", "email_change_new"],
        email: str,
        password: str | None = None,
        new_email: str | None = None,
        data: Mapping[str, Any] | None = None,
        redirect_to: str | None = None,
    ) -> GenerateLinkResponse:
        body: dict[str, Any] = {"type": type, "email": email, "password": password, "new_email": new_email, "data": dict(data) if data else None, "redirect_to": redirect_to}
        d = await self._call("POST", "/generate_link", body={k: v for k, v in body.items() if v is not None})
        return GenerateLinkResponse(
            action_link=d.get("action_link", ""),
            email_otp=d.get("email_otp"),
            hashed_token=d.get("hashed_token"),
            redirect_to=d.get("redirect_to"),
            verification_type=d.get("verification_type"),
            user=User.from_dict(d),
        )


__all__ = [
    "AsyncAuth",
    "AsyncAuthAdmin",
    "AsyncAuthMFA",
    "AuthError",
    "AuthResponse",
    "AuthSubscription",
    "FileStorage",
    "GenerateLinkResponse",
    "KilerstackError",
    "MemoryStorage",
    "OAuthResponse",
    "OtpResponse",
    "Session",
    "SessionStorage",
    "User",
    "UserList",
    "UserResponse",
    "decode_jwt",
]
