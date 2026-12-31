"""Check public guide pins, RFC index alignment, agent guides, local paths and links."""

from pathlib import Path
import posixpath
import re
import subprocess
import sys
from urllib.parse import unquote


ROOT = Path(__file__).resolve().parents[1]
GUIDES = {
    "README.md", "README.zh-CN.md", "docs/quickstart.md", "docs/quickstart.zh-CN.md",
    "cmd/tdagent/README.md", "examples/host/README.md",
}
VERSION_PIN = re.compile(
    r"github\.com/TokenDanceLab/agent-sdk-go(?:/[\w/-]+)?(?:@|/releases/tag/)v\d+\.\d+\.\d+"
)
LOCAL_PATH = re.compile(
    r"file:///(?:[a-z]:/|users/|home/)|[a-z]:[\\/](?:users|code)[\\/]|/(?:users|home)/[\w.-]+/",
    re.IGNORECASE,
)
SCRATCH = re.compile(r"\.(?:local|worktrees)[\\/]")
DUPLICATE_AGENT_GUIDES = {"CLAUDE.md", "GEMINI.md"}
RFC_INDEX = "docs/rfcs/README.md"
RFC_TEMPLATE = "docs/rfcs/0000-template.md"
RFC_FILE = re.compile(r"^docs/rfcs/\d{4}-.+\.md$")
RFC_STATUS = re.compile(r"^- Status — (\S+)\s*$", re.M)
RFC_ROW = re.compile(r"^\|\s*\[[^\]\n]+\]\(([^)\n]+)\)\s*\|\s*([^|\n]+?)\s*\|", re.M)
RFC_STATUSES = {"Draft", "Accepted", "Rejected", "Implemented", "Superseded"}
LINK = re.compile(r"\[[^\]\n]*\]\(([^)\n]+)\)")
FENCE = re.compile(r"^ *```[^\n]*\n.*?^ *``` *$", re.M | re.S)


def headings(text):
    # GitHub fragments for the simple ATX headings used in these guides.
    anchors = set()
    for title in re.findall(r"^#{1,6} +(.+)$", text, re.M):
        slug = re.sub(r"[^\w -]", "", title.strip().lower()).replace(" ", "-")
        name = slug
        i = 0
        while name in anchors:
            i += 1
            name = f"{slug}-{i}"
        anchors.add(name)
    return anchors


def main():
    raw = subprocess.check_output(
        ["git", "ls-files", "-z", "--cached", "--others", "--exclude-standard"], cwd=ROOT)
    files = {name for name in raw.decode().split("\0") if name and (ROOT / name).is_file()}
    errors = [f"Missing guide: {name}" for name in sorted(GUIDES - files)]
    targets = set(files)
    docs = {}
    for name in sorted(files):
        path = ROOT / name
        targets.update(parent.as_posix() for parent in Path(name).parents)
        if SCRATCH.search(name) or path.name == ".env" or path.name.startswith(".env."):
            errors.append(f"{name}: private file in public tree")
        if path.name in DUPLICATE_AGENT_GUIDES:
            errors.append(f"{name}: duplicate agent instruction file (use AGENTS.md)")
        if path.is_symlink():
            continue
        try:
            text = path.read_text(encoding="utf-8")
        except UnicodeDecodeError:
            continue
        if name in GUIDES and VERSION_PIN.search(text):
            errors.append(f"{name}: pinned SDK release in evergreen guide")
        if name.endswith(".md") or name == "llms.txt":
            docs[name] = FENCE.sub("", text)
        for number, line in enumerate(text.splitlines(), 1):
            if LOCAL_PATH.search(line) or (name != ".gitignore" and SCRATCH.search(line)):
                errors.append(f"{name}:{number}: local path or scratch reference")

    anchors = {name: headings(text) for name, text in docs.items()}
    for name, text in docs.items():
        for href in LINK.findall(text):
            if href.startswith(("https://", "http://", "mailto:")):
                continue
            path, _, fragment = unquote(href).partition("#")
            target = posixpath.normpath(posixpath.join(posixpath.dirname(name), path)) if path else name
            if target not in targets:
                errors.append(f"{name}: broken relative link -> {href}")
            elif fragment and target in anchors and fragment not in anchors[target]:
                errors.append(f"{name}: missing heading -> {href}")

    rfc_count = check_rfcs(docs, errors)

    if errors:
        print(*errors, sep="\n", file=sys.stderr)
        raise SystemExit(1)
    print(f"Public hygiene passed ({len(files)} paths, {len(docs)} documents, {rfc_count} RFCs).")


def check_rfcs(docs, errors):
    rfcs = sorted(name for name in docs if RFC_FILE.match(name) and name != RFC_TEMPLATE)
    header_status = {}
    for name in rfcs:
        match = RFC_STATUS.search(docs[name])
        if not match or match.group(1) not in RFC_STATUSES:
            errors.append(f"{name}: missing or invalid RFC header status")
        else:
            header_status[name] = match.group(1)

    if RFC_INDEX not in docs:
        errors.append(f"Missing RFC index: {RFC_INDEX}")
        return len(rfcs)

    indexed = {}
    for href, status in RFC_ROW.findall(docs[RFC_INDEX]):
        target = posixpath.normpath(posixpath.join(posixpath.dirname(RFC_INDEX), href))
        if target in indexed:
            errors.append(f"{RFC_INDEX}: duplicate RFC entry -> {href}")
        indexed[target] = status
        if status not in RFC_STATUSES:
            errors.append(f"{RFC_INDEX}: invalid status {status!r} for {href}")

    for name in rfcs:
        if name not in indexed:
            errors.append(f"{RFC_INDEX}: missing entry for {name}")
        elif name in header_status and indexed[name] != header_status[name]:
            errors.append(
                f"{RFC_INDEX}: status mismatch for {name} (index={indexed[name]}, header={header_status[name]})"
            )
    for target in sorted(set(indexed) - set(rfcs)):
        errors.append(f"{RFC_INDEX}: index entry does not match an RFC file -> {target}")
    return len(rfcs)


if __name__ == "__main__":
    main()
