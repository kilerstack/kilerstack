"""The clients: :class:`AsyncClient` (asyncio) and :class:`Client` (blocking)."""

from __future__ import annotations

from collections.abc import Mapping
from dataclasses import dataclass, field
from typing import Any
from urllib.parse import urlparse

import httpx

from ._http import HttpClient
from ._sync import LoopThread, SyncProxy
from .auth import STORAGE_KEY, AsyncAuth, Session, SessionStorage
from .functions import AsyncFunctions
from .realtime import RealtimeClient
from .rest import Count, QueryBuilder, RestClient
from .storage import AsyncStorage


@dataclass
class ClientOptions:
    """Settings of a client. Every field has a default."""

    #: Postgres schema for ``from_`` and ``rpc``. ``None`` uses the server default (``public``).
    schema: str | None = None
    #: Headers that go with every request.
    headers: dict[str, str] = field(default_factory=dict)
    #: Refresh the access token in the background before it expires.
    auto_refresh_token: bool = True
    #: Keep the session in ``storage``.
    persist_session: bool = True
    #: Where the session is kept. ``None`` is memory.
    storage: SessionStorage | None = None
    storage_key: str = STORAGE_KEY
    #: Seconds. Applies to every HTTP request.
    timeout: float = 60.0
    #: ``True``: REST errors raise :class:`APIError`. ``False``: ``execute()`` returns ``APIResponse(error=...)``.
    raise_on_error: bool = True
    #: Your own ``httpx.AsyncClient`` (proxy, mTLS, a mock transport in tests). You close it.
    http_client: httpx.AsyncClient | None = None
    #: Settings of the realtime socket: ``heartbeat_interval``, ``timeout``, ``reconnect_delays``, ``auto_reconnect``, ``params``.
    realtime: dict[str, Any] = field(default_factory=dict)


def _check(url: str, key: str) -> str:
    if not url or not key:
        raise ValueError("url and key are required")
    u = urlparse(url)
    if u.scheme not in ("http", "https") or not u.netloc:
        raise ValueError("url must be the project URL, for example https://abc.example.com or http://127.0.0.1:8000/p/abc")
    return url.rstrip("/")


class AsyncClient:
    """A client for one project. Use it in ``async`` code.

    ``client.auth``, ``client.storage``, ``client.functions`` and ``client.realtime`` are the modules.
    ``client.from_("table")``, ``client.rpc("fn")`` and ``client.schema("name")`` are the REST calls.
    """

    _ks_proxy = True

    def __init__(self, url: str, key: str, options: ClientOptions | None = None) -> None:
        o = options or ClientOptions()
        self.url = _check(url, key)
        self.options = o
        self._http = HttpClient(
            key=key,
            token_provider=lambda: self.auth.access_token(),
            headers=o.headers,
            timeout=o.timeout,
            client=o.http_client,
        )
        self.auth = AsyncAuth(
            url=f"{self.url}/auth/v1",
            http=self._http,
            storage=o.storage,
            storage_key=o.storage_key,
            auto_refresh_token=o.auto_refresh_token,
            persist_session=o.persist_session,
        )
        self.storage = AsyncStorage(f"{self.url}/storage/v1", self._http)
        self.functions = AsyncFunctions(f"{self.url}/functions/v1", self._http)
        self._rest = RestClient(self._http, f"{self.url}/rest/v1", schema=o.schema, raise_on_error=o.raise_on_error)
        self.realtime = RealtimeClient(
            f"{self.url}/realtime/v1",
            key,
            http=self._http,
            token_provider=lambda: self.auth.access_token(),
            **o.realtime,
        )
        self._auth_sub = self.auth.on_auth_state_change(self._on_auth)

    async def _on_auth(self, event: str, session: Session | None) -> None:
        if event in ("SIGNED_IN", "TOKEN_REFRESHED"):
            await self.realtime.set_auth(session.access_token if session else None)
        elif event == "SIGNED_OUT":
            await self.realtime.set_auth(None)

    # -- REST --

    def from_(self, table: str) -> QueryBuilder:
        """Start a query on ``table``."""
        return self._rest.from_(table)

    table = from_

    def rpc(
        self,
        fn: str,
        params: Mapping[str, Any] | None = None,
        *,
        head: bool = False,
        get: bool = False,
        count: Count | None = None,
    ) -> QueryBuilder:
        return self._rest.rpc(fn, params, head=head, get=get, count=count)

    def schema(self, name: str) -> RestClient:
        """REST calls on another Postgres schema (it must be exposed by the project)."""
        return self._rest.schema(name)

    # -- life cycle --

    async def aclose(self) -> None:
        """Close sockets and connections. The session stays in the storage."""
        self._auth_sub.unsubscribe()
        await self.realtime.close()
        await self.auth.close()
        await self._http.aclose()

    async def __aenter__(self) -> AsyncClient:
        return self

    async def __aexit__(self, *exc: object) -> None:
        await self.aclose()


class Client(SyncProxy):
    """A client for one project. Use it in blocking code.

    It has the same modules and methods as :class:`AsyncClient`, without ``await``. It runs the async code on a
    background thread. Realtime callbacks run on that thread too: keep them short.
    """

    __slots__ = ()

    def __init__(self, url: str, key: str, options: ClientOptions | None = None) -> None:
        super().__init__(AsyncClient(url, key, options), LoopThread())

    def close(self) -> None:
        """Close sockets and connections, and stop the background thread."""
        try:
            self._runner.run(self._target.aclose(), timeout=15)
        finally:
            self._runner.close()

    def __enter__(self) -> Client:
        return self

    def __exit__(self, *exc: object) -> None:
        self.close()


def create_client(url: str, key: str, options: ClientOptions | None = None) -> Client:
    """Create a blocking client. ``url`` is the project URL, ``key`` the anon or service_role key."""
    return Client(url, key, options)


def create_async_client(url: str, key: str, options: ClientOptions | None = None) -> AsyncClient:
    """Create an async client."""
    return AsyncClient(url, key, options)
