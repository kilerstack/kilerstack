"""One HTTP layer for every module: base headers, the bearer token and error mapping."""

from __future__ import annotations

from collections.abc import Awaitable, Callable, Mapping
from typing import Any

import httpx

from ._version import __version__
from .errors import NetworkError

Params = Any  # a mapping or a list of (name, value) pairs; httpx checks the types
TokenProvider = Callable[[], Awaitable[str]]

_UNSET: Any = object()
CLIENT_INFO = f"kilerstack-py/{__version__}"


class HttpClient:
    """Wraps ``httpx.AsyncClient``. The bearer token comes from ``token_provider`` on every call."""

    def __init__(
        self,
        *,
        key: str,
        token_provider: TokenProvider,
        headers: Mapping[str, str] | None = None,
        timeout: float | httpx.Timeout | None = 60.0,
        client: httpx.AsyncClient | None = None,
    ) -> None:
        self.key = key
        self._token_provider = token_provider
        self._base_headers = {"apikey": key, "X-Client-Info": CLIENT_INFO, **(headers or {})}
        self._owns_client = client is None
        self._client = client or httpx.AsyncClient(timeout=timeout, follow_redirects=False)
        self.timeout = timeout

    async def request(
        self,
        method: str,
        url: str,
        *,
        params: Params = None,
        headers: Mapping[str, str] | None = None,
        json: Any = _UNSET,
        content: bytes | str | Any = None,
        data: Mapping[str, Any] | None = None,
        token: str | None | bool = True,
        timeout: float | None | Any = _UNSET,
    ) -> httpx.Response:
        """Send a request.

        ``token=True`` sends the session token (or the project key). ``token="x"`` sends ``x``.
        ``token=False`` sends no ``Authorization`` header.
        """
        h: dict[str, str] = dict(self._base_headers)
        if token is True:
            h["Authorization"] = f"Bearer {await self._token_provider()}"
        elif isinstance(token, str):
            h["Authorization"] = f"Bearer {token}"
        if headers:
            h.update(headers)
        kw: dict[str, Any] = {}
        if json is not _UNSET:
            kw["json"] = json
        if content is not None:
            kw["content"] = content
        if data is not None:
            kw["data"] = data
        if timeout is not _UNSET:
            kw["timeout"] = timeout
        try:
            return await self._client.request(method, url, params=params, headers=h, **kw)
        except httpx.TimeoutException as e:
            raise NetworkError(f"Request timed out: {method} {_redact(url)}") from e
        except httpx.HTTPError as e:
            raise NetworkError(f"Request failed: {method} {_redact(url)}: {type(e).__name__}") from e

    async def aclose(self) -> None:
        if self._owns_client:
            await self._client.aclose()


def _redact(url: str) -> str:
    """Drop the query string from a URL before it goes into a message (it can hold tokens)."""
    return url.split("?", 1)[0]
