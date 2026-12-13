"""CLI entrypoint (`python -m stackbridge`) for the StackBridge web server."""

from __future__ import annotations

import argparse
import os
import sys

import uvicorn

from stackbridge.llm.coach import DEFAULT_GEMINI_MODEL, CoachConfig, new_coach
from stackbridge.store import Store
from stackbridge.taxonomy.graph import SkillGraph
from stackbridge.web.app import ServerConfig, create_app


def parse_args(argv: list[str] | None = None) -> ServerConfig:
    """Parse CLI flags with environment variable defaults."""
    default_port = int(os.environ.get("PORT", "8080"))
    default_db = os.environ.get("DB_PATH", "stackbridge.db")
    default_skills = os.environ.get("SKILLS_PATH", "skills.json")

    parser = argparse.ArgumentParser(description="Run the StackBridge web application.")
    parser.add_argument("--host", default="127.0.0.1", help="Bind host (default: 127.0.0.1)")
    parser.add_argument("--port", type=int, default=default_port, help="Bind port (default: $PORT or 8080)")
    parser.add_argument("--db", default=default_db, help="SQLite database path (default: $DB_PATH or stackbridge.db)")
    parser.add_argument(
        "--skills",
        default=default_skills,
        help="Path to skills.json taxonomy (default: $SKILLS_PATH or skills.json)",
    )
    ns = parser.parse_args(argv)
    return ServerConfig(
        host=str(ns.host),
        port=int(ns.port),
        db_path=str(ns.db),
        skills_path=str(ns.skills),
    )


def main(argv: list[str] | None = None) -> int:
    """Load taxonomy, open SQLite store, wire Gemini/fallback coach, and run Uvicorn."""
    cfg = parse_args(argv)
    graph = SkillGraph.load_from_file(cfg.skills_path)
    store = Store.open(cfg.db_path, graph)

    coach_cfg = CoachConfig(
        api_key=os.environ.get("GEMINI_API_KEY", ""),
        model=os.environ.get("GEMINI_MODEL", DEFAULT_GEMINI_MODEL),
    )
    coach = new_coach(coach_cfg, graph)

    app = create_app(graph, store, coach, close_store_on_shutdown=True)
    mode = "Gemini + fallback" if coach_cfg.with_defaults().api_key else "Offline fallback (no API key)"
    print(
        f"StackBridge listening on http://{cfg.host}:{cfg.port} "
        f"(skills={len(graph.all())}, db={cfg.db_path}, coach={mode})"
    )
    uvicorn.run(app, host=cfg.host, port=cfg.port, log_level="info")
    return 0


if __name__ == "__main__":
    sys.exit(main())
