import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import review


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
            review.comment(pr, files, directory)
            create = gh.call_args_list[-2]
            self.assertIn("POST", create.args[0])
            self.assertEqual(json.loads(create.kwargs["input"])["ref"], "refs/heads/axe-previews/pr-5-7-1")
            data = json.loads(gh.call_args.kwargs["input"])
            self.assertEqual(data["path"], "A&B.swift")
            self.assertEqual(data["line"], 2)
            self.assertEqual(data["body"].count("<img"), 2)
            gh.reset_mock()
            gh.side_effect = ["abc", json.dumps([[dict(body=data["body"], user={"login": "github-actions[bot]"})]])]
            review.comment(pr, files, directory)
            self.assertEqual(gh.call_count, 2)
            gh.reset_mock()
            gh.side_effect = ["new-head"]
            review.comment(pr, files, directory)
            gh.assert_called_once()
            with self.assertRaises(ValueError):
                review.screenshots(directory, {})

    def test_new_preview(self):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp).resolve()
            (directory / "0-image.png").write_bytes(b"\x89PNG\r\n\x1a\n")
            (directory / "previews.json").write_text(json.dumps([dict(source="Test.swift", line=4)]))
            images, groups = review.screenshots(directory, {"Test.swift": "@@ -2 +4 @@\n+#Preview"})
            self.assertEqual(len(images), 1)
            self.assertEqual(groups[("Test.swift", 4)], [("Test.swift", 4, [0])])

    def run_main(self, tmp, command, entries=(), repo="demo/app"):
        """Run a command of the action with a fake axe that reports entries. Return its outputs."""
        event, output = tmp / "event.json", tmp / "output"
        event.write_text(json.dumps({"pull_request": {
            "number": 5, "base": {"sha": "base"},
            "head": {"sha": "head", "repo": {"full_name": repo}}}}))
        output.write_text("")

        def run(args, **_):
            if "report" in args:
                report = Path(args[args.index("-o") + 1])
                assets = report / "axe_swiftui_preview_report_assets"
                assets.mkdir(parents=True)
                (assets / "Test.png").write_bytes(b"\x89PNG\r\n\x1a\n")
                (report / "previews.json").write_text(json.dumps(entries))

        with patch.dict(review.env, GITHUB_EVENT_NAME="pull_request", GITHUB_EVENT_PATH=str(event),
                        GITHUB_OUTPUT=str(output), GITHUB_REPOSITORY="demo/app", RUNNER_TEMP=str(tmp)), \
                patch("review.subprocess.check_output", side_effect=["merge-base", "head"]), \
                patch("review.subprocess.run", side_effect=run):
            review.main(command)
        return output.read_text()

    def test_capture_then_comment(self):
        image = "axe_swiftui_preview_report_assets/Test.png"
        entry = dict(source="Test.swift", line=4, image=image, before=image, causes=["Test.swift"])
        with tempfile.TemporaryDirectory() as name:
            tmp = Path(name).resolve()
            self.assertEqual(self.run_main(tmp, "capture", [entry]), "captured=true\n")
            files = [dict(filename="Test.swift", status="modified", patch="@@ -4 +4 @@\n+#Preview"),
                     dict(filename="Old.swift", status="removed"),
                     dict(filename="README.md", status="modified")]
            with patch("review.api", return_value=files), patch("review.comment") as comment:
                self.run_main(tmp, "comment")
            _, changed, directory = comment.call_args.args
            self.assertEqual(changed, {"Test.swift": files[0]["patch"]})
            images, groups = review.screenshots(directory, changed)
            self.assertEqual(len(images), 2)
            self.assertEqual(groups, {("Test.swift", 4): [("Test.swift", 4, [0, 1])]})

    def test_capture_without_changes(self):
        with tempfile.TemporaryDirectory() as name:
            tmp = Path(name).resolve()
            self.assertEqual(self.run_main(tmp, "capture"), "")
            self.assertFalse((tmp / "axe-report").exists())

    def test_main_rejects(self):
        with tempfile.TemporaryDirectory() as name:
            tmp = Path(name).resolve()
            with self.assertRaisesRegex(ValueError, "Fork"):
                self.run_main(tmp, "capture", repo="fork/app")
            with self.assertRaisesRegex(ValueError, "Unknown command"):
                self.run_main(tmp, "both")
