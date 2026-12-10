"""REST: ``/rest/v1`` (PostgREST). A query builder in the style of supabase-js."""

from __future__ import annotations

import json
import re
from collections.abc import Iterable, Mapping, Sequence
from dataclasses import dataclass
from datetime import date, datetime
from typing import Any, Generic, Literal, TypeVar

from ._http import HttpClient
from .errors import APIError

T = TypeVar("T")
Count = Literal["exact", "planned", "estimated"]
Returning = Literal["representation", "minimal"]
Self = Any  # builder methods return the builder


@dataclass
class APIResponse(Generic[T]):
    """What :meth:`QueryBuilder.execute` returns.

    ``data`` is a list of rows, one row (after ``single``), a string (after ``csv``), the result of an
    ``rpc`` call, or ``None``. ``error`` is set only on clients created with ``raise_on_error=False``.
    """

    data: T | None
    count: int | None = None
    error: APIError | None = None


def _fmt(v: Any) -> str:
    if v is None:
        return "null"
    if isinstance(v, bool):
        return "true" if v else "false"
    if isinstance(v, (datetime, date)):
        return v.isoformat()
    if isinstance(v, (dict, list)):
        return json.dumps(v, separators=(",", ":"))
    return str(v)


_NEEDS_QUOTE = re.compile(r'[,()"\\\s]')


def _item(v: Any) -> str:
    """One element of an ``in.(...)`` list or a ``{...}`` array literal."""
    s = _fmt(v)
    if s == "" or _NEEDS_QUOTE.search(s):
        return '"' + s.replace("\\", "\\\\").replace('"', '\\"') + '"'
    return s


def _clean_columns(columns: str) -> str:
    """Remove spaces outside double quotes, like supabase-js."""
    out: list[str] = []
    quoted = False
    for ch in columns:
        if ch == '"':
            quoted = not quoted
        if ch.isspace() and not quoted:
            continue
        out.append(ch)
    return "".join(out)


def _array_literal(v: Any) -> str:
    """The value of ``cs``, ``cd`` and ``ov``: a list becomes ``{a,b}``, a dict or a string stays as it is."""
    if isinstance(v, str):
        return v
    if isinstance(v, Mapping):
        return json.dumps(v, separators=(",", ":"))
    return "{" + ",".join(_item(x) for x in v) + "}"


def _error_from(r: Any) -> APIError:
    try:
        b = r.json()
    except ValueError:
        b = None
    if isinstance(b, dict):
        return APIError(
            str(b.get("message") or b.get("error") or f"Request failed ({r.status_code})"),
            code=b.get("code") if b.get("code") is None else str(b.get("code")),
            details=b.get("details"),
            hint=b.get("hint"),
            status=r.status_code,
        )
    text = r.text[:300] if r.content else ""
    return APIError(text or f"Request failed ({r.status_code})", status=r.status_code)


class QueryBuilder:
    """Build a request with chained calls, then ``await ....execute()``.

    Start with ``client.from_("table")`` and call ``select``, ``insert``, ``update``, ``upsert`` or ``delete``,
    or start with ``client.rpc("function")``.
    """

    _ks_proxy = True

    def __init__(self, http: HttpClient, url: str, *, schema: str | None, raise_on_error: bool, table: str | None = None) -> None:
        self._http = http
        self._url = url
        self._schema = schema
        self._raise = raise_on_error
        self._table = table
        self._method = "GET"
        self._params: list[tuple[str, str]] = []
        self._headers: dict[str, str] = {}
        self._body: Any = None
        self._prefer: list[str] = []
        self._head = False
        self._mode: Literal["list", "single", "maybe", "csv"] = "list"
        self._orders: list[tuple[str | None, str]] = []  # (referenced table or None, "col.desc")
        self._explicit_select = False

    # -- verbs --

    def select(self, columns: str = "*", *, count: Count | None = None, head: bool = False) -> Self:
        """Read rows. After ``insert``, ``update``, ``upsert`` or ``delete`` it picks the returned columns."""
        if self._method == "GET":
            self._head = head
            if head:
                self._method = "HEAD"
        else:
            self._set_prefer("return", "representation")
        self._params = [p for p in self._params if p[0] != "select"]
        self._params.append(("select", _clean_columns(columns)))
        self._explicit_select = True
        if count:
            self._set_prefer("count", count)
        return self

    def insert(
        self,
        values: Mapping[str, Any] | Sequence[Mapping[str, Any]],
        *,
        count: Count | None = None,
        returning: Returning = "representation",
        default_to_null: bool = True,
    ) -> Self:
        self._method = "POST"
        self._body = values
        self._set_prefer("return", returning)
        if count:
            self._set_prefer("count", count)
        if not default_to_null:
            self._set_prefer("missing", "default")
        if isinstance(values, Sequence) and not isinstance(values, (str, bytes)):
            cols: list[str] = []
            for row in values:
                for k in row:
                    if k not in cols:
                        cols.append(k)
            if len({tuple(sorted(r)) for r in values}) > 1:
                self._params.append(("columns", ",".join('"' + c + '"' for c in cols)))
        return self

    def upsert(
        self,
        values: Mapping[str, Any] | Sequence[Mapping[str, Any]],
        *,
        on_conflict: str | None = None,
        ignore_duplicates: bool = False,
        count: Count | None = None,
        returning: Returning = "representation",
        default_to_null: bool = True,
    ) -> Self:
        self.insert(values, count=count, returning=returning, default_to_null=default_to_null)
        self._set_prefer("resolution", "ignore-duplicates" if ignore_duplicates else "merge-duplicates")
        if on_conflict:
            self._params.append(("on_conflict", on_conflict))
        return self

    def update(self, values: Mapping[str, Any], *, count: Count | None = None, returning: Returning = "representation") -> Self:
        self._method = "PATCH"
        self._body = values
        self._set_prefer("return", returning)
        if count:
            self._set_prefer("count", count)
        return self

    def delete(self, *, count: Count | None = None, returning: Returning = "representation") -> Self:
        self._method = "DELETE"
        self._set_prefer("return", returning)
        if count:
            self._set_prefer("count", count)
        return self

    def _set_prefer(self, key: str, value: str) -> None:
        self._prefer = [p for p in self._prefer if not p.startswith(key + "=")]
        self._prefer.append(f"{key}={value}")

    # -- filters --

    def filter(self, column: str, operator: str, value: Any) -> Self:
        """Add ``column=operator.value``. The operator is a PostgREST operator such as ``eq`` or ``cs``."""
        self._params.append((column, f"{operator}.{_fmt(value)}"))
        return self

    def not_(self, column: str, operator: str, value: Any) -> Self:
        """Negate a filter: ``not_("status", "eq", "done")``."""
        if operator in ("in", "in_"):
            value = "(" + ",".join(_item(x) for x in value) + ")"
            operator = "in"
        elif operator in ("cs", "cd", "ov", "contains", "contained_by", "overlaps"):
            operator = {"contains": "cs", "contained_by": "cd", "overlaps": "ov"}.get(operator, operator)
            value = _array_literal(value)
        self._params.append((column, f"not.{operator}.{_fmt(value)}"))
        return self

    def eq(self, column: str, value: Any) -> Self:
        return self.filter(column, "eq", value)

    def neq(self, column: str, value: Any) -> Self:
        return self.filter(column, "neq", value)

    def gt(self, column: str, value: Any) -> Self:
        return self.filter(column, "gt", value)

    def gte(self, column: str, value: Any) -> Self:
        return self.filter(column, "gte", value)

    def lt(self, column: str, value: Any) -> Self:
        return self.filter(column, "lt", value)

    def lte(self, column: str, value: Any) -> Self:
        return self.filter(column, "lte", value)

    def like(self, column: str, pattern: str) -> Self:
        return self.filter(column, "like", pattern)

    def ilike(self, column: str, pattern: str) -> Self:
        return self.filter(column, "ilike", pattern)

    def like_all_of(self, column: str, patterns: Iterable[str]) -> Self:
        return self.filter(column, "like(all)", "{" + ",".join(patterns) + "}")

    def like_any_of(self, column: str, patterns: Iterable[str]) -> Self:
        return self.filter(column, "like(any)", "{" + ",".join(patterns) + "}")

    def ilike_all_of(self, column: str, patterns: Iterable[str]) -> Self:
        return self.filter(column, "ilike(all)", "{" + ",".join(patterns) + "}")

    def ilike_any_of(self, column: str, patterns: Iterable[str]) -> Self:
        return self.filter(column, "ilike(any)", "{" + ",".join(patterns) + "}")

    def is_(self, column: str, value: bool | None | Literal["null", "true", "false"]) -> Self:
        return self.filter(column, "is", value)

    def in_(self, column: str, values: Iterable[Any]) -> Self:
        self._params.append((column, "in.(" + ",".join(_item(v) for v in values) + ")"))
        return self

    def contains(self, column: str, value: Any) -> Self:
        """Array or JSON column contains ``value`` (``cs``)."""
        self._params.append((column, "cs." + _array_literal(value)))
        return self

    def contained_by(self, column: str, value: Any) -> Self:
        self._params.append((column, "cd." + _array_literal(value)))
        return self

    def overlaps(self, column: str, value: Any) -> Self:
        self._params.append((column, "ov." + (value if isinstance(value, str) else _array_literal(value))))
        return self

    def range_gt(self, column: str, range_: str) -> Self:
        return self.filter(column, "sr", range_)

    def range_gte(self, column: str, range_: str) -> Self:
        return self.filter(column, "nxl", range_)

    def range_lt(self, column: str, range_: str) -> Self:
        return self.filter(column, "sl", range_)

    def range_lte(self, column: str, range_: str) -> Self:
        return self.filter(column, "nxr", range_)

    def range_adjacent(self, column: str, range_: str) -> Self:
        return self.filter(column, "adj", range_)

    def text_search(
        self,
        column: str,
        query: str,
        *,
        config: str | None = None,
        type: Literal["plain", "phrase", "websearch"] | None = None,
    ) -> Self:
        op = {"plain": "plfts", "phrase": "phfts", "websearch": "wfts"}.get(type or "", "fts")
        cfg = f"({config})" if config else ""
        self._params.append((column, f"{op}{cfg}.{query}"))
        return self

    def match(self, query: Mapping[str, Any]) -> Self:
        """Rows where every column equals its value."""
        for k, v in query.items():
            self.eq(k, v)
        return self

    def or_(self, filters: str, *, referenced_table: str | None = None) -> Self:
        """``or_("age.lt.18,age.gt.65")``. The string uses the PostgREST filter syntax."""
        self._params.append((f"{referenced_table}.or" if referenced_table else "or", f"({filters})"))
        return self

    def and_(self, filters: str, *, referenced_table: str | None = None) -> Self:
        self._params.append((f"{referenced_table}.and" if referenced_table else "and", f"({filters})"))
        return self

    # -- modifiers --

    def order(
        self,
        column: str,
        *,
        desc: bool = False,
        nulls_first: bool | None = None,
        referenced_table: str | None = None,
    ) -> Self:
        term = f"{column}.{'desc' if desc else 'asc'}"
        if nulls_first is not None:
            term += ".nullsfirst" if nulls_first else ".nullslast"
        self._orders.append((referenced_table, term))
        return self

    def limit(self, count: int, *, referenced_table: str | None = None) -> Self:
        self._params = [p for p in self._params if p[0] != (f"{referenced_table}.limit" if referenced_table else "limit")]
        self._params.append((f"{referenced_table}.limit" if referenced_table else "limit", str(count)))
        return self

    def range(self, start: int, end: int, *, referenced_table: str | None = None) -> Self:
        """Rows ``start`` to ``end``, both included, counted from 0."""
        pre = f"{referenced_table}." if referenced_table else ""
        self._params = [p for p in self._params if p[0] not in (pre + "offset", pre + "limit")]
        self._params.append((pre + "offset", str(start)))
        self._params.append((pre + "limit", str(end - start + 1)))
        return self

    def single(self) -> Self:
        """Expect exactly one row. Zero or many rows is an error (PGRST116)."""
        self._mode = "single"
        self._headers["Accept"] = "application/vnd.pgrst.object+json"
        return self

    def maybe_single(self) -> Self:
        """Expect zero or one row. ``data`` is ``None`` for zero rows. Many rows is an error."""
        self._mode = "maybe"
        return self

    def csv(self) -> Self:
        self._mode = "csv"
        self._headers["Accept"] = "text/csv"
        return self

    def schema(self, name: str) -> Self:
        self._schema = name
        return self

    def set_header(self, name: str, value: str) -> Self:
        self._headers[name] = value
        return self

    # -- run --

    def build(self) -> tuple[str, str, list[tuple[str, str]], dict[str, str], Any]:
        """The request that ``execute`` sends: method, URL, query, headers, body. Useful for tests."""
        params = list(self._params)
        by_scope: dict[str | None, list[str]] = {}
        for ref, term in self._orders:
            by_scope.setdefault(ref, []).append(term)
        for ref, terms in by_scope.items():
            params.append((f"{ref}.order" if ref else "order", ",".join(terms)))
        headers = dict(self._headers)
        if self._prefer:
            headers["Prefer"] = ",".join(self._prefer)
        if self._schema:
            headers["Accept-Profile" if self._method in ("GET", "HEAD") else "Content-Profile"] = self._schema
        if self._body is not None:
            headers.setdefault("Content-Type", "application/json")
        return self._method, self._url, params, headers, self._body

    async def execute(self) -> APIResponse[Any]:
        method, url, params, headers, body = self.build()
        kw: dict[str, Any] = {}
        if body is not None:
            kw["content"] = json.dumps(body, default=_json_default, separators=(",", ":"))
        r = await self._http.request(method, url, params=params, headers=headers, **kw)
        if r.status_code >= 400:
            err = _error_from(r)
            if self._raise:
                raise err
            return APIResponse(None, None, err)
        count = None
        cr = r.headers.get("content-range", "")
        if "/" in cr and cr.rsplit("/", 1)[1].isdigit():
            count = int(cr.rsplit("/", 1)[1])
        data: Any = None
        if method != "HEAD" and r.content:
            if self._mode == "csv":
                data = r.text
            else:
                try:
                    data = r.json()
                except ValueError:
                    data = r.text
        if self._mode == "maybe" and isinstance(data, list):
            if len(data) > 1:
                err = APIError(
                    "JSON object requested, multiple (or no) rows returned",
                    code="PGRST116",
                    details=f"Results contain {len(data)} rows, application/vnd.pgrst.object+json requires 1 row",
                    status=406,
                )
                if self._raise:
                    raise err
                return APIResponse(None, count, err)
            data = data[0] if data else None
        return APIResponse(data, count)


def _json_default(o: Any) -> Any:
    if isinstance(o, (datetime, date)):
        return o.isoformat()
    if isinstance(o, (set, frozenset, tuple)):
        return list(o)
    if hasattr(o, "hex") and o.__class__.__name__ == "UUID":
        return str(o)
    raise TypeError(f"Object of type {type(o).__name__} is not JSON serializable")


class RestClient:
    """Tables and functions of one Postgres schema. Reach it as ``client`` (default schema) or ``client.schema("name")``."""

    _ks_proxy = True

    def __init__(self, http: HttpClient, url: str, *, schema: str | None = None, raise_on_error: bool = True) -> None:
        self._http = http
        self._url = url.rstrip("/")
        self._schema = schema
        self._raise = raise_on_error

    def from_(self, table: str) -> QueryBuilder:
        return QueryBuilder(self._http, f"{self._url}/{table}", schema=self._schema, raise_on_error=self._raise, table=table)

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
        """Call a Postgres function. ``get=True`` uses GET (for stable or immutable functions)."""
        b = QueryBuilder(self._http, f"{self._url}/rpc/{fn}", schema=self._schema, raise_on_error=self._raise)
        if head or get:
            b._method = "HEAD" if head else "GET"
            for k, v in (params or {}).items():
                if isinstance(v, (list, tuple)):
                    v = "{" + ",".join(_item(x) for x in v) + "}"
                b._params.append((k, _fmt(v)))
        else:
            b._method = "POST"
            b._body = dict(params or {})
        if count:
            b._set_prefer("count", count)
        return b

    def schema(self, name: str) -> RestClient:
        return RestClient(self._http, self._url, schema=name, raise_on_error=self._raise)
