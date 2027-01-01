"""Capture affected SwiftUI previews and post them on a PR."""
import base64
from contextlib import contextmanager
import hashlib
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


@contextmanager
def checked_out(revision):
    """Switch the checkout itself to revision. Xcode would build a copy at another path from scratch."""
    def read(*args):
        return subprocess.check_output(["git", *args], text=True).strip()

    original = read("rev-parse", "--abbrev-ref", "HEAD")
    if original == "HEAD":  # detached
        original = read("rev-parse", "HEAD")
    # Without this, "stash create" fails if a file was only rewritten with the same content.
    read("update-index", "-q", "--refresh")
    changes = read("stash", "create")
    # Git would replace ignored files without a warning, such as a generated project that revision still tracks.
    subprocess.run(["git", "checkout", "--no-overwrite-ignore", "--detach", revision], check=True)
    try:
        yield
    finally:
        # --force: the build can change tracked files, such as Package.resolved.
        subprocess.run(["git", "checkout", "--force", original, "--"], check=True)
        if changes:
            subprocess.run(["git", "stash", "apply", changes], check=True)


def capture(pr, directory, compare):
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

    before, after = temp / "axe-before", temp / "axe-after"
    baseline = []
    if compare:
        with checked_out(base):
            subprocess.run(args + ["--affected-by", head, "-o", str(before)], check=True)
        baseline = ["--baseline", str(before)]
    subprocess.run(args + ["--affected-by", base, *baseline, "-o", str(after)], check=True)
    entries = json.loads((after / "previews.json").read_text())
    if not entries:
        print("No previews to post")
        return
    # Use predictable names independent of PR paths.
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
    for row in patch.split("\n"):  # splitlines() would also split at characters inside a line.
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
            # An earlier step of the job changed a file that the PR does not change.
            print(f"Skipping {source!r}: not affected by the files of the pull request")
            continue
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


def plain(text):
    """Escape text so that neither Markdown nor GitHub finds a link, a mention or a tag in it."""
    return "".join(c if c.isalnum() or c == "/" else f"&#{ord(c)};" for c in text)


def comment(pr, files, directory, compare):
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
    # GitHub rejects a comment of more than 65536 characters. A preview takes about 500.
    chunks = [(name, anchor, start, entries[start:start + 50])
              for (name, anchor), entries in groups.items() for start in range(0, len(entries), 50)]
    for name, anchor, start, entries in chunks:
        key = hashlib.sha256(json.dumps([name, anchor, start]).encode()).hexdigest()
        marker = f"<!-- axe:{sha}:{key} -->"
        if marker in existing:
            continue
        if not revision:
            revision = publish(images, number, sha)
        base = f"https://github.com/{env['GITHUB_REPOSITORY']}/blob/{revision}"
        body = [marker, "**Axe · SwiftUI**"]
        for source, line, pair in entries:
            body.append(f"\n<code>{plain(source)}#L{line}</code>\n")
            cells = [f'<img src="{base}/{index}.png?raw=true" width="320" />' for index in pair]
            if not compare:
                body += cells
                continue
            if len(cells) == 1:
                cells.insert(0, "No baseline")
            body.append("| Before | After |\n| --- | --- |")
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
    compare = env["COMPARE"] == "true"
    if command == "capture":
        capture(pr, directory, compare)
    elif command == "comment":
        files = {f["filename"]: f.get("patch", "") for f in api(f"pulls/{pr['number']}/files")
                 if f["status"] != "removed" and f["filename"].endswith(".swift")}
        comment(pr, files, directory, compare)
    else:
        raise ValueError(f"Unknown command: {command}")


if __name__ == "__main__":
    main(sys.argv[1])
