"""Smoke tests for every GUI page using Streamlit's AppTest harness.

Run from ui/:   python -m pytest tests   (or: python tests/test_pages.py)

Each page is executed headlessly against whatever daemon PULSEMETRICS_API
points at. With a running daemon the pages must render without exceptions;
with no daemon they must show the disconnected state, also without
exceptions. The tests check the presentation layer only.
"""

from __future__ import annotations

import os
import sys

from streamlit.testing.v1 import AppTest

UI_DIR = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, UI_DIR)  # pages import client/components/styles

# COVERAGE — Run each real page script through the Streamlit test harness.
PAGES = ["overview", "explorer", "time_machine", "alerts", "algorithm_lab", "settings"]


def run_page(name: str) -> AppTest:
    """Execute one page script and return the finished AppTest."""
    # TEST — Run the page headlessly and keep its displayed elements.
    at = AppTest.from_file(os.path.join(UI_DIR, "pages", f"{name}.py"), default_timeout=30)
    at.run()
    return at


def test_pages_render_without_exceptions():
    """Every page finishes with no uncaught exception."""
    for name in PAGES:
        # CHECK — A disconnected state can render normally without an exception.
        at = run_page(name)
        assert not at.exception, f"{name}: {[e.value for e in at.exception]}"


def test_app_entrypoint():
    """The navigation entry point runs and renders the default page."""
    # ENTRY — Check the shared application shell separately from each page.
    at = AppTest.from_file(os.path.join(UI_DIR, "app.py"), default_timeout=30)
    at.run()
    assert not at.exception, [e.value for e in at.exception]


if __name__ == "__main__":
    for name in PAGES:
        at = run_page(name)
        status = "EXCEPTION " + str([e.value for e in at.exception]) if at.exception else "ok"
        errors = [e.value for e in at.error]
        print(f"{name:15s} {status}  errors shown: {errors[:1]}")
