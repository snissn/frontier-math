#!/usr/bin/env python3
"""Deterministically stamp live manifest.json statistics into web/SKILL.md.

Rewrites ONLY:
  1. The YAML frontmatter `description:` line from a fixed template, and
  2. The markdown block delimited by `<!-- MANIFEST_STATS:START -->` and
     `<!-- MANIFEST_STATS:END -->`.

Stdlib-only and strictly idempotent: render(render(x)) == render(x).
"""

from __future__ import annotations

import argparse
import json
import pathlib
import sys
from typing import Any

START_MARKER = "<!-- MANIFEST_STATS:START -->"
END_MARKER = "<!-- MANIFEST_STATS:END -->"
DEFS_AND_TYPES_KINDS = ("def", "structure", "class", "inductive", "abbrev")


def _require_nonneg_int(value: Any, field_name: str) -> int:
    if isinstance(value, bool) or not isinstance(value, int) or value < 0:
        raise ValueError(f"manifest field {field_name!r} must be a non-negative integer, got {value!r}")
    return value


def _extract_kinds_map(raw_kinds: Any) -> dict[str, int]:
    if isinstance(raw_kinds, dict):
        out: dict[str, int] = {}
        for k, v in raw_kinds.items():
            if not isinstance(k, str) or not k:
                raise ValueError(f"manifest 'kinds' key must be non-empty string, got {k!r}")
            out[k] = _require_nonneg_int(v, f"kinds[{k!r}]")
        return out
    if isinstance(raw_kinds, list):
        out = {}
        for idx, item in enumerate(raw_kinds):
            if not isinstance(item, dict):
                raise ValueError(f"manifest 'kinds[{idx}]' must be an object, got {item!r}")
            name = item.get("name")
            count = item.get("count")
            if not isinstance(name, str) or not name:
                raise ValueError(f"manifest 'kinds[{idx}].name' must be non-empty string, got {name!r}")
            out[name] = _require_nonneg_int(count, f"kinds[{idx}].count")
        return out
    raise ValueError(f"manifest field 'kinds' must be a list or object, got {type(raw_kinds).__name__}")


def extract_manifest_stats(manifest: Any) -> dict[str, Any]:
    if not isinstance(manifest, dict):
        raise ValueError("manifest must be a JSON object")

    if "total_decls" not in manifest:
        raise ValueError("manifest missing required field 'total_decls'")
    total_decls = _require_nonneg_int(manifest["total_decls"], "total_decls")

    if "kinds" not in manifest:
        raise ValueError("manifest missing required field 'kinds'")
    kinds = _extract_kinds_map(manifest["kinds"])

    if "repos" not in manifest or not isinstance(manifest["repos"], list):
        raise ValueError("manifest missing required list field 'repos'")
    repo_count = len(manifest["repos"])

    commit_sha = manifest.get("commit_sha")
    if not isinstance(commit_sha, str) or not commit_sha.strip():
        raise ValueError("manifest missing required non-empty string field 'commit_sha'")
    commit_short = commit_sha.strip()[:12]

    built_at = manifest.get("built_at")
    if not isinstance(built_at, str) or not built_at.strip():
        raise ValueError("manifest missing required non-empty string field 'built_at'")
    built_at = built_at.strip()

    theorems = kinds.get("theorem", 0)
    lemmas = kinds.get("lemma", 0)
    defs_and_types = sum(kinds.get(k, 0) for k in DEFS_AND_TYPES_KINDS)
    manuscripts = kinds.get("manuscript", 0)

    return {
        "total_decls": total_decls,
        "theorems": theorems,
        "lemmas": lemmas,
        "defs_and_types": defs_and_types,
        "manuscripts": manuscripts,
        "repos": repo_count,
        "commit_short": commit_short,
        "built_at": built_at,
    }


def _render_description_line(stats: dict[str, Any]) -> str:
    return (
        f"description: Search {stats['total_decls']:,} indexed Lean 4 records "
        f"({stats['theorems']:,} theorems, {stats['lemmas']:,} lemmas, "
        f"{stats['defs_and_types']:,} defs/types, {stats['manuscripts']:,} manuscripts "
        f"across {stats['repos']:,} frontier math repositories) using the static TreeDB "
        f"index at https://math.treedb.dev."
    )


def _render_stats_block(stats: dict[str, Any]) -> str:
    lines = [
        START_MARKER,
        "| Metric | Count / Value |",
        "| --- | --- |",
        f"| Total indexed records | **{stats['total_decls']:,}** |",
        f"| Theorems (`kind=theorem`) | **{stats['theorems']:,}** |",
        f"| Lemmas (`kind=lemma`) | **{stats['lemmas']:,}** |",
        f"| Defs & types (`def`, `abbrev`, `structure`, `inductive`, `class`) | **{stats['defs_and_types']:,}** |",
        f"| Manuscripts (`kind=manuscript`) | **{stats['manuscripts']:,}** |",
        f"| Indexed repositories | **{stats['repos']:,}** |",
        f"| Snapshot commit | `{stats['commit_short']}` |",
        f"| Built at (UTC) | `{stats['built_at']}` |",
        END_MARKER,
    ]
    return "\n".join(lines)


def _rewrite_frontmatter_description(text: str, new_desc_line: str) -> str:
    lines = text.splitlines(keepends=True)
    if not lines or lines[0].strip() != "---":
        raise ValueError("SKILL.md missing opening YAML frontmatter delimiter '---'")

    end_idx = -1
    for i in range(1, len(lines)):
        if lines[i].strip() == "---":
            end_idx = i
            break
    if end_idx == -1:
        raise ValueError("SKILL.md missing closing YAML frontmatter delimiter '---'")

    desc_indices = [i for i in range(1, end_idx) if lines[i].startswith("description:")]
    if len(desc_indices) != 1:
        raise ValueError(
            f"SKILL.md YAML frontmatter must contain exactly one 'description:' line, found {len(desc_indices)}"
        )

    idx = desc_indices[0]
    newline = "\r\n" if lines[idx].endswith("\r\n") else "\n"
    lines[idx] = new_desc_line + newline
    return "".join(lines)


def _rewrite_manifest_stats_block(text: str, stats_block: str) -> str:
    start_count = text.count(START_MARKER)
    end_count = text.count(END_MARKER)
    if start_count != 1 or end_count != 1:
        raise ValueError(
            f"SKILL.md must contain exactly one {START_MARKER!r} and one {END_MARKER!r} "
            f"(found start={start_count}, end={end_count})"
        )
    start_idx = text.index(START_MARKER)
    end_idx = text.index(END_MARKER)
    if end_idx < start_idx:
        raise ValueError(f"SKILL.md marker {END_MARKER!r} appears before {START_MARKER!r}")

    return text[:start_idx] + stats_block + text[end_idx + len(END_MARKER) :]


def render_skill_md(skill_text: str, manifest: Any) -> str:
    stats = extract_manifest_stats(manifest)
    updated = _rewrite_frontmatter_description(skill_text, _render_description_line(stats))
    updated = _rewrite_manifest_stats_block(updated, _render_stats_block(stats))
    return updated


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Deterministically sync manifest.json counts into web/SKILL.md."
    )
    parser.add_argument("--manifest", required=True, help="Path to manifest.json")
    parser.add_argument("--skill", required=True, help="Path to input SKILL.md template")
    parser.add_argument("--out", required=True, help="Path to write rendered SKILL.md")
    args = parser.parse_args(argv)

    manifest_path = pathlib.Path(args.manifest)
    skill_path = pathlib.Path(args.skill)
    out_path = pathlib.Path(args.out)

    try:
        manifest_data = json.loads(manifest_path.read_text(encoding="utf-8"))
        skill_text = skill_path.read_text(encoding="utf-8")
        rendered = render_skill_md(skill_text, manifest_data)
    except Exception as exc:
        print(f"render_skill_md.py: error: {exc}", file=sys.stderr)
        return 1

    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(rendered, encoding="utf-8")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
