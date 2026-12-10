"""The sync client: the async implementation runs on a private event loop thread.

Every public object of the library has the attribute ``_ks_proxy = True``. The proxy wraps such an object:
a coroutine that it returns is run to the end on the loop thread, and a library object that it returns is
wrapped again. Callbacks that you register on a sync client run on the loop thread. Keep them short.
"""

from __future__ import annotations

import asyncio
import functools
import inspect
import threading
from collections.abc import Awaitable
from typing import Any, TypeVar

T = TypeVar("T")


class LoopThread:
    """An event loop on a daemon thread."""

    def __init__(self) -> None:
        self.loop = asyncio.new_event_loop()
        ready = threading.Event()

        def run() -> None:
            asyncio.set_event_loop(self.loop)
            self.loop.call_soon(ready.set)
            self.loop.run_forever()

        self.thread = threading.Thread(target=run, name="kilerstack-loop", daemon=True)
        self.thread.start()
        ready.wait()

    def run(self, awaitable: Awaitable[T], timeout: float | None = None) -> T:
        if threading.current_thread() is self.thread:
            close = getattr(awaitable, "close", None)
            if close:
                close()  # the coroutine will not run
            raise RuntimeError(
                "A sync call was made on the kilerstack loop thread (inside a callback). "
                "Use the async client for this, or start a new thread."
            )

        async def wrapper() -> T:
            return await awaitable

        fut = asyncio.run_coroutine_threadsafe(wrapper(), self.loop)
        return fut.result(timeout)

    def close(self) -> None:
        if self.loop.is_closed():
            return
        self.loop.call_soon_threadsafe(self.loop.stop)
        self.thread.join(timeout=5)
        if not self.thread.is_alive():
            self.loop.close()


def wrap(obj: Any, runner: LoopThread) -> Any:
    if getattr(type(obj), "_ks_proxy", False):
        return SyncProxy(obj, runner)
    return obj


class SyncProxy:
    """Blocking view of a library object."""

    __slots__ = ("_target", "_runner")

    def __init__(self, target: Any, runner: LoopThread) -> None:
        object.__setattr__(self, "_target", target)
        object.__setattr__(self, "_runner", runner)

    def __getattr__(self, name: str) -> Any:
        attr = getattr(self._target, name)
        if callable(attr) and not isinstance(attr, type):
            runner = self._runner

            @functools.wraps(attr)
            def call(*args: Any, **kwargs: Any) -> Any:
                result = attr(*args, **kwargs)
                if inspect.isawaitable(result):
                    result = runner.run(result)
                return wrap(result, runner)

            return call
        return wrap(attr, self._runner)

    def __setattr__(self, name: str, value: Any) -> None:
        setattr(self._target, name, value)

    def __repr__(self) -> str:
        return f"<sync {self._target!r}>"

    def __dir__(self) -> list[str]:
        return dir(self._target)
