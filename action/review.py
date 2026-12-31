"""Capture affected SwiftUI previews and publish visual changes on a PR."""
import base64
import hashlib
import html
import json
import os
from pathlib import Path
import re
import subprocess
import sys

env = os.environ


def api(endpoint, method="GET", **data):
    args = ["gh", "api", f"repos/{env['GITHUB_REPOSITORY']}/{endpoint}", "-X", method]
    if method == "GET":
        args += ["--paginate", "--slurp"]
        pages = json.loads(subprocess.check_output(args))
        return [item for page in pages for item in page]
    return json.loads(subprocess.check_output(args + ["--input", "-"], input=json.dumps(data).encode()))


def capture(pr, directory):
    temp = directory.parent
    head = pr["head"]["sha"]
    base = subprocess.check_output(
        ["git", "merge-base", pr["base"]["sha"], head], text=True).strip()
    if subprocess.check_output(["git", "rev-parse", "HEAD"], text=True).strip() != head:
        raise ValueError("Check out the PR head SHA with fetch-depth: 0")

    args = [str(temp / "axe-bin" / "axe"), "preview", "report", "--format", "json", "-j", "1"]
    for flag in ("project", "workspace", "scheme"):
        if env.get(flag.upper()):
            args.append(f"--{flag}={env[flag.upper()]}")

    worktree = temp / "axe-base"
    before, after = temp / "axe-before", temp / "axe-after"
    # --force: a self-hosted runner deletes the directory between jobs, but Git still has it registered.
    subprocess.run(["git", "worktree", "add", "--force", "--detach", str(worktree), base], check=True)
    subprocess.run(args + ["--affected-by", head, "-o", str(before)], cwd=worktree, check=True)
    subprocess.run(args + ["--affected-by", base, "--baseline", str(before), "-o", str(after)],
                   check=True)
    entries = json.loads((after / "previews.json").read_text())
    if not entries:
        print("No visual changes")
        return
    # Keep only changed pairs, under predictable names independent of PR paths.
    directory.mkdir()
    for i, entry in enumerate(entries):
        for field, source in (("image", after), ("before", before)):
            if field in entry:
                path = (source / entry.pop(field)).resolve()
                if path.parent != source / "axe_swiftui_preview_report_assets":
                    raise ValueError("Unexpected report path")
                (directory / f"{i}-{field}.png").write_bytes(path.read_bytes())
                entry[field] = True
    (directory / "previews.json").write_text(json.dumps(entries))
    with open(env["GITHUB_OUTPUT"], "a") as output:
        print("captured=true", file=output)


def anchor_line(patch, preview):
    added = []
    line = None
    for row in patch.splitlines():
        match = re.match(r"^@@ -[\d,]+ \+(\d+)", row)
        if match:
            line = int(match[1])
        elif line is not None and row.startswith(("+", " ")):
            if line == preview:
                return line
            if row.startswith("+"):
                added.append(line)
            line += 1
    return min(added, key=lambda n: abs(n - preview), default=None)


def screenshots(directory, files):
    images, groups = [], {}
    for i, entry in enumerate(json.loads((directory / "previews.json").read_text())):
        source, line = entry["source"], int(entry["line"])
        name = source if source in files else next(
            (path for path in entry["causes"] if path in files), None)
        if not name:
            raise ValueError("No changed source for preview")
        anchor = anchor_line(files[name], line if name == source else 0)
        pair = []
        for field in ("before", "image"):
            if field == "before" and not entry.get(field):
                continue
            path = directory / f"{i}-{field}.png"
            if path.resolve() != path:
                raise ValueError("Unexpected screenshot path")
            png = path.read_bytes()
            if not png.startswith(b"\x89PNG\r\n\x1a\n"):
                raise ValueError("Invalid screenshot")
            pair.append(len(images))
            images.append(png)
        groups.setdefault((name, anchor), []).append((source, line, pair))
    return images, groups


def publish(images, number, sha):
    # One independent Git tree per run. This step has the write token: never execute PR code here.
    tree = []
    for index, png in enumerate(images):
        blob = api("git/blobs", "POST", encoding="base64", content=base64.b64encode(png).decode())
        tree.append(dict(path=f"{index}.png", mode="100644", type="blob", sha=blob["sha"]))
    root = api("git/trees", "POST", tree=tree)
    # Create only. Even a colliding branch must never be replaced.
    branch = f"axe-previews/pr-{number}-{env['GITHUB_RUN_ID']}-{env['GITHUB_RUN_ATTEMPT']}"
    commit = api("git/commits", "POST", message=f"Axe previews for {sha}",
                 tree=root["sha"], parents=[])
    api("git/refs", "POST", ref=f"refs/heads/{branch}", sha=commit["sha"])
    return commit["sha"]


def comment(pr, files, directory):
    number, sha = pr["number"], pr["head"]["sha"]
    current = subprocess.check_output(
        ["gh", "api", f"repos/{env['GITHUB_REPOSITORY']}/pulls/{number}", "--jq", ".head.sha"],
        text=True).strip()
    if current != sha:
        print("Skipping outdated PR head")
        return
    images, groups = screenshots(directory, files)
    endpoint = f"pulls/{number}/comments"
    existing = {c["body"].split("\n")[0] for c in api(endpoint)
                if c["user"]["login"] == "github-actions[bot]"}
    revision = None
    for (name, anchor), entries in groups.items():
        key = hashlib.sha256(json.dumps([name, anchor]).encode()).hexdigest()
        marker = f"<!-- axe:{sha}:{key} -->"
        if marker in existing:
            continue
        if not revision:
            revision = publish(images, number, sha)
        base = f"https://github.com/{env['GITHUB_REPOSITORY']}/blob/{revision}"
        body = [marker, "**Axe · SwiftUI**"]
        for source, line, pair in entries:
            label = html.escape(source).replace(chr(96), "&#96;").replace("\n", " ")
            body.append(f"\n<code>{label}#L{line}</code>\n")
            body.append("| Before | After |\n| --- | --- |")
            cells = [f'<img src="{base}/{index}.png?raw=true" width="320" />' for index in pair]
            if len(cells) == 1:
                cells.insert(0, "No baseline")
            body.append("| " + " | ".join(cells) + " |")
        position = dict(line=anchor, side="RIGHT") if anchor else dict(subject_type="file")
        api(endpoint, "POST", commit_id=sha, path=name, body="\n".join(body), **position)


def main(command):
    if env["GITHUB_EVENT_NAME"] != "pull_request":
        raise ValueError("Expected a pull_request event")
    pr = json.loads(Path(env["GITHUB_EVENT_PATH"]).read_text())["pull_request"]
    if pr["head"]["repo"]["full_name"] != env["GITHUB_REPOSITORY"]:
        raise ValueError("Fork PRs are unsupported")
    directory = Path(env["RUNNER_TEMP"]).resolve() / "axe-report"
    if command == "capture":
        capture(pr, directory)
    elif command == "comment":
        files = {f["filename"]: f.get("patch", "") for f in api(f"pulls/{pr['number']}/files")
                 if f["status"] != "removed" and f["filename"].endswith(".swift")}
        comment(pr, files, directory)
    else:
        raise ValueError(f"Unknown command: {command}")


if __name__ == "__main__":
    main(sys.argv[1])
