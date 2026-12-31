"""Run both quickstarts against the local SDK or an exact public release."""

import argparse
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
from threading import Thread


ROOT = Path(__file__).resolve().parents[1]
MODULE = "github.com/TokenDanceLab/agent-sdk-go"
GUIDES = ("docs/quickstart.md", "docs/quickstart.zh-CN.md")


def go(directory, *args):
    subprocess.run(["go", *args], cwd=directory, check=True)


class StockEndpoint(BaseHTTPRequestHandler):
    """Ask for a tool call, then accept only its paired stock result."""

    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if self.path != "/v1/responses" or [t["name"] for t in request["tools"]] != ["stock"]:
            return self.send_error(400)
        if self.server.calls == 0:
            item = {"type": "function_call", "call_id": "order", "name": "stock",
                    "arguments": json.dumps({"item": "paper"})}
        else:
            outputs = [(v.get("call_id"), v.get("output")) for v in request["input"]
                       if v.get("type") == "function_call_output"]
            if self.server.calls != 1 or outputs != [("order", "24")]:
                return self.send_error(400)
            item = {"type": "message", "role": "assistant",
                    "content": [{"type": "output_text", "text": "short by 6"}]}
        self.server.calls += 1
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps({"status": "completed", "output": [item]}).encode())


def run_stock(project):
    with HTTPServer(("127.0.0.1", 0), StockEndpoint) as server:
        server.calls = 0
        env = dict(os.environ, AGENT_BASE_URL=f"http://127.0.0.1:{server.server_port}/v1",
                   AGENT_MODEL="demo", AGENT_API_KEY="")
        thread = Thread(target=server.serve_forever)
        thread.start()
        try:
            output = subprocess.check_output(["go", "run", "-mod=readonly", "."],
                                             cwd=project, env=env, timeout=180)
        finally:
            server.shutdown()
            thread.join()
        if server.calls != 2 or output.strip() != b"short by 6":
            raise SystemExit(f"{project.name}: missing stock lookup or final answer")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--release", help="verify a published tag from the SDK repository")
    release = parser.parse_args().release
    if release is not None and not re.fullmatch(r"v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?", release):
        raise SystemExit(f"Invalid release tag: {release}")

    os.environ["GOWORK"] = "off"
    docs = {path: (ROOT / path).read_text(encoding="utf-8") for path in GUIDES}

    with tempfile.TemporaryDirectory() as tmp:
        base = Path(tmp)
        for path in GUIDES:
            programs = re.findall(r"^```go\n(package main\n.*?)^```$", docs[path], re.M | re.S)
            if not programs:
                raise SystemExit(f"{path} has no standalone Go program")
            for i, source in enumerate(programs):
                project = base / f"{Path(path).name}-{i}"
                project.mkdir()
                (project / "main.go").write_text(source, encoding="utf-8")
                go(project, "mod", "init", "example.com/stock")
                if not release:
                    go(project, "mod", "edit", f"-replace={MODULE}={ROOT}")
                go(project, "get", f"{MODULE}/providers@{release or 'v0.0.0'}")
                if release:
                    mod = json.loads(subprocess.check_output(
                        ["go", "list", "-m", "-json", MODULE], cwd=project))
                    if mod["Version"] != release or "Replace" in mod:
                        raise SystemExit(f"Expected the published module {MODULE}@{release}")
                run_stock(project)
                print(f"Ran {path} with {release or 'local SDK'}", flush=True)

        if release:
            os.environ["GOBIN"] = str(base / "bin")
            for name in ("lookup", "steer", "parallel", "code", "recovery", "host", "handoff"):
                go(base, "run", f"{MODULE}/examples/{name}@{release}")
            go(base, "install", f"{MODULE}/cmd/tdagent@{release}")
            binary = base / "bin" / ("tdagent.exe" if os.name == "nt" else "tdagent")
            metadata = json.loads(subprocess.check_output(["go", "version", "-m", "-json", binary]))
            if metadata["Main"]["Path"] != MODULE or metadata["Main"]["Version"] != release:
                raise SystemExit("Unexpected tdagent module or version")
            print(f"Verified tdagent from {MODULE}@{release}")


if __name__ == "__main__":
    main()
