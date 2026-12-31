import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


class GatePacketTest(unittest.TestCase):
    def test_saved_final_message_and_empty_cell(self):
        source = Path(__file__).resolve().parents[1]
        with tempfile.TemporaryDirectory() as workdir:
            root = Path(workdir)
            judge = root / "judge"
            for name in ("build_packets.py", "gate/build.py", "prompts/judge-rubric2.txt"):
                target = judge / name
                target.parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(source / name, target)

            (judge / "truth-relabel.json").write_text("{}")
            for corpus, folder, points, models, roles in (
                ("seeded", "seeded", "p01,p02,p04,p08,p09,p10,p12,p13,p15,p16",
                 ("qwen4-512", "gpt-6.2-sol"), ("design", "code", "test", "docs")),
                ("c2", "corpus2", "round-01,round-02,round-07,round-08,round-12",
                 ("qwen4-512",), ("test", "docs")),
            ):
                runs = root / "agentic" / f"runs.{folder}.019fd84e"
                for point in points.split(","):
                    replay = root / folder / "replay" / point
                    replay.mkdir(parents=True)
                    (replay / "meta.json").write_text(json.dumps({
                        "title": "Example change", "base_sha": "base", "reviewed_head_sha": "head",
                    }))
                    (replay / "diff.patch").write_text("Example diff\n")
                    for role in roles:
                        if corpus == "c2":
                            (replay / f"{role}.md").write_text("Example cloud review\n")
                        for model in models:
                            cell = runs / model / point / role / "r1"
                            cell.mkdir(parents=True)
                            (cell / "metrics.json").write_text('{"summary_file": "comment-1.md"}')
                            (cell / "comment-1.md").write_text("Example baseline review\n")
                sources = [f"agentic:{model}" for model in models]
                if corpus == "c2":
                    sources.append("cloud")
                subprocess.run([sys.executable, "build_packets.py", "--corpus", corpus,
                                "--sources", ",".join(sources)], cwd=judge, check=True)

            candidate = root / "agentic" / "runs.seeded.019fd84e" / "qwen4-full"
            review = "## Test Review\n\nThe regression test checks the result."
            for point, filename in (("p08", "salvaged-review.md"), ("p01", None)):
                cell = candidate / point / "test" / "r1"
                cell.mkdir(parents=True)
                (cell / "metrics.json").write_text(json.dumps({"summary_file": filename}))
                if filename:
                    (cell / filename).write_text(review)

            subprocess.run([sys.executable, "gate/build.py"], cwd=judge, check=True)
            key = json.loads((judge / "gate/key.json").read_text())
            packets = {entry["cell"]: (packet, entry) for packet, entry in key.items()
                       if entry["source"] == "agentic:qwen4-full"}
            for point, lost, expected in (("p08", False, review),
                                          ("p01", True, "_(No review was posted for this role.)_")):
                packet, entry = packets[f"seeded:{point}:test"]
                with self.subTest(point=point):
                    self.assertEqual(lost, entry["no_review"])
                    self.assertIn(expected, (judge / "gate/packets" / packet / "review.md").read_text())
