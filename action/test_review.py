import json
import os
from pathlib import Path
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
(report / "previews.json").write_text(json.dumps([] if view == "no previews" else [entry]))
"""


def git(*args):
    identity = ["-c", "user.name=test", "-c", "user.email=test@example.com"]
    return subprocess.run(["git", *identity, *args], check=True, capture_output=True, text=True).stdout.strip()


class ReviewTest(unittest.TestCase):
    def test_diff(self):
        diff = "@@ -2,1 +3,2 @@\n-old\n+new\n #Preview\n@@ -30 +31 @@\n-old\n+new"
        self.assertEqual(review.anchor_line(diff, 4), 4)
        self.assertEqual(review.anchor_line(diff, 22), 31)
        self.assertIsNone(review.anchor_line("@@ -1 +0,0 @@\n-old", 20))

    @patch.dict(review.env, GITHUB_REPOSITORY="demo/app", GITHUB_RUN_ID="7", GITHUB_RUN_ATTEMPT="1")
    @patch("review.subprocess.check_output")
    def test_comment(self, gh):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp).resolve()
            for field in ("before", "image"):
                (directory / f"0-{field}.png").write_bytes(b"\x89PNG\r\n\x1a\n")
            report = directory / "previews.json"
            report.write_text(json.dumps([dict(source="Parent.swift", line=15, before=True,
                                               causes=["A&B.swift"])]))
            pr = {"number": 5, "head": {"sha": "abc"}}
            files = {"A&B.swift": "@@ -1 +1,2 @@\n context\n+test"}
            gh.side_effect = ["abc", b"[[]]", b'{"sha":"1"}', b'{"sha":"2"}', b'{"sha":"3"}',
                              b'{"sha":"4"}', b"{}", b"{}"]
            review.comment(pr, files, directory, True)
            create = gh.call_args_list[-2]
            self.assertIn("POST", create.args[0])
            self.assertEqual(json.loads(create.kwargs["input"])["ref"], "refs/heads/axe-previews/pr-5-7-1")
            data = json.loads(gh.call_args.kwargs["input"])
            self.assertEqual(data["path"], "A&B.swift")
            self.assertEqual(data["line"], 2)
            self.assertEqual(data["body"].count("<img"), 2)
            self.assertIn("| Before | After |", data["body"])
            gh.reset_mock()
            gh.side_effect = ["abc", json.dumps([[dict(body=data["body"], user={"login": "github-actions[bot]"})]])]
            review.comment(pr, files, directory, True)
            self.assertEqual(gh.call_count, 2)
            gh.reset_mock()
            gh.side_effect = ["new-head"]
            review.comment(pr, files, directory, True)
            gh.assert_called_once()
            self.assertEqual(review.screenshots(directory, {}), ([], {}))

    def test_new_preview(self):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp).resolve()
            (directory / "0-image.png").write_bytes(b"\x89PNG\r\n\x1a\n")
            (directory / "previews.json").write_text(json.dumps([dict(source="Test.swift", line=4)]))
            images, groups = review.screenshots(directory, {"Test.swift": "@@ -2 +4 @@\n+#Preview"})
            self.assertEqual(len(images), 1)
            self.assertEqual(groups[("Test.swift", 4)], [("Test.swift", 4, [0])])

    @patch.dict(review.env, GITHUB_REPOSITORY="demo/app")
    @patch("review.publish", return_value="abc")
    @patch("review.subprocess.check_output", return_value="head")
    def test_comment_on_new_preview(self, _, publish):
        for compare in (True, False):
            with tempfile.TemporaryDirectory() as tmp, patch("review.api", return_value=[]) as api:
                directory = Path(tmp).resolve()
                (directory / "0-image.png").write_bytes(PNG)
                (directory / "previews.json").write_text(json.dumps([dict(source="Test.swift", line=4)]))
                review.comment({"number": 5, "head": {"sha": "head"}},
                               {"Test.swift": "@@ -2 +4 @@\n+#Preview"}, directory, compare)
                body = api.call_args.kwargs["body"]
                self.assertEqual(body.count("<img"), 1)
                self.assertEqual("| No baseline |" in body, compare)
                self.assertEqual("Before" in body, compare)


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

    def run_main(self, command, compare=False, repo="demo/app"):
        event, output = self.tmp / "event.json", self.tmp / "output"
        event.write_text(json.dumps({"pull_request": {
            "number": 5, "base": {"sha": self.base},
            "head": {"sha": self.head, "repo": {"full_name": repo}}}}))
        output.write_text("")
        with patch.dict(review.env, GITHUB_EVENT_NAME="pull_request", GITHUB_EVENT_PATH=str(event),
                        GITHUB_OUTPUT=str(output), GITHUB_REPOSITORY="demo/app",
                        RUNNER_TEMP=str(self.tmp), COMPARE=str(compare).lower()):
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

    def test_rejects(self):
        self.commit_both()
        with self.assertRaisesRegex(ValueError, "Fork"):
            self.run_main("capture", repo="fork/app")
        with self.assertRaisesRegex(ValueError, "Unknown command"):
            self.run_main("both")
