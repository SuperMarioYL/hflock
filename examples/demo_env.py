#!/usr/bin/env python3
"""Offline stand-ins for the hflock demo.

Serves the bundled Hugging Face fixture over loopback (file downloads, the
tree API and the revision API), a minimal ModelScope REST mock, and initialises
bare git repositories for Gitee AI targets under <state-dir>/gitee. The real
hflock binary runs against these stand-ins, so the demo exercises the full
init -> sync -> verify --check -> list flow without network access or platform
tokens. Nothing here is a production mirror.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import unquote, urlsplit

ROOT = Path(__file__).resolve().parent.parent
FIXTURE = ROOT / "examples" / "fixture"


def fixture_repos() -> dict[str, Path]:
    """Map owner/name -> the fixture's resolve directory for that repo."""
    repos: dict[str, Path] = {}
    if not FIXTURE.is_dir():
        return repos
    for resolve in sorted(FIXTURE.rglob("resolve")):
        if not resolve.is_dir():
            continue
        revisions = [p for p in sorted(resolve.iterdir()) if p.is_dir()]
        if not revisions:
            continue
        rel = resolve.relative_to(FIXTURE).parts[:-1]
        if len(rel) >= 2:
            repos["/".join(rel[:2])] = revisions[0]
    return repos


REPOS = fixture_repos()


def json_response(handler: BaseHTTPRequestHandler, status: int, body: object) -> None:
    raw = json.dumps(body).encode()
    handler.send_response(status)
    handler.send_header("Content-Type", "application/json")
    handler.send_header("Content-Length", str(len(raw)))
    handler.end_headers()
    handler.wfile.write(raw)


class HFHandler(BaseHTTPRequestHandler):
    """Hugging Face HTTP stand-in backed by examples/fixture."""

    def log_message(self, *args):  # keep the demo terminal clean
        pass

    def do_GET(self):  # noqa: N802
        path = unquote(urlsplit(self.path).path)
        parts = [p for p in path.split("/") if p]

        # /api/models/{owner}/{name}/tree/{rev}
        if len(parts) >= 6 and parts[:2] == ["api", "models"] and parts[4] == "tree":
            repo = "/".join(parts[2:4])
            resolve = REPOS.get(repo)
            if resolve is None:
                return json_response(self, 404, {"error": "repo not found"})
            entries = []
            for f in sorted(resolve.rglob("*")):
                if f.is_file():
                    entries.append({
                        "type": "file",
                        "path": f.relative_to(resolve).as_posix(),
                        "size": f.stat().st_size,
                    })
            return json_response(self, 200, entries)

        # /api/models/{owner}/{name}/revision/{rev}
        if len(parts) >= 6 and parts[:2] == ["api", "models"] and parts[4] == "revision":
            repo = "/".join(parts[2:4])
            rev = "/".join(parts[5:])
            if repo not in REPOS:
                return json_response(self, 404, {"error": "repo not found"})
            # deterministic synthetic commit id so init pins an immutable sha
            sha = hashlib.sha256(f"{repo}@{rev}".encode()).hexdigest()[:40]
            return json_response(self, 200, {"sha": sha})

        # /{owner}/{name}/resolve/{rev}/{file...}
        if len(parts) >= 5 and parts[2] == "resolve":
            repo = "/".join(parts[:2])
            resolve = REPOS.get(repo)
            if resolve is None:
                return json_response(self, 404, {"error": "repo not found"})
            rel = "/".join(parts[4:])
            target = (resolve / rel).resolve()
            try:
                target.relative_to(resolve.resolve())
            except ValueError:
                return json_response(self, 404, {"error": "not found"})
            if not target.is_file():
                return json_response(self, 404, {"error": "not found"})
            data = target.read_bytes()
            self.send_response(200)
            self.send_header("Content-Type", "application/octet-stream")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)
            return

        return json_response(self, 404, {"error": "not found"})


class ModelScopeHandler(BaseHTTPRequestHandler):
    """Minimal ModelScope REST stand-in: repo ensure, LFS batch, PUT, commit."""

    repos: set[str] = set()
    blobs: set[str] = set()
    commits: dict[str, int] = {}

    def log_message(self, *args):
        pass

    def _body(self) -> dict:
        length = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(length) if length else b""
        return json.loads(raw) if raw else {}

    def do_GET(self):  # noqa: N802
        path = unquote(urlsplit(self.path).path)
        m = re.match(r"^/api/v1/models/([^/]+/[^/]+)$", path)
        if m:
            if m.group(1) in self.repos:
                return json_response(self, 200, {"Code": 200, "Message": "success"})
            return json_response(self, 404, {"Code": 404, "Message": "not found"})
        return json_response(self, 404, {"Code": 404, "Message": "not found"})

    def do_POST(self):  # noqa: N802
        path = unquote(urlsplit(self.path).path)

        if path == "/api/v1/models":
            body = self._body()
            owner, name = body.get("Path"), body.get("Name")
            if owner and name:
                self.repos.add(f"{owner}/{name}")
            return json_response(self, 200, {"Code": 200, "Message": "success"})

        m = re.match(r"^/api/v1/repos/models/([^/]+/[^/]+)/info/lfs/objects/batch$", path)
        if m:
            body = self._body()
            objects = []
            for obj in body.get("objects", []):
                oid = obj.get("oid", "")
                if oid in self.blobs:
                    objects.append({"oid": oid, "size": obj.get("size")})
                    continue
                href = f"http://127.0.0.1:{self.server.server_port}/lfs/{oid}"
                objects.append({
                    "oid": oid,
                    "size": obj.get("size"),
                    "actions": {"upload": {"href": href}},
                })
            return json_response(self, 200, {"Code": 200, "Data": {"objects": objects}})

        m = re.match(r"^/api/v1/repos/models/([^/]+/[^/]+)/commit/master$", path)
        if m:
            body = self._body()
            actions = body.get("actions", [])
            self.commits[m.group(1)] = self.commits.get(m.group(1), 0) + len(actions)
            return json_response(self, 200, {"Code": 200, "Message": "success"})

        return json_response(self, 404, {"Code": 404, "Message": "not found"})

    def do_PUT(self):  # noqa: N802
        path = unquote(urlsplit(self.path).path)
        m = re.match(r"^/lfs/([0-9a-f]+)$", path)
        if not m:
            return json_response(self, 404, {"Code": 404, "Message": "not found"})
        length = int(self.headers.get("Content-Length") or 0)
        if length:
            self.rfile.read(length)
        self.blobs.add(m.group(1))
        self.send_response(200)
        self.end_headers()


def serve(handler_cls) -> ThreadingHTTPServer:
    server = ThreadingHTTPServer(("127.0.0.1", 0), handler_cls)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    return server


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--state-dir", type=Path, default=Path("/tmp/hflock-demo"))
    args = ap.parse_args()

    state = args.state_dir.resolve()
    shutil.rmtree(state, ignore_errors=True)
    state.mkdir(parents=True)

    # bare git repositories acting as the Gitee AI remotes
    gitee = state / "gitee"
    for repo in REPOS:
        dest = gitee / f"{repo}.git"
        dest.parent.mkdir(parents=True, exist_ok=True)
        subprocess.run(
            ["git", "init", "--bare", str(dest)],
            check=True,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )

    hf = serve(HFHandler)
    ms = serve(ModelScopeHandler)

    env = state / "env.sh"
    env.write_text(
        "\n".join([
            f"export HFLOCK_HF_BASE=http://127.0.0.1:{hf.server_port}",
            f"export HFLOCK_MODELSCOPE_BASE=http://127.0.0.1:{ms.server_port}",
            f"export HFLOCK_GITEE_BASE={gitee}",
            f"export HFLOCK_WORKDIR={state / 'work'}",
            "export HFLOCK_GITEE_TOKEN=demo",
            "export HFLOCK_MODELSCOPE_TOKEN=demo",
            "",
        ])
    )
    (state / "server.pid").write_text(str(os.getpid()))

    print("demo stand-ins ready: HF fixture + ModelScope mock + Gitee bare repos on loopback", flush=True)

    stop = threading.Event()

    def handle_signal(*_args):
        stop.set()

    signal.signal(signal.SIGTERM, handle_signal)
    signal.signal(signal.SIGINT, handle_signal)
    stop.wait()
    hf.shutdown()
    ms.shutdown()
    return 0


if __name__ == "__main__":
    sys.exit(main())
