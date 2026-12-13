"""Sync FastAPI + Jinja2 + HTMX web application for StackBridge."""

from stackbridge.web.app import ServerConfig, create_app

__all__ = ["ServerConfig", "create_app"]
