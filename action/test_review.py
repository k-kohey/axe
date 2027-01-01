import base64
from contextlib import redirect_stdout
import html
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

import review

PNG = b"\x89PNG\r\n\x1a\n"

# Reports one preview, unless Test.swift says otherwise. Changes a tracked file, as a build can do.
FAKE_AXE = f"""#!{sys.executable}
import json
from pathlib import Path
import sys

with open("../calls", "a") as calls:
    print(json.dumps([Path("Test.swift").read_text(), Path("Config").read_text(), sys.argv[1:]]), file=calls)
Path("Package.resolved").write_text("changed by the build")
view = Path("Test.swift").read_text()
if view == "broken":
    sys.exit(1)
report = Path(sys.argv[sys.argv.index("-o") + 1])
image = "axe_swiftui_preview_report_assets/Test.png"
(report / image).parent.mkdir(parents=True)
(report / image).write_bytes({PNG!r} + view.encode())
entry = dict(source="Test.swift", line=4, image=image, causes=["Test.swift"])
if "--baseline" in sys.argv:
    entry["before"] = image
if view == "escape":
    entry["image"] = "axe_swiftui_preview_report_assets/../../secret"
(report / "previews.json").write_text(json.dumps([] if view == "no previews" else [entry]))
"""


def git(*args):
    identity = ["-c", "user.name=test", "-c", "user.email=test@example.com"]
    return subprocess.run(["git", *identity, *args], check=True, capture_output=True, text=True).stdout.strip()


class FakeGitHub:
    """Answers the calls of gh, and keeps what it is told to create."""

    def __init__(self, head="head", comments=()):
        self.head, self.comments = head, list(comments)
        self.blobs, self.trees, self.commits, self.refs = [], [], [], {}

    def __call__(self, args, input=None, text=False):
        endpoint = args[2].removeprefix("repos/demo/app/")
        if endpoint == "pulls/5":
            return self.head + "\n"
        method = args[args.index("-X") + 1]
        if (endpoint, method) == ("pulls/5/comments", "GET"):
            half = len(self.comments) // 2
            pages = [self.comments[:half], self.comments[half:]]
            return json.dumps(pages if {"--paginate", "--slurp"} <= set(args) else pages[0]).encode()
        data = json.loads(input)
        created = {}
        if endpoint == "git/blobs":
            self.blobs.append(base64.b64decode(data["content"]))
            created = {"sha": len(self.blobs) - 1}
        elif endpoint == "git/trees":
            self.trees.append({entry["path"]: self.blobs[entry["sha"]] for entry in data["tree"]})
            created = {"sha": len(self.trees) - 1}
        elif endpoint == "git/commits":
            self.commits.append(self.trees[data["tree"]])
            created = {"sha": f"commit{len(self.commits) - 1}"}
        elif endpoint == "git/refs":
            self.refs[data["ref"]] = data["sha"]
        elif endpoint == "pulls/5/comments":
            self.comments.append(data | {"user": {"login": "github-actions[bot]"}})
        else:
            raise AssertionError(f"Unexpected request: {method} {endpoint}")
        return json.dumps(created).encode()

    def images(self, comment):
        """The images that a reader of the comment sees."""
        links = re.findall(r'src="https://github.com/demo/app/blob/commit(\d+)/([^"?]+)\?raw=true"', comment["body"])
        return [self.commits[int(commit)][path] for commit, path in links]


class AnchorTest(unittest.TestCase):
    def test_anchor(self):
        diff = "@@ -2,1 +3,2 @@\n-old\n+new\n #Preview\n@@ -30 +31 @@\n-old\n+new"
        for preview, line in ((3, 3), (4, 4), (5, 3), (16, 3), (22, 31), (99, 31)):
            with self.subTest(preview=preview):
                self.assertEqual(review.anchor_line(diff, preview), line)

    def test_nothing_to_anchor_to(self):
        self.assertIsNone(review.anchor_line("@@ -1 +0,0 @@\n-old", 20))
        self.assertIsNone(review.anchor_line("", 20))

    def test_lines_end_only_where_git_ends_them(self):
        diff = "@@ -1,0 +1,3 @@\n+let a = \"\u2028 \x0c b\"\n+\n+#Preview\n\\ No newline at end of file"
        self.assertEqual(review.anchor_line(diff, 3), 3)
        self.assertEqual(review.anchor_line(diff, 9), 3)


class CommentTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.directory = Path(tmp.name).resolve()
        self.github = FakeGitHub()

    def report(self, *entries):
        """Writes a report with an own image for each screenshot."""
        for i, entry in enumerate(entries):
            entry.setdefault("causes", [])
            for field in ("before", "image"):
                (self.directory / f"{i}-{field}.png").write_bytes(PNG + f"{i} {field}".encode())
        (self.directory / "previews.json").write_text(json.dumps(entries))

    def comment(self, files, compare=False, run="7"):
        """Returns the comments that this run adds."""
        known = len(self.github.comments)
        with (patch.dict(review.env, GITHUB_REPOSITORY="demo/app", GITHUB_RUN_ID=run, GITHUB_RUN_ATTEMPT="1"),
              patch("review.subprocess.check_output", self.github), redirect_stdout(io.StringIO())):
            review.comment({"number": 5, "head": {"sha": "head"}}, files, self.directory, compare)
        return self.github.comments[known:]

    def test_comments_on_the_line_of_the_preview(self):
        self.report(dict(source="Test.swift", line=4), dict(source="Other.swift", line=9))
        first, second = self.comment({"Test.swift": "@@ -3 +3,2 @@\n+new\n #Preview", "Other.swift": ""})

        self.assertEqual((first["path"], first["line"], first["side"]), ("Test.swift", 4, "RIGHT"))
        self.assertEqual(first["commit_id"], "head")
        self.assertNotIn("Before", first["body"])
        self.assertEqual(self.github.images(first), [PNG + b"0 image"])
        # GitHub sends no patch for a large diff.
        self.assertEqual((second["path"], second["subject_type"]), ("Other.swift", "file"))
        self.assertNotIn("line", second)
        self.assertEqual(self.github.images(second), [PNG + b"1 image"])
        # Without a branch, GitHub would delete the images.
        self.assertEqual(self.github.refs, {"refs/heads/axe-previews/pr-5-7-1": "commit0"})

    def test_a_changed_view_shows_its_previews_in_other_files(self):
        self.report(dict(source="Parent.swift", line=15, causes=["Unchanged.swift", "A&B.swift"]),
                    dict(source="Another.swift", line=3, causes=["A&B.swift"]))
        (comment,) = self.comment({"A&B.swift": "@@ -1 +1,2 @@\n context\n+first\n@@ -14,0 +15 @@\n+second"})
        self.assertEqual((comment["path"], comment["line"]), ("A&B.swift", 2))
        self.assertEqual(self.github.images(comment), [PNG + b"0 image", PNG + b"1 image"])
        self.assertIn("#L15", comment["body"])
        self.assertIn("#L3", comment["body"])

    def test_compares_with_the_base(self):
        self.report(dict(source="Test.swift", line=4, before=True), dict(source="New.swift", line=4))
        changed, new = self.comment({"Test.swift": "", "New.swift": ""}, compare=True)
        self.assertEqual(self.github.images(changed), [PNG + b"0 before", PNG + b"0 image"])
        self.assertIn("| Before | After |\n| --- | --- |\n| <img", changed["body"])
        self.assertEqual(self.github.images(new), [PNG + b"1 image"])
        self.assertIn("| No baseline | <img", new["body"])

    def test_skips_previews_that_the_pull_request_does_not_affect(self):
        self.report(dict(source="Test.swift", line=4))
        self.assertEqual(self.comment({"README.swift": ""}), [])
        self.assertEqual(self.github.refs, {})

    def test_a_second_run_adds_only_what_is_missing(self):
        self.report(dict(source="A.swift", line=1), dict(source="B.swift", line=1))
        files = {"A.swift": "", "B.swift": ""}
        posted = self.comment(files)
        self.assertEqual(self.comment(files), [])

        self.github.comments = [posted[0]]
        (again,) = self.comment(files, run="8")
        self.assertEqual(again["path"], "B.swift")
        self.assertEqual(self.github.images(again), [PNG + b"1 image"])

        # Anybody could write the marker.
        self.github.comments = [comment | {"user": {"login": "somebody"}} for comment in posted]
        self.assertEqual(len(self.comment(files, run="9")), 2)

    def test_does_not_comment_on_an_outdated_head(self):
        self.report(dict(source="Test.swift", line=4))
        self.github.head = "newer"
        self.assertEqual(self.comment({"Test.swift": ""}), [])
        self.assertEqual(self.github.refs, {})

    def test_splits_what_github_would_reject(self):
        count = 300
        self.report(*(dict(source=f"Sources/Feature/Views/View{i}.swift", line=10, causes=["Color.swift"], before=True)
                      for i in range(count)))
        comments = self.comment({"Color.swift": ""}, compare=True)
        self.assertLess(max(len(comment["body"]) for comment in comments), 65536)
        images = [image for comment in comments for image in self.github.images(comment)]
        self.assertEqual(images, [PNG + f"{i} {field}".encode() for i in range(count) for field in ("before", "image")])
        self.assertEqual(self.comment({"Color.swift": ""}, compare=True), [])

    def test_a_file_name_is_only_text(self):
        for name in ("<img src=x onerror=alert(1)>", "</code>**bold**", "`code`", "_My_*View*", "[a](b)", "![a](b)",
                     "a\n\n# Heading", "@somebody", "www.example.com", "https:__example.com", "a|b", "&lt;", "\\*"):
            with self.subTest(name=name):
                self.report(dict(source=name, line=4, causes=["Test.swift"]))
                self.github = FakeGitHub()
                (comment,) = self.comment({"Test.swift": ""})
                label = re.fullmatch(r"<code>(.*)#L4</code>", comment["body"].splitlines()[3])[1]
                self.assertEqual(html.unescape(label), name)
                # Nothing is left that Markdown or GitHub gives a meaning to.
                self.assertRegex(label, r"^(\w|/|&#\d+;)*$")
                self.assertNotIn("_", label)

    def test_rejects_files_that_are_no_screenshots(self):
        # The build runs code of the pull request, which can write into the report.
        files = {"Test.swift": ""}
        secret = self.directory / "secret"
        secret.write_bytes(PNG)
        image = self.directory / "0-image.png"

        self.report(dict(source="Test.swift", line=4))
        image.write_bytes(b"token")
        with self.assertRaisesRegex(ValueError, "Invalid screenshot"):
            self.comment(files)

        image.unlink()
        image.symlink_to(secret)
        with self.assertRaisesRegex(ValueError, "Unexpected screenshot path"):
            self.comment(files)
        self.assertEqual(self.github.blobs, [])


class MainTest(unittest.TestCase):
    """Runs the commands in a real Git repository with a fake axe."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.addCleanup(os.chdir, os.getcwd())
        self.tmp = Path(tmp.name).resolve()
        (self.tmp / "repo").mkdir()
        os.chdir(self.tmp / "repo")
        axe = self.tmp / "axe-bin" / "axe"
        axe.parent.mkdir()
        axe.write_text(FAKE_AXE)
        axe.chmod(0o755)
        git("init", "-q", "-b", "main")
        Path("Config").write_text("original")

    def commit(self, view):
        Path("Test.swift").write_text(view)
        Path("Package.resolved").write_text(f"resolved for {view}")
        git("add", "-A")
        git("commit", "-q", "-m", view)
        return git("rev-parse", "HEAD")

    def commit_both(self, base="old view", head="new view"):
        self.base, self.head = self.commit(base), self.commit(head)
        git("checkout", "-q", "--detach")  # like actions/checkout with a SHA

    def run_main(self, command, compare=False, repo="demo/app", **environment):
        event, output = self.tmp / "event.json", self.tmp / "output"
        event.write_text(json.dumps({"pull_request": {
            "number": 5, "base": {"sha": self.base},
            "head": {"sha": self.head, "repo": {"full_name": repo}}}}))
        output.write_text("")
        environment = dict(GITHUB_EVENT_NAME="pull_request", GITHUB_EVENT_PATH=str(event),
                           GITHUB_OUTPUT=str(output), GITHUB_REPOSITORY="demo/app",
                           RUNNER_TEMP=str(self.tmp), COMPARE=str(compare).lower()) | environment
        with patch.dict(review.env, environment):
            review.main(command)
        return output.read_text()

    def calls(self):
        return [json.loads(line) for line in (self.tmp / "calls").read_text().splitlines()]

    def test_builds_only_the_head_by_default(self):
        self.commit_both()
        self.assertEqual(self.run_main("capture"), "captured=true\n")
        (view, _, args), = self.calls()
        self.assertEqual(view, "new view")
        self.assertEqual(args[args.index("--affected-by") + 1], self.base)
        self.assertNotIn("--baseline", args)
        files = [dict(filename="Test.swift", status="modified", patch="@@ -4 +4 @@\n+#Preview"),
                 dict(filename="Old.swift", status="removed"),
                 dict(filename="README.md", status="modified")]
        with patch("review.api", return_value=files), patch("review.comment") as comment:
            self.run_main("comment")
        _, changed, directory, compare = comment.call_args.args
        self.assertFalse(compare)
        self.assertEqual(changed, {"Test.swift": files[0]["patch"]})
        images, groups = review.screenshots(directory, changed)
        self.assertEqual(images, [PNG + b"new view"])
        self.assertEqual(groups, {("Test.swift", 4): [("Test.swift", 4, [0])]})

    def test_compares_with_the_base(self):
        self.commit_both()
        self.assertEqual(self.run_main("capture", compare=True), "captured=true\n")
        (before, _, base_args), (after, _, head_args) = self.calls()
        self.assertEqual((before, after), ("old view", "new view"))
        self.assertEqual(base_args[base_args.index("--affected-by") + 1], self.head)
        self.assertEqual(head_args[head_args.index("--affected-by") + 1], self.base)
        self.assertEqual(head_args[head_args.index("--baseline") + 1], base_args[base_args.index("-o") + 1])
        images, _ = review.screenshots(self.tmp / "axe-report", {"Test.swift": ""})
        self.assertEqual(images, [PNG + b"old view", PNG + b"new view"])

    def test_restores_the_checkout(self):
        self.commit_both(base="broken")
        Path("Config").write_text("changed by an earlier step")
        with self.assertRaises(subprocess.CalledProcessError):
            self.run_main("capture", compare=True)
        (_, config, _), = self.calls()
        self.assertEqual(config, "changed by an earlier step")
        self.assertEqual(git("rev-parse", "HEAD"), self.head)
        self.assertEqual(git("status", "--porcelain"), "M Config")
        self.assertEqual(Path("Config").read_text(), "changed by an earlier step")
        self.assertEqual(git("stash", "list"), "")

    def test_accepts_files_rewritten_with_the_same_content(self):
        self.commit_both()
        os.utime("Config", (0, 0))
        self.assertEqual(self.run_main("capture", compare=True), "captured=true\n")
        self.assertEqual(len(self.calls()), 2)
        self.assertEqual(git("rev-parse", "HEAD"), self.head)

    def test_restores_changes_next_to_rewritten_files(self):
        self.commit_both()
        os.utime("Test.swift", (0, 0))
        Path("Config").write_text("changed by an earlier step")
        self.run_main("capture", compare=True)
        self.assertEqual(Path("Config").read_text(), "changed by an earlier step")
        self.assertEqual(git("rev-parse", "HEAD"), self.head)

    def test_returns_to_a_branch(self):
        self.commit_both()
        git("checkout", "-q", "main")
        self.run_main("capture", compare=True)
        self.assertEqual(git("symbolic-ref", "--short", "HEAD"), "main")

    def test_keeps_ignored_files_that_the_base_tracks(self):
        Path("App.xcodeproj").write_text("tracked")
        self.base = self.commit("old view")
        git("rm", "-q", "App.xcodeproj")
        Path(".gitignore").write_text("App.xcodeproj")
        self.head = self.commit("new view")
        Path("App.xcodeproj").write_text("generated by an earlier step")
        with self.assertRaises(subprocess.CalledProcessError):
            self.run_main("capture", compare=True)
        self.assertEqual(Path("App.xcodeproj").read_text(), "generated by an earlier step")
        self.assertEqual(git("rev-parse", "HEAD"), self.head)

    def test_nothing_to_post(self):
        self.commit_both(head="no previews")
        self.assertEqual(self.run_main("capture"), "")
        self.assertFalse((self.tmp / "axe-report").exists())

    def test_inputs_reach_axe_as_they_are(self):
        self.commit_both()
        self.run_main("capture", PROJECT="my apps/$(id).xcodeproj", WORKSPACE="", SCHEME="--help")
        (_, _, args), = self.calls()
        self.assertIn("--project=my apps/$(id).xcodeproj", args)
        self.assertIn("--scheme=--help", args)
        self.assertNotIn("--workspace", " ".join(args))

    def test_takes_images_only_from_the_report(self):
        (self.tmp / "secret").write_bytes(PNG)
        self.commit_both(head="escape")
        with self.assertRaisesRegex(ValueError, "Unexpected report path"):
            self.run_main("capture")

    def test_needs_the_head_of_the_pull_request(self):
        self.commit_both()
        git("checkout", "-q", self.base)  # actions/checkout uses a merge commit by default
        with self.assertRaisesRegex(ValueError, "Check out the PR head"):
            self.run_main("capture")
        self.assertFalse((self.tmp / "calls").exists())

    def test_rejects(self):
        self.commit_both()
        # It would run the code of strangers with the secrets of the repository.
        with self.assertRaisesRegex(ValueError, "Expected a pull_request event"):
            self.run_main("capture", GITHUB_EVENT_NAME="pull_request_target")
        with self.assertRaisesRegex(ValueError, "Fork"):
            self.run_main("capture", repo="fork/app")
        with self.assertRaisesRegex(ValueError, "Unknown command"):
            self.run_main("both")


class SetupTest(unittest.TestCase):
    """Runs setup.sh with fakes of the tools that download or build something."""

    def run_setup(self, version):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name).resolve() / "my runner"
        action, tools, log = root / "action", root / "tools", root / "log"
        (action / ".mise").mkdir(parents=True)
        shutil.copy(Path(review.__file__).parent.parent / "install.sh", action)
        (action / ".mise" / "generate-idb.sh").write_text('echo generate-idb >> "$LOG"')
        tools.mkdir()
        for tool in ("curl", "go", "brew", "idb_companion", "protoc"):
            # Writes the file after -o, as curl and "go build" do.
            (tools / tool).write_text(f"""#!/bin/sh
echo "{tool} $*" >> "$LOG"
while [ $# -gt 0 ]; do [ "$1" = -o ] && echo {tool} > "$2"; shift; done
""")
            (tools / tool).chmod(0o755)
        script = Path(review.__file__).parent / "setup.sh"
        subprocess.run(["bash", script], check=True, capture_output=True, timeout=30, env={
            "PATH": f"{tools}:/usr/bin:/bin", "HOME": str(root), "LOG": str(log), "VERSION": version,
            "GITHUB_ACTION_PATH": str(action), "RUNNER_TEMP": str(root / "temp")})
        axe = root / "temp" / "axe-bin" / "axe"
        self.assertTrue(os.access(axe, os.R_OK))
        return axe.read_text().strip(), log.read_text()

    def test_a_release_uses_its_own_binary(self):
        source, log = self.run_setup("v1.20.3")
        self.assertEqual(source, "curl")
        self.assertRegex(log, r"/k-kohey/axe/releases/download/v1\.20\.3/axe-darwin-")
        self.assertNotIn("go ", log)

    def test_anything_else_is_built_from_source(self):
        for version in ("main", "", "v1", "v1.2.3-beta", "v1.2.3/../evil"):
            with self.subTest(version=version):
                source, log = self.run_setup(version)
                self.assertEqual(source, "go")
                self.assertNotIn("curl", log)
                self.assertLess(log.index("generate-idb"), log.index("go build"))
