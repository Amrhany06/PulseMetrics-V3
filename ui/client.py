"""HTTP client for the PulseMetrics Go API.

Presentation layer only: this module fetches JSON and reports errors. It
performs no aggregation or analysis; every number shown in the GUI comes
from the Go daemon.

Every call has a short timeout so a stopped daemon produces a clear
"disconnected" state instead of a frozen page.
"""

from __future__ import annotations

import os
from dataclasses import dataclass
from datetime import datetime, timedelta, timezone
from typing import Any

import requests

# Base URL of the daemon API. Loopback by default, matching the daemon.
# ADDRESS — A local environment variable can point the UI at another daemon.
API_BASE = os.environ.get("PULSEMETRICS_API", "http://127.0.0.1:8080")

# Connect/read timeouts in seconds.
TIMEOUT = (1.5, 5.0)


@dataclass
class Result:
    """Outcome of one API call: data on success, otherwise an error message."""

    data: Any = None
    error: str | None = None
    status: int | None = None

    @property
    # SUCCESS — A Result without an error carries a usable API response.
    def ok(self) -> bool:
        return self.error is None


def _request(method: str, path: str, params: dict | None = None, body: Any = None) -> Result:
    """Perform one request and translate every failure into a Result."""
    try:
        # REQUEST — Use one client for both reads and whole-list rule updates.
        resp = requests.request(
            method,
            API_BASE + path,
            # FILTER — Leave empty query fields out of the URL.
            params={k: v for k, v in (params or {}).items() if v not in (None, "")},
            json=body,
            # TIMEOUT — Bound both connection setup and waiting for response data.
            timeout=TIMEOUT,
        )
    # OFFLINE — Turn connection failures into a value the page can display.
    except requests.RequestException as exc:  # daemon down, refused, timeout
        return Result(error=f"Daemon unreachable at {API_BASE} ({exc.__class__.__name__})")
    try:
        # DECODE — Even an HTTP error can contain a useful JSON message.
        payload = resp.json()
    except ValueError:
        return Result(error=f"Non-JSON response (HTTP {resp.status_code})", status=resp.status_code)
    # STATUS — Keep the server explanation when the request failed.
    if resp.status_code >= 400:
        msg = payload.get("message", "request failed") if isinstance(payload, dict) else "request failed"
        return Result(error=msg, status=resp.status_code, data=payload)
    return Result(data=payload, status=resp.status_code)


def get(path: str, **params) -> Result:
    """GET an API route."""
    # GET — Supply query parameters without a request body.
    return _request("GET", path, params)


def put(path: str, body: Any) -> Result:
    """PUT JSON to an API route (only /api/v1/rules uses this)."""
    # PUT — Send a replacement rule set as JSON.
    return _request("PUT", path, body=body)


def rfc3339(dt: datetime) -> str:
    """Format a datetime as the UTC RFC 3339 string the API expects."""
    # UTC — Format the time in the format expected by the Go range parser.
    return dt.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def since(minutes: int) -> str:
    """RFC 3339 time `minutes` ago, used as a query parameter (not a calculation on data)."""
    # RANGE — Produce a start time relative to the current UTC clock.
    return rfc3339(datetime.now(timezone.utc) - timedelta(minutes=minutes))
