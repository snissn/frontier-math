package leanparse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseSource_NamespacesAttrsAndKinds(t *testing.T) {
	src := `module
public import Mathlib.Algebra.Lie.Basic

/-!
# Sample Module Doc
Ignored as declaration doc.
-/

public section

namespace PaperLib.Algebra.Lie

/-- A Lie bialgebra structure over a commutative ring. -/
structure LieBialgebra (R L : Type*) [CommRing R] where
  cobracket : L → L

private theorem helper_hidden (x : Nat) : x = x := rfl

/-- Drinfeld's coboundary theorem for semisimple Lie algebras. -/
@[simp, megatheorem]
theorem drinfeld_coboundary (R L : Type*) : True := by
  trivial

/-- Canonical external megatheorem pillar. -/
megatheorem kac_roan_wakimoto_minimal_qhr (x : Nat) :
    x = x

@[megatheorem_corollary]
def qhrReducedModule (x : Nat) : Nat := x

end PaperLib.Algebra.Lie
`

	decls := ParseSource(src, "PaperLib/Algebra/Lie/Bialgebra.lean", nil, nil)
	if len(decls) != 4 {
		t.Fatalf("expected 4 public decls (private skipped), got %d: %+v", len(decls), decls)
	}

	if decls[0].Name != "PaperLib.Algebra.Lie.LieBialgebra" || decls[0].Short != "LieBialgebra" {
		t.Fatalf("decl[0] name mismatch: %+v", decls[0])
	}
	if decls[0].Kind != "structure" || decls[0].Area != "Algebra" || decls[0].Subarea != "Lie" {
		t.Fatalf("decl[0] metadata mismatch: %+v", decls[0])
	}
	if decls[0].Module != "PaperLib.Algebra.Lie.Bialgebra" {
		t.Fatalf("decl[0] module mismatch: %q", decls[0].Module)
	}
	if !strings.Contains(decls[0].Doc, "Lie bialgebra structure") {
		t.Fatalf("decl[0] doc mismatch: %q", decls[0].Doc)
	}
	if strings.Contains(decls[0].Sig, "where") {
		t.Fatalf("decl[0] sig should stop before where: %q", decls[0].Sig)
	}

	if decls[1].Short != "drinfeld_coboundary" || !decls[1].Mega || decls[1].Kind != "megatheorem" {
		t.Fatalf("decl[1] megatheorem attr mismatch: %+v", decls[1])
	}
	if decls[2].Short != "kac_roan_wakimoto_minimal_qhr" || !decls[2].Mega || decls[2].Kind != "megatheorem" {
		t.Fatalf("decl[2] megatheorem keyword mismatch: %+v", decls[2])
	}
	if decls[3].Short != "qhrReducedModule" || !decls[3].Mega || decls[3].Kind != "def" {
		t.Fatalf("decl[3] megatheorem_corollary mismatch: %+v", decls[3])
	}
}

func TestParseSource_TruncationLimits(t *testing.T) {
	longDoc := strings.Repeat("αβγδε ", 80)
	longSig := strings.Repeat("(x : Nat) → ", 40) + "Nat"
	src := "/-- " + longDoc + " -/\ndef bigDecl " + longSig + " := 0\n"
	decls := ParseSource(src, "PaperLib/Analysis/ODE/Test.lean", nil, nil)
	if len(decls) != 1 {
		t.Fatalf("expected 1 decl, got %d", len(decls))
	}
	if len(decls[0].Doc) > MaxDocBytes {
		t.Fatalf("doc exceeds MaxDocBytes: %d > %d", len(decls[0].Doc), MaxDocBytes)
	}
	if len(decls[0].Sig) > MaxSigBytes {
		t.Fatalf("sig exceeds MaxSigBytes: %d > %d", len(decls[0].Sig), MaxSigBytes)
	}
}

func TestTaxonomyAndAnnotations(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	taxJSON := `{
  "schema_version": 1,
  "areas": {"Algebra": {}, "Topology": {}},
  "legacy_l2_redirects": {
    "Topology/BMetricSpace": {"target": "Topology/MetricSpace", "reason": "test"}
  }
}`
	if err := os.WriteFile(filepath.Join(tmp, "scripts", "canonical_l2_taxonomy.json"), []byte(taxJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	tax, err := LoadTaxonomy(tmp)
	if err != nil {
		t.Fatalf("LoadTaxonomy: %v", err)
	}
	area, sub := tax.NormalizeAreaSubarea("PaperLib/Topology/BMetricSpace/Foo.lean")
	if area != "Topology" || sub != "MetricSpace" {
		t.Fatalf("expected Topology/MetricSpace, got %s/%s", area, sub)
	}

	annDir := filepath.Join(tmp, "annotations", "PaperLib", "Algebra", "Lie")
	if err := os.MkdirAll(annDir, 0o755); err != nil {
		t.Fatal(err)
	}
	jsonl := `{"relation":"exactMatch","object":[{"location":{"module":"PaperLib.Algebra.Lie.Test","declaration":"LieAlgebra.Heisenberg"}}],"subject":[{"uri":"https://doi.org/10.1007/test","citation":{"title":"Lie Groups","author":[{"family":"Hall","given":"Brian"}],"issued":{"date-parts":[[2015]]},"DOI":"10.1007/test"}}]}
`
	if err := os.WriteFile(filepath.Join(annDir, "Test.jsonl"), []byte(jsonl), 0o644); err != nil {
		t.Fatal(err)
	}
	ann, err := LoadAnnotations(tmp)
	if err != nil {
		t.Fatalf("LoadAnnotations: %v", err)
	}
	refs := ann.Lookup("PaperLib.Algebra.Lie.Test", "PaperLib.LieAlgebra.Heisenberg", "Heisenberg")
	if len(refs) != 1 || refs[0].Title != "Lie Groups" || refs[0].Authors != "Hall" || refs[0].Year != 2015 || refs[0].DOI != "10.1007/test" {
		t.Fatalf("unexpected refs: %+v", refs)
	}
}

func TestParseSource_BodyRefsExtractionAndJSONOmission(t *testing.T) {
	src := `module
namespace PaperLib.Algebra.Lie

/-- Base helper lemma. -/
lemma base_lemma (n : Nat) : n = n := by
  -- fake_line_comment_ref should be ignored
  /- fake_block_comment_ref
     /- nested_comment_ref -/
     still_in_block_comment -/
  let msg := "fake_string_ref \"escaped_string_ref\""
  exact rfl

/-- Intermediate lemma without naming helpers in doc. -/
lemma mid_lemma (n : Nat) : n = n := by
  have h := PaperLib.Algebra.Lie.base_lemma n
  exact h

private lemma hidden_boundary_lemma : True := by
  exact leaked_from_private

instance : Inhabited Nat where
  default := leaked_from_instance

example : True := by
  exact leaked_from_example

/-- Final theorem calling mid_lemma and dot notation. -/
theorem final_thm (n : Nat) : n = n := by
  have h1 := mid_lemma n
  exact h1

end PaperLib.Algebra.Lie
-- Trailing code after end should not leak
def trailing_ignored : Nat := leaked_after_end
`
	decls := ParseSource(src, "PaperLib/Algebra/Lie/Chain.lean", nil, nil)
	if len(decls) != 4 {
		t.Fatalf("expected 4 decls (base_lemma, mid_lemma, final_thm, trailing_ignored), got %d: %+v", len(decls), decls)
	}

	// base_lemma should NOT contain comment refs, string refs, keywords, or self-name.
	for _, forbidden := range []string{
		"fake_line_comment_ref",
		"fake_block_comment_ref",
		"nested_comment_ref",
		"still_in_block_comment",
		"fake_string_ref",
		"escaped_string_ref",
		"base_lemma",
		"PaperLib.Algebra.Lie.base_lemma",
		"exact",
		"rfl",
	} {
		if slices.Contains(decls[0].BodyRefs, forbidden) {
			t.Fatalf("base_lemma BodyRefs unexpectedly contains %q: %v", forbidden, decls[0].BodyRefs)
		}
	}

	// mid_lemma should reference base_lemma (both qualified and short) and MUST NOT leak from private/instance/example.
	if !slices.Contains(decls[1].BodyRefs, "PaperLib.Algebra.Lie.base_lemma") || !slices.Contains(decls[1].BodyRefs, "base_lemma") {
		t.Fatalf("mid_lemma BodyRefs missing base_lemma: %v", decls[1].BodyRefs)
	}
	for _, leaked := range []string{"leaked_from_private", "leaked_from_instance", "leaked_from_example", "mid_lemma"} {
		if slices.Contains(decls[1].BodyRefs, leaked) {
			t.Fatalf("mid_lemma BodyRefs leaked %q across boundary: %v", leaked, decls[1].BodyRefs)
		}
	}

	// final_thm should reference mid_lemma and stop at `end`.
	if !slices.Contains(decls[2].BodyRefs, "mid_lemma") {
		t.Fatalf("final_thm BodyRefs missing mid_lemma: %v", decls[2].BodyRefs)
	}
	if slices.Contains(decls[2].BodyRefs, "leaked_after_end") {
		t.Fatalf("final_thm BodyRefs leaked across end boundary: %v", decls[2].BodyRefs)
	}

	// BodyRefs must be omitted from JSON serialization (json:"-").
	encoded, err := json.Marshal(decls[1])
	if err != nil {
		t.Fatalf("json.Marshal(decl): %v", err)
	}
	if strings.Contains(string(encoded), "BodyRefs") || strings.Contains(string(encoded), "body_refs") || strings.Contains(string(encoded), "base_lemma") {
		t.Fatalf("BodyRefs leaked into JSON: %s", string(encoded))
	}
}

func TestParseFileSelect_PreservesDeclLineBoundaries(t *testing.T) {
	src := `module
namespace PaperLib.SelectTest

lemma first_kept (n : Nat) : n = n := by
  have h := alpha_ref n
  exact h

lemma middle_dropped (n : Nat) : n = n := by
  have h := leaked_from_dropped n
  exact h

theorem last_kept (n : Nat) : n = n := by
  have h := first_kept n
  exact h

end PaperLib.SelectTest
`
	tmp := t.TempDir()
	absPath := filepath.Join(tmp, "SelectTest.lean")
	if err := os.WriteFile(absPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}

	var seenBeforeSelect int
	kept, err := ParseFileSelect(absPath, "PaperLib/SelectTest.lean", nil, nil, func(decls []Decl) []Decl {
		seenBeforeSelect = len(decls)
		// BodyRefs must not be populated yet before selectFn runs.
		for _, d := range decls {
			if len(d.BodyRefs) != 0 {
				t.Errorf("expected BodyRefs to be empty before selectFn for %s, got %v", d.Short, d.BodyRefs)
			}
		}
		// Keep only first_kept and last_kept, discarding middle_dropped.
		var out []Decl
		for _, d := range decls {
			if d.Short == "first_kept" || d.Short == "last_kept" {
				out = append(out, d)
			}
		}
		return out
	})
	if err != nil {
		t.Fatalf("ParseFileSelect: %v", err)
	}
	if seenBeforeSelect != 3 {
		t.Fatalf("expected 3 decls passed to selectFn, got %d", seenBeforeSelect)
	}
	if len(kept) != 2 {
		t.Fatalf("expected 2 kept decls, got %d: %+v", len(kept), kept)
	}

	// first_kept must extract alpha_ref and MUST NOT leak leaked_from_dropped from middle_dropped.
	if !slices.Contains(kept[0].BodyRefs, "alpha_ref") {
		t.Fatalf("first_kept missing alpha_ref: %v", kept[0].BodyRefs)
	}
	if slices.Contains(kept[0].BodyRefs, "leaked_from_dropped") {
		t.Fatalf("first_kept leaked ref from discarded middle_dropped: %v", kept[0].BodyRefs)
	}

	// last_kept must extract first_kept.
	if !slices.Contains(kept[1].BodyRefs, "first_kept") {
		t.Fatalf("last_kept missing first_kept: %v", kept[1].BodyRefs)
	}
}

func TestParseEraPaperDir_DefaultAndHumanAuthors(t *testing.T) {
	// 1. Era paper without human authors defaults to "Google DeepMind".
	emptyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(emptyDir, "README.md"), []byte("# DeepMind Era Paper\n\nA formalization overview.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d1, m1 := ParseEraPaperDir(emptyDir, "arxiv/2601.00001", "google-deepmind/formal-conjectures", "main", "", "2601.00001")
	if d1 == nil || m1 == nil {
		t.Fatalf("expected non-nil decl and meta for empty-author era paper")
	}
	if m1.AuthorsJoined != "Google DeepMind" || len(d1.Refs) != 1 || d1.Refs[0].Authors != "Google DeepMind" {
		t.Fatalf("expected Google DeepMind fallback author, got meta=%q refs=%+v", m1.AuthorsJoined, d1.Refs)
	}

	// 2. Era paper with real human authors preserves them.
	humanDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(humanDir, "README.md"), []byte("# Human Authored Paper\n\nOverview text.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	yamlContent := `sources:
  - title: "Human Authored Paper"
    authors:
      - "Paata Ivanisvili"
      - "S. Lester"
    year: 2025
`
	if err := os.WriteFile(filepath.Join(humanDir, "formalization.yaml"), []byte(yamlContent), 0o644); err != nil {
		t.Fatal(err)
	}
	d2, m2 := ParseEraPaperDir(humanDir, "arxiv/2501.00002", "google-deepmind/formal-conjectures", "main", "Google DeepMind", "2501.00002")
	if d2 == nil || m2 == nil {
		t.Fatalf("expected non-nil decl and meta for human-authored era paper")
	}
	wantAuthors := "Paata Ivanisvili, S. Lester"
	if m2.AuthorsJoined != wantAuthors || len(d2.Refs) != 1 || d2.Refs[0].Authors != wantAuthors {
		t.Fatalf("expected human authors %q preserved, got meta=%q refs=%+v", wantAuthors, m2.AuthorsJoined, d2.Refs)
	}
}

func TestParseSourceAndFileSelectWithCount(t *testing.T) {
	src := `module
namespace PaperLib.CountTest

lemma first_kept (n : Nat) : n = n := by
  have h := alpha_ref n
  exact h

lemma second_dropped (n : Nat) : n = n := by
  have h := leaked_from_second n
  exact h

lemma third_dropped (n : Nat) : n = n := by
  have h := leaked_from_third n
  exact h

theorem fourth_kept (n : Nat) : n = n := by
  have h := first_kept n
  exact h

end PaperLib.CountTest
`
	// 1. selectFn == nil returns all decls and total == len(all).
	allDecls, totalAll := ParseSourceSelectWithCount(src, "PaperLib/CountTest.lean", nil, nil, nil)
	if totalAll != 4 || len(allDecls) != 4 {
		t.Fatalf("expected (4, 4) with nil selectFn, got len=%d total=%d", len(allDecls), totalAll)
	}

	// 2. selectFn filtering 4 -> 2 returns total == 4 and preserves BodyRefs boundaries.
	selectTwo := func(decls []Decl) []Decl {
		var out []Decl
		for _, d := range decls {
			if d.Short == "first_kept" || d.Short == "fourth_kept" {
				out = append(out, d)
			}
		}
		return out
	}
	kept, total := ParseSourceSelectWithCount(src, "PaperLib/CountTest.lean", nil, nil, selectTwo)
	if total != 4 || len(kept) != 2 {
		t.Fatalf("expected (2, 4), got len=%d total=%d", len(kept), total)
	}
	if !slices.Contains(kept[0].BodyRefs, "alpha_ref") || slices.Contains(kept[0].BodyRefs, "leaked_from_second") {
		t.Fatalf("first_kept BodyRefs unexpected: %v", kept[0].BodyRefs)
	}
	if !slices.Contains(kept[1].BodyRefs, "first_kept") || slices.Contains(kept[1].BodyRefs, "leaked_from_third") {
		t.Fatalf("fourth_kept BodyRefs unexpected: %v", kept[1].BodyRefs)
	}

	// 3. ParseFileSelectWithCount matches ParseSourceSelectWithCount.
	tmp := t.TempDir()
	absPath := filepath.Join(tmp, "CountTest.lean")
	if err := os.WriteFile(absPath, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	fileKept, fileTotal, err := ParseFileSelectWithCount(absPath, "PaperLib/CountTest.lean", nil, nil, selectTwo)
	if err != nil {
		t.Fatalf("ParseFileSelectWithCount: %v", err)
	}
	if fileTotal != 4 || len(fileKept) != 2 {
		t.Fatalf("ParseFileSelectWithCount expected (2, 4), got len=%d total=%d", len(fileKept), fileTotal)
	}
	compatKept, err := ParseFileSelect(absPath, "PaperLib/CountTest.lean", nil, nil, selectTwo)
	if err != nil {
		t.Fatalf("ParseFileSelect: %v", err)
	}
	if len(compatKept) != len(fileKept) || compatKept[0].Short != fileKept[0].Short || compatKept[1].Short != fileKept[1].Short {
		t.Fatalf("ParseFileSelect mismatch vs ParseFileSelectWithCount: %+v vs %+v", compatKept, fileKept)
	}

	// 4. Missing file returns error and total == 0.
	if _, missingTotal, err := ParseFileSelectWithCount(filepath.Join(tmp, "missing.lean"), "PaperLib/Missing.lean", nil, nil, nil); err == nil || missingTotal != 0 {
		t.Fatalf("expected error and total=0 for missing file, got total=%d err=%v", missingTotal, err)
	}
}
