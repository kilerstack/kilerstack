from __future__ import annotations

import json
from collections.abc import Callable

import httpx
import pytest

from kilerstack import AsyncClient, ClientOptions

URL = "https://proj.example.com"
KEY = "anon-key-for-tests"

Handler = Callable[[httpx.Request], httpx.Response]


class Recorder:
    """A fake server: records every request and answers with ``handler``."""

    def __init__(self) -> None:
        self.requests: list[httpx.Request] = []
        self.handler: Handler = lambda r: httpx.Response(200, json={})

    def __call__(self, request: httpx.Request) -> httpx.Response:
        self.requests.append(request)
        return self.handler(request)

    @property
    def last(self) -> httpx.Request:
        return self.requests[-1]

    def json(self, i: int = -1) -> object:
        return json.loads(self.requests[i].content)


@pytest.fixture
def rec() -> Recorder:
    return Recorder()


@pytest.fixture
async def client(rec: Recorder):
    http = httpx.AsyncClient(transport=httpx.MockTransport(rec))
    c = AsyncClient(URL, KEY, ClientOptions(http_client=http, persist_session=False, auto_refresh_token=False))
    yield c
    await c.aclose()
    await http.aclose()


def make_jwt(claims: dict) -> str:
    import base64

    def b(o: object) -> str:
        return base64.urlsafe_b64encode(json.dumps(o).encode()).rstrip(b"=").decode()

    return f"{b({'alg': 'HS256', 'typ': 'JWT'})}.{b(claims)}.sig"


def token_response(expires_in: int = 3600, user_id: str = "u1", access: str | None = None, refresh: str = "r1") -> dict:
    import time

    return {
        "access_token": access or make_jwt({"sub": user_id, "role": "authenticated", "exp": int(time.time()) + expires_in}),
        "refresh_token": refresh,
        "expires_in": expires_in,
        "token_type": "bearer",
        "user": {"id": user_id, "email": "a@example.com", "app_metadata": {}, "user_metadata": {}},
    }
