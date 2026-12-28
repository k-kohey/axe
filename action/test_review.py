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
