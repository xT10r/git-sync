"""Choose the lightweight CI path only for a verified docs-only diff."""

import json
import os
from pathlib import Path
import re
import subprocess


DOCS = {
    b"CHANGELOG.md",
    b"README.md",
    b"SECURITY.md",
    b"certs/README.md",
    b"docs/operations.md",
    b"docs/production.md",
    b"docs/security-testing.md",
}


def documentation_range(event, payload, revision):
    if event == "pull_request":
        base = payload.get("pull_request", {}).get("base", {}).get("sha")
    elif event == "push" and payload.get("ref", "").startswith("refs/heads/"):
        base = payload.get("before")
    else:
        return None

    for sha in (base, revision):
        if not isinstance(sha, str) or not re.fullmatch(r"[0-9a-f]{40}", sha) or sha == "0" * 40:
            return None

    ancestor = subprocess.run(["git", "merge-base", "--is-ancestor", base, revision], check=False)
    if ancestor.returncode:
        return None
    # Without rename detection, a move from a source path to docs includes both paths.
    diff = subprocess.run(
        ["git", "diff", "--no-ext-diff", "--no-renames", "--name-only", "-z", base, revision, "--"],
        capture_output=True, check=False,
    )
    paths = set(diff.stdout.split(b"\0")) - {b""}
    return (base, revision) if diff.returncode == 0 and paths and paths <= DOCS else None


def main():
    payload = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text(encoding="utf-8"))
    changed = documentation_range(os.environ["GITHUB_EVENT_NAME"], payload, os.environ["GITHUB_SHA"])
    profile = "full"
    if changed:
        subprocess.run(["git", "diff", "--no-ext-diff", "--check", *changed, "--"], check=True)
        profile = "docs"
    print(f"CI scope: {profile}")
    with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as output:
        output.write(f"profile={profile}\n")


if __name__ == "__main__":
    main()
