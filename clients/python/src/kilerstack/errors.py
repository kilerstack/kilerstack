"""Error classes. Every error of the library derives from :class:`KilerstackError`."""

from __future__ import annotations

from typing import Any


class KilerstackError(Exception):
    """Base class of all errors raised by this library."""

    def __init__(self, message: str = "") -> None:
        super().__init__(message)
        self.message = message

    def __str__(self) -> str:
        return self.message


class NetworkError(KilerstackError):
    """The request did not reach the server, or the answer did not come back."""


# ---- auth -----------------------------------------------------------------


class AuthError(KilerstackError):
    """The auth service refused a request."""

    def __init__(self, message: str, status: int | None = None, code: str | None = None) -> None:
        super().__init__(message)
        self.status = status
        self.code = code


class AuthSessionMissingError(AuthError):
    """The call needs a signed-in user and there is no session."""

    def __init__(self) -> None:
        super().__init__("Auth session missing", status=400, code="session_missing")


class AuthInvalidTokenError(AuthError):
    """A token could not be read."""


# ---- REST -----------------------------------------------------------------


class APIError(KilerstackError):
    """PostgREST answered with an error. The fields are the ones PostgREST sends."""

    def __init__(
        self,
        message: str,
        *,
        code: str | None = None,
        details: str | None = None,
        hint: str | None = None,
        status: int | None = None,
    ) -> None:
        super().__init__(message)
        self.code = code
        self.details = details
        self.hint = hint
        self.status = status

    def to_dict(self) -> dict[str, Any]:
        return {"message": self.message, "code": self.code, "details": self.details, "hint": self.hint}

    def __repr__(self) -> str:
        return f"APIError(code={self.code!r}, message={self.message!r}, details={self.details!r}, hint={self.hint!r})"


# ---- storage --------------------------------------------------------------


class StorageError(KilerstackError):
    def __init__(self, message: str, status: int | None = None, code: str | None = None) -> None:
        super().__init__(message)
        self.status = status
        self.code = code


# ---- functions ------------------------------------------------------------


class FunctionsError(KilerstackError):
    """Base class of Edge Function errors."""


class FunctionsHttpError(FunctionsError):
    """The function answered with a status outside 200-299."""

    def __init__(self, status: int, body: Any, headers: dict[str, str] | None = None) -> None:
        text = body.get("error") or body.get("message") if isinstance(body, dict) else None
        super().__init__(str(text) if text else f"Edge Function returned a non-2xx status code ({status})")
        self.status = status
        self.body = body
        self.headers = headers or {}


class FunctionsRelayError(FunctionsError):
    """The function runtime (not the function) failed. The server sets ``x-relay-error``."""

    def __init__(self, status: int, body: Any) -> None:
        super().__init__(f"Relay error invoking the Edge Function ({status})")
        self.status = status
        self.body = body


class FunctionsFetchError(FunctionsError):
    """The request never reached the function (network, DNS, timeout)."""


# ---- realtime -------------------------------------------------------------


class RealtimeError(KilerstackError):
    """A realtime channel could not join or a push failed."""
