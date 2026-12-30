"""Build the README programs as consumers of this checkout or a public release."""

import argparse
import os
from pathlib import Path
import re
import subprocess
import tempfile


ROOT = Path(__file__).resolve().parents[1]
MODULE = "github.com/TokenDanceLab/agent-sdk-go"
READMES = ("README.md", "README.zh-CN.md")
PIN = re.compile(re.escape(MODULE) + r"(?:/[\w/-]+)?(?:@|/releases/tag/)([\w.+-]+)")


def go(directory, *args):
    subprocess.run(["go", *args], cwd=directory, check=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--release", help="use a published tag from the SDK repository")
    release = parser.parse_args().release
    os.environ["GOWORK"] = "off"
    docs = {
        path: (ROOT / path).read_text(encoding="utf-8")
        for path in (*READMES, "cmd/tdagent/README.md", "examples/host/README.md")
    }
    pins = {pin for doc in docs.values() for pin in PIN.findall(doc)}
    if len(pins) != 1 or not re.fullmatch(r"v\d+\.\d+\.\d+", next(iter(pins))):
        raise SystemExit(f"Expected one SDK release across the guides, found {sorted(pins)}")
    if release is not None and release not in pins:
        raise SystemExit(f"Guides use {next(iter(pins))}, requested {release}")

    with tempfile.TemporaryDirectory() as tmp:
        base = Path(tmp)
        for path in READMES:
            programs = re.findall(r"^```go\n(package main\n.*?)^```$", docs[path], re.M | re.S)
            if not programs:
                raise SystemExit(f"{path} has no standalone Go program")
            for i, source in enumerate(programs):
                project = base / f"{path}-{i}"
                project.mkdir()
                (project / "main.go").write_text(source, encoding="utf-8")
                go(project, "mod", "init", "example.com/stock")
                if not release:
                    go(project, "mod", "edit", f"-replace={MODULE}={ROOT}")
                go(project, "get", f"{MODULE}/providers@{release or 'v0.0.0'}")
                go(project, "build", "-mod=readonly", ".")
                print(f"Built {path} with {release or 'local SDK'}", flush=True)

        if release:
            os.environ["GOBIN"] = str(base / "bin")
            for name in ("lookup", "steer", "host", "handoff"):
                go(base, "run", f"{MODULE}/examples/{name}@{release}")
            go(base, "install", f"{MODULE}/cmd/tdagent@{release}")


if __name__ == "__main__":
    main()
