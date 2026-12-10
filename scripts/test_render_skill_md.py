#!/usr/bin/env python3
"""Unit tests for scripts/render_skill_md.py."""

from __future__ import annotations

import json
import pathlib
import sys
import tempfile
import unittest

SCRIPTS_DIR = pathlib.Path(__file__).resolve().parent
REPO_ROOT = SCRIPTS_DIR.parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import render_skill_md  # noqa: E402


def sample_manifest_list_kinds() -> dict:
    return {
        "schema_version": 1,
        "commit_sha": "9db49283a52a6f78d0b0d109ace8139091679bfa",
        "built_at": "2026-12-09T06:28:48Z",
        "total_decls": 3564572,
        "kinds": [
            {"name": "theorem", "count": 2768891},
            {"name": "def", "count": 261460},
            {"name": "lemma", "count": 223338},
            {"name": "abbrev", "count": 170299},
            {"name": "structure", "count": 88339},
            {"name": "manuscript", "count": 25807},
            {"name": "inductive", "count": 20971},
            {"name": "class", "count": 5278},
            {"name": "megatheorem", "count": 186},
            {"name": "axiom", "count": 3},
        ],
        "repos": [{"id": f"r{i}"} for i in range(114)],
    }


SAMPLE_TEMPLATE = """---
name: frontier-math-treedb
description: Stale description mentioning 9.99M+ theorems in Lean 4.
---

# Header

Keep Lean 4 and `--max-decls-per-file 7` untouched.

<!-- MANIFEST_STATS:START -->
stale table content
<!-- MANIFEST_STATS:END -->

Footer text stays untouched.
"""


class RenderSkillMdTests(unittest.TestCase):
    def test_exact_count_rendering_and_idempotency(self) -> None:
        manifest = sample_manifest_list_kinds()
        rendered_once = render_skill_md.render_skill_md(SAMPLE_TEMPLATE, manifest)

        self.assertIn(
            "description: Search 3,564,572 indexed Lean 4 records "
            "(2,768,891 theorems, 223,338 lemmas, 546,347 defs/types, 25,807 manuscripts "
            "across 114 frontier math repositories) using the static TreeDB index at https://math.treedb.dev.",
            rendered_once,
        )
        self.assertIn("| Total indexed records | **3,564,572** |", rendered_once)
        self.assertIn("| Theorems (`kind=theorem`) | **2,768,891** |", rendered_once)
        self.assertIn("| Lemmas (`kind=lemma`) | **223,338** |", rendered_once)
        self.assertIn(
            "| Defs & types (`def`, `abbrev`, `structure`, `inductive`, `class`) | **546,347** |",
            rendered_once,
        )
        self.assertIn("| Manuscripts (`kind=manuscript`) | **25,807** |", rendered_once)
        self.assertIn("| Indexed repositories | **114** |", rendered_once)
        self.assertIn("| Snapshot commit | `9db49283a52a` |", rendered_once)
        self.assertIn("| Built at (UTC) | `2026-12-09T06:28:48Z` |", rendered_once)

        # Surrounding prose is preserved verbatim.
        self.assertIn("Keep Lean 4 and `--max-decls-per-file 7` untouched.", rendered_once)
        self.assertIn("Footer text stays untouched.", rendered_once)

        # Strict idempotency: render(render(x)) == render(x).
        rendered_twice = render_skill_md.render_skill_md(rendered_once, manifest)
        self.assertEqual(rendered_once, rendered_twice)

    def test_dict_kinds_supported(self) -> None:
        manifest = {
            "commit_sha": "abcdef1234567890",
            "built_at": "2026-12-10T00:00:00Z",
            "total_decls": 100,
            "kinds": {
                "theorem": 40,
                "lemma": 20,
                "def": 10,
                "structure": 5,
                "class": 3,
                "inductive": 2,
                "abbrev": 1,
                "manuscript": 4,
            },
            "repos": [{"id": "a"}, {"id": "b"}],
        }
        rendered = render_skill_md.render_skill_md(SAMPLE_TEMPLATE, manifest)
        self.assertIn("| Total indexed records | **100** |", rendered)
        self.assertIn("| Defs & types (`def`, `abbrev`, `structure`, `inductive`, `class`) | **21** |", rendered)
        self.assertIn("| Indexed repositories | **2** |", rendered)
        self.assertIn("| Snapshot commit | `abcdef123456` |", rendered)

    def test_checked_in_web_skill_md_is_canonical_and_idempotent(self) -> None:
        skill_path = REPO_ROOT / "web" / "SKILL.md"
        original = skill_path.read_text(encoding="utf-8")
        rendered = render_skill_md.render_skill_md(original, sample_manifest_list_kinds())
        self.assertEqual(
            original,
            rendered,
            "web/SKILL.md is out of sync with render_skill_md.py canonical output",
        )

    def test_missing_or_malformed_markers_fail(self) -> None:
        manifest = sample_manifest_list_kinds()

        # Missing START marker.
        no_start = SAMPLE_TEMPLATE.replace(render_skill_md.START_MARKER, "")
        with self.assertRaises(ValueError):
            render_skill_md.render_skill_md(no_start, manifest)

        # Missing END marker.
        no_end = SAMPLE_TEMPLATE.replace(render_skill_md.END_MARKER, "")
        with self.assertRaises(ValueError):
            render_skill_md.render_skill_md(no_end, manifest)

        # Reversed markers.
        reversed_markers = (
            "---\nname: x\ndescription: y\n---\n"
            f"{render_skill_md.END_MARKER}\n{render_skill_md.START_MARKER}\n"
        )
        with self.assertRaises(ValueError):
            render_skill_md.render_skill_md(reversed_markers, manifest)

        # Duplicate START markers.
        dup_start = SAMPLE_TEMPLATE + f"\n{render_skill_md.START_MARKER}\n"
        with self.assertRaises(ValueError):
            render_skill_md.render_skill_md(dup_start, manifest)

        # Missing frontmatter description.
        no_desc = "---\nname: x\n---\n<!-- MANIFEST_STATS:START -->\n<!-- MANIFEST_STATS:END -->\n"
        with self.assertRaises(ValueError):
            render_skill_md.render_skill_md(no_desc, manifest)

        # Missing frontmatter altogether.
        no_fm = "# Title\n<!-- MANIFEST_STATS:START -->\n<!-- MANIFEST_STATS:END -->\n"
        with self.assertRaises(ValueError):
            render_skill_md.render_skill_md(no_fm, manifest)

    def test_malformed_manifest_fails(self) -> None:
        base = sample_manifest_list_kinds()
        for missing_key in ("total_decls", "kinds", "repos", "commit_sha", "built_at"):
            bad = dict(base)
            del bad[missing_key]
            with self.assertRaises(ValueError, msg=f"expected failure when {missing_key} missing"):
                render_skill_md.render_skill_md(SAMPLE_TEMPLATE, bad)

        bad_bool = dict(base, total_decls=True)
        with self.assertRaises(ValueError):
            render_skill_md.render_skill_md(SAMPLE_TEMPLATE, bad_bool)

        bad_kinds = dict(base, kinds="invalid")
        with self.assertRaises(ValueError):
            render_skill_md.render_skill_md(SAMPLE_TEMPLATE, bad_kinds)

    def test_cli_end_to_end_and_in_place(self) -> None:
        manifest = sample_manifest_list_kinds()
        with tempfile.TemporaryDirectory() as td:
            root = pathlib.Path(td)
            manifest_path = root / "manifest.json"
            skill_path = root / "SKILL.md"
            out_path = root / "out" / "SKILL.md"

            manifest_path.write_text(json.dumps(manifest), encoding="utf-8")
            skill_path.write_text(SAMPLE_TEMPLATE, encoding="utf-8")

            rc = render_skill_md.main(
                ["--manifest", str(manifest_path), "--skill", str(skill_path), "--out", str(out_path)]
            )
            self.assertEqual(rc, 0)
            rendered = out_path.read_text(encoding="utf-8")
            self.assertIn("**3,564,572**", rendered)

            # In-place re-render is idempotent.
            rc2 = render_skill_md.main(
                ["--manifest", str(manifest_path), "--skill", str(out_path), "--out", str(out_path)]
            )
            self.assertEqual(rc2, 0)
            self.assertEqual(out_path.read_text(encoding="utf-8"), rendered)

            # Broken skill file exits non-zero.
            broken_skill = root / "broken.md"
            broken_skill.write_text("no markers here", encoding="utf-8")
            rc_fail = render_skill_md.main(
                ["--manifest", str(manifest_path), "--skill", str(broken_skill), "--out", str(out_path)]
            )
            self.assertNotEqual(rc_fail, 0)


if __name__ == "__main__":
    unittest.main()
