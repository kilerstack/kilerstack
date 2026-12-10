"""Edge Functions: ``/functions/v1``."""

from __future__ import annotations

import json as jsonlib
from collections.abc import Mapping
from dataclasses import dataclass, field
from typing import Any

from ._http import HttpClient
from .errors import (
    FunctionsFetchError,
    FunctionsHttpError,
    FunctionsRelayError,
    NetworkError,
)


@dataclass
class FunctionsResponse:
    """The answer of a function. ``data`` is parsed JSON, a string (``text/*``) or bytes."""

    data: Any
    status_code: int
    headers: dict[str, str] = field(default_factory=dict)


def _parse(content_type: str, content: bytes) -> Any:
    if not content:
        return None
    ct = content_type.split(";")[0].strip().lower()
    if ct == "application/json" or ct.endswith("+json"):
        if not content:
            return None
        try:
            return jsonlib.loads(content)
        except ValueError:
            return content.decode(errors="replace")
    if ct.startswith("text/"):
        return content.decode(errors="replace")
    return content


class AsyncFunctions:
    """Call Edge Functions. Reach it as ``client.functions``."""

    _ks_proxy = True

    def __init__(self, url: str, http: HttpClient) -> None:
        self._url = url.rstrip("/")
        self._http = http

    async def invoke(
        self,
        name: str,
        *,
        body: Any = None,
        headers: Mapping[str, str] | None = None,
        method: str = "POST",
        timeout: float | None = None,
    ) -> FunctionsResponse:
        """Call function ``name``.

        ``body`` can be a dict or list (sent as JSON), a ``str`` (``text/plain``) or ``bytes``
        (``application/octet-stream``). Set ``Content-Type`` in ``headers`` to override.
        Raises :class:`FunctionsHttpError` for a status outside 200-299,
        :class:`FunctionsRelayError` when the runtime failed, and :class:`FunctionsFetchError`
        when the request did not get an answer.
        """
        h: dict[str, str] = dict(headers or {})
        has_ct = any(k.lower() == "content-type" for k in h)
        kw: dict[str, Any] = {}
        if body is not None:
            if isinstance(body, (bytes, bytearray, memoryview)):
                kw["content"] = bytes(body)
                if not has_ct:
                    h["Content-Type"] = "application/octet-stream"
            elif isinstance(body, str):
                kw["content"] = body.encode()
                if not has_ct:
                    h["Content-Type"] = "text/plain"
            else:
                kw["content"] = jsonlib.dumps(body, separators=(",", ":")).encode()
                if not has_ct:
                    h["Content-Type"] = "application/json"
        if timeout is not None:
            kw["timeout"] = timeout
        try:
            r = await self._http.request(method.upper(), f"{self._url}/{name.strip('/')}", headers=h, **kw)
        except NetworkError as e:
            raise FunctionsFetchError(str(e)) from e
        data = _parse(r.headers.get("content-type", ""), r.content)
        if r.headers.get("x-relay-error") == "true":
            raise FunctionsRelayError(r.status_code, data)
        if not 200 <= r.status_code < 300:
            raise FunctionsHttpError(r.status_code, data, dict(r.headers))
        return FunctionsResponse(data, r.status_code, dict(r.headers))
