package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/snissn/frontier-math/tools/internal/searchdb"
)

type testFixture struct {
	dbDir    string
	packPath string
	manifest *searchdb.Manifest
}

func setupTestIndex(t *testing.T) testFixture {
	t.Helper()

	gdmRepo := filepath.Join(t.TempDir(), "gdm-paperlib")
	anthRepo := filepath.Join(t.TempDir(), "anth-era")

	mustWrite := func(root, rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(gdmRepo, "scripts/canonical_l2_taxonomy.json", `{
  "schema_version": 1,
  "areas": {"Algebra": {}, "Topology": {}}
}`)

	mustWrite(gdmRepo, "PaperLib/Algebra/Lie/Bialgebra.lean", `module
namespace PaperLib.Algebra.Lie

/-- A Lie bialgebra structure over a commutative ring. -/
structure LieBialgebra (R L : Type*) where
  cobracket : L → L

/-- Drinfeld's coboundary criterion for semisimple Lie algebras. -/
theorem isCoboundary_of_isKilling (R L : Type*) : True := by
  trivial

/-- Kac-Roan-Wakimoto minimal quantum Hamiltonian reduction. -/
megatheorem kac_roan_wakimoto_minimal_qhr (x : Nat) : x = x

end PaperLib.Algebra.Lie
`)

	mustWrite(gdmRepo, "PaperLib/Topology/MetricSpace/Complete.lean", `module
namespace PaperLib.Topology.MetricSpace

/-- A complete metric space carrier. -/
class CompleteSpace (X : Type*) where
  complete : True

/-- Banach fixed point theorem. -/
lemma banach_fixed_point (X : Type*) : True := trivial

end PaperLib.Topology.MetricSpace
`)

	mustWrite(gdmRepo, "annotations/PaperLib/Algebra/Lie/Bialgebra.jsonl",
		`{"relation":"exactMatch","object":[{"location":{"module":"PaperLib.Algebra.Lie.Bialgebra"}}],"subject":[{"uri":"https://doi.org/10.1007/drinfeld","citation":{"title":"Quantum Groups and Lie Bialgebras","author":[{"family":"Drinfeld","given":"Vladimir"},{"family":"Kontsevich","given":"Maxim"}],"issued":{"date-parts":[[1987]]},"DOI":"10.1007/drinfeld"}}]}
`)

	mustWrite(anthRepo, "arxiv/2501.00001/formalization.yaml", `sources:
  - title: "Spectral Gaps and Corrections"
    authors:
      - "Ikuya Kaneko"
      - "Peter Sarnak"
    year: 2025
    arxiv: "2501.00001"
`)

	mustWrite(anthRepo, "arxiv/2501.00001/README.md", `# Spectral Gaps and Corrections

## Formalization Notes
Minor correction: hypothesis x > 0 was strengthened to x >= 1 in the amended Lean statement.
`)

	mustWrite(anthRepo, "arxiv/2501.00001/Main.lean", `namespace SpectralGap

/-- Main spectral gap bound theorem. -/
theorem spectral_gap_bound (n : Nat) : n = n := rfl

end SpectralGap
`)

	dbDir := filepath.Join(t.TempDir(), "workdb")
	outDir := filepath.Join(t.TempDir(), "packout")

	manifest, err := searchdb.BuildIndex(searchdb.BuildOptions{
		WorkDir:   dbDir,
		CommitSHA: "abcdef1234567890",
		Workers:   2,
		Sources: []searchdb.SourceSpec{
			{
				ID:     "gdm-paperlib",
				Lab:    "Google DeepMind",
				Repo:   "google-deepmind/formal-papers",
				Branch: "main",
				Mode:   "deepmind-paperlib",
				Dir:    gdmRepo,
			},
			{
				ID:     "anth-era",
				Lab:    "Anthropic",
				Repo:   "anthropic/formal-math-demo",
				Branch: "main",
				Mode:   "deepmind-era-papers",
				Dir:    anthRepo,
			},
		},
	})
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}

	packed, err := searchdb.PackDir(dbDir, outDir, manifest, searchdb.DefaultMaxPackMB)
	if err != nil {
		t.Fatalf("PackDir: %v", err)
	}

	return testFixture{
		dbDir:    dbDir,
		packPath: filepath.Join(outDir, packed.PackFile),
		manifest: packed,
	}
}

func TestOpenEngine_Errors(t *testing.T) {
	fx := setupTestIndex(t)

	// Neither --db nor --pack.
	if _, _, err := openEngine("", ""); err == nil {
		t.Fatal("expected error when neither --db nor --pack is given")
	}

	// Both --db and --pack.
	if _, _, err := openEngine(fx.dbDir, fx.packPath); err == nil {
		t.Fatal("expected error when both --db and --pack are given")
	}

	// Nonexistent --db directory.
	if _, _, err := openEngine(filepath.Join(t.TempDir(), "does-not-exist"), ""); err == nil {
		t.Fatal("expected error when --db does not exist")
	}

	// Regular file passed to --db.
	regularFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(regularFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openEngine(regularFile, ""); err == nil {
		t.Fatal("expected error when --db is a regular file")
	}

	// Nonexistent --pack archive.
	if _, _, err := openEngine("", filepath.Join(t.TempDir(), "missing.tar.gz")); err == nil {
		t.Fatal("expected error when --pack does not exist")
	}
}

func TestCLI_Query_DBAndPackParity(t *testing.T) {
	fx := setupTestIndex(t)

	var outDB, errDB bytes.Buffer
	if err := run([]string{"query", "--db", fx.dbDir, "--q", "bialgebra"}, &outDB, &errDB); err != nil {
		t.Fatalf("query --db failed: %v (stderr=%s)", err, errDB.String())
	}
	var resDB searchdb.SearchResult
	if err := json.Unmarshal(outDB.Bytes(), &resDB); err != nil {
		t.Fatalf("unmarshal --db output: %v\nraw:\n%s", err, outDB.String())
	}
	if resDB.Total == 0 || len(resDB.Hits) == 0 {
		t.Fatalf("expected bialgebra hits via --db, got %+v", resDB)
	}

	var outPack, errPack bytes.Buffer
	if err := run([]string{"query", "--pack", fx.packPath, "--q", "bialgebra"}, &outPack, &errPack); err != nil {
		t.Fatalf("query --pack failed: %v (stderr=%s)", err, errPack.String())
	}
	var resPack searchdb.SearchResult
	if err := json.Unmarshal(outPack.Bytes(), &resPack); err != nil {
		t.Fatalf("unmarshal --pack output: %v\nraw:\n%s", err, outPack.String())
	}
	if resPack.Total != resDB.Total || len(resPack.Hits) != len(resDB.Hits) {
		t.Fatalf("db vs pack mismatch: db=(total=%d, hits=%d) pack=(total=%d, hits=%d)",
			resDB.Total, len(resDB.Hits), resPack.Total, len(resPack.Hits))
	}
	if resPack.Hits[0].ID != resDB.Hits[0].ID || resPack.Hits[0].Short != "LieBialgebra" {
		t.Fatalf("unexpected top hit: db=%+v pack=%+v", resDB.Hits[0], resPack.Hits[0])
	}
}

func TestCLI_Query_FiltersAndValidation(t *testing.T) {
	fx := setupTestIndex(t)

	// --subarea without --area must fail with a clear error.
	var out, errBuf bytes.Buffer
	err := run([]string{"query", "--db", fx.dbDir, "--subarea", "Lie"}, &out, &errBuf)
	if err == nil || !strings.Contains(err.Error(), "--subarea requires --area") {
		t.Fatalf("expected '--subarea requires --area' error, got %v", err)
	}

	// Mutually exclusive --db and --pack must fail.
	err = run([]string{"query", "--db", fx.dbDir, "--pack", fx.packPath}, &out, &errBuf)
	if err == nil {
		t.Fatal("expected error when both --db and --pack are passed to query")
	}

	// Neither --db nor --pack must fail.
	err = run([]string{"query", "--q", "bialgebra"}, &out, &errBuf)
	if err == nil {
		t.Fatal("expected error when neither --db nor --pack is passed to query")
	}

	// --area + --subarea filter.
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"query", "--db", fx.dbDir, "--area", "Algebra", "--subarea", "Lie"}, &out, &errBuf); err != nil {
		t.Fatalf("query --area Algebra --subarea Lie failed: %v", err)
	}
	var subRes searchdb.SearchResult
	if err := json.Unmarshal(out.Bytes(), &subRes); err != nil {
		t.Fatalf("unmarshal subarea result: %v", err)
	}
	if subRes.Total != 3 {
		t.Fatalf("expected 3 hits in Algebra/Lie, got %d (%+v)", subRes.Total, subRes.Hits)
	}
	for _, h := range subRes.Hits {
		if h.Area != "Algebra" || h.Subarea != "Lie" {
			t.Fatalf("hit outside Algebra/Lie: %+v", h)
		}
	}

	// --lab filter.
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"query", "--db", fx.dbDir, "--lab", "Anthropic"}, &out, &errBuf); err != nil {
		t.Fatalf("query --lab Anthropic failed: %v", err)
	}
	var labRes searchdb.SearchResult
	if err := json.Unmarshal(out.Bytes(), &labRes); err != nil {
		t.Fatalf("unmarshal lab result: %v", err)
	}
	if labRes.Total == 0 {
		t.Fatalf("expected Anthropic hits, got 0")
	}
	for _, h := range labRes.Hits {
		if h.Lab != "Anthropic" {
			t.Fatalf("expected lab=Anthropic, got %+v", h)
		}
	}

	// --repo filter.
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"query", "--db", fx.dbDir, "--repo", "google-deepmind/formal-papers"}, &out, &errBuf); err != nil {
		t.Fatalf("query --repo failed: %v", err)
	}
	var repoRes searchdb.SearchResult
	if err := json.Unmarshal(out.Bytes(), &repoRes); err != nil {
		t.Fatalf("unmarshal repo result: %v", err)
	}
	if repoRes.Total != 5 {
		t.Fatalf("expected 5 hits in google-deepmind/formal-papers, got %d", repoRes.Total)
	}
	for _, h := range repoRes.Hits {
		if h.Repo != "google-deepmind/formal-papers" {
			t.Fatalf("expected repo=google-deepmind/formal-papers, got %+v", h)
		}
	}

	// --corrections filter.
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"query", "--db", fx.dbDir, "--corrections"}, &out, &errBuf); err != nil {
		t.Fatalf("query --corrections failed: %v", err)
	}
	var corrRes searchdb.SearchResult
	if err := json.Unmarshal(out.Bytes(), &corrRes); err != nil {
		t.Fatalf("unmarshal corrections result: %v", err)
	}
	if corrRes.Total == 0 {
		t.Fatalf("expected correction hits, got 0")
	}
	for _, h := range corrRes.Hits {
		if !h.HasCorrection {
			t.Fatalf("expected HasCorrection=true, got %+v", h)
		}
	}

	// --semantic flag accepted cleanly.
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"query", "--db", fx.dbDir, "--q", "spectral", "--semantic", "--limit", "5"}, &out, &errBuf); err != nil {
		t.Fatalf("query --semantic failed: %v", err)
	}
	var semRes searchdb.SearchResult
	if err := json.Unmarshal(out.Bytes(), &semRes); err != nil {
		t.Fatalf("unmarshal semantic result: %v", err)
	}
	if semRes.Total == 0 {
		t.Fatalf("expected spectral hits with --semantic, got 0")
	}

	// --mega, --carriers, --kind, --sort, --limit, --offset.
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"query", "--db", fx.dbDir, "--mega"}, &out, &errBuf); err != nil {
		t.Fatalf("query --mega failed: %v", err)
	}
	var megaRes searchdb.SearchResult
	if err := json.Unmarshal(out.Bytes(), &megaRes); err != nil {
		t.Fatalf("unmarshal mega result: %v", err)
	}
	if megaRes.Total != 1 || megaRes.Hits[0].Short != "kac_roan_wakimoto_minimal_qhr" {
		t.Fatalf("unexpected --mega result: %+v", megaRes)
	}
}

func TestCLI_DetailSubcommands(t *testing.T) {
	fx := setupTestIndex(t)

	// 1. stats (--db and --pack).
	var out, errBuf bytes.Buffer
	if err := run([]string{"stats", "--db", fx.dbDir}, &out, &errBuf); err != nil {
		t.Fatalf("stats --db failed: %v", err)
	}
	var statsDB searchdb.StatsResult
	if err := json.Unmarshal(out.Bytes(), &statsDB); err != nil {
		t.Fatalf("unmarshal stats: %v", err)
	}
	if statsDB.Manifest.TotalDecls != fx.manifest.TotalDecls || statsDB.Manifest.TotalDecls < 6 {
		t.Fatalf("unexpected stats TotalDecls=%d want=%d", statsDB.Manifest.TotalDecls, fx.manifest.TotalDecls)
	}

	out.Reset()
	errBuf.Reset()
	if err := run([]string{"stats", "--pack", fx.packPath}, &out, &errBuf); err != nil {
		t.Fatalf("stats --pack failed: %v", err)
	}
	var statsPack searchdb.StatsResult
	if err := json.Unmarshal(out.Bytes(), &statsPack); err != nil {
		t.Fatalf("unmarshal stats --pack: %v", err)
	}
	if statsPack.Manifest.TotalDecls != statsDB.Manifest.TotalDecls {
		t.Fatalf("stats mismatch: db=%d pack=%d", statsDB.Manifest.TotalDecls, statsPack.Manifest.TotalDecls)
	}

	// 2. module (existing + missing non-zero error).
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"module", "--db", fx.dbDir, "--name", "PaperLib.Algebra.Lie.Bialgebra"}, &out, &errBuf); err != nil {
		t.Fatalf("module failed: %v", err)
	}
	var modRes searchdb.ModuleResult
	if err := json.Unmarshal(out.Bytes(), &modRes); err != nil {
		t.Fatalf("unmarshal module: %v", err)
	}
	if len(modRes.Decls) != 3 {
		t.Fatalf("expected 3 decls in Bialgebra module, got %d", len(modRes.Decls))
	}

	out.Reset()
	errBuf.Reset()
	err := run([]string{"module", "--db", fx.dbDir, "--name", "No.Such.Module"}, &out, &errBuf)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected non-zero 'not found' error for missing module, got %v", err)
	}

	// 3. decl (valid ID + invalid IDs).
	validID := modRes.Decls[0].ID
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"decl", "--db", fx.dbDir, "--id", strconv.FormatUint(uint64(validID), 10)}, &out, &errBuf); err != nil {
		t.Fatalf("decl --id %d failed: %v", validID, err)
	}
	var declRes searchdb.DeclDetailResult
	if err := json.Unmarshal(out.Bytes(), &declRes); err != nil {
		t.Fatalf("unmarshal decl: %v", err)
	}
	if declRes.Decl.ID != validID || len(declRes.ModuleDecls) != 3 {
		t.Fatalf("unexpected decl detail: %+v", declRes)
	}

	for _, badID := range []string{"", "0", "-1", "4294967296", "999999999999999999999", "notanint"} {
		args := []string{"decl", "--db", fx.dbDir}
		if badID != "" {
			args = append(args, "--id", badID)
		}
		if err := run(args, &out, &errBuf); err == nil {
			t.Fatalf("expected error for decl --id %q, got nil", badID)
		}
	}

	// 4. paper (valid ID from decl's refs + invalid/empty ID).
	if len(declRes.Decl.Refs) == 0 || declRes.Decl.Refs[0].PaperID == "" {
		t.Fatalf("expected PaperID on decl ref, got %+v", declRes.Decl.Refs)
	}
	paperID := declRes.Decl.Refs[0].PaperID
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"paper", "--db", fx.dbDir, "--id", paperID, "--limit", "10"}, &out, &errBuf); err != nil {
		t.Fatalf("paper --id %s failed: %v", paperID, err)
	}
	var paperRes searchdb.PaperDetailResult
	if err := json.Unmarshal(out.Bytes(), &paperRes); err != nil {
		t.Fatalf("unmarshal paper: %v", err)
	}
	if paperRes.Paper.ID != paperID || len(paperRes.Decls) == 0 {
		t.Fatalf("unexpected paper detail: %+v", paperRes)
	}

	if err := run([]string{"paper", "--db", fx.dbDir}, &out, &errBuf); err == nil {
		t.Fatal("expected error for paper without --id")
	}
	if err := run([]string{"paper", "--db", fx.dbDir, "--id", "p_0000000000"}, &out, &errBuf); err == nil {
		t.Fatal("expected error for unknown paper --id")
	}

	// 5. authors directory.
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"authors", "--db", fx.dbDir, "--q", "kaneko", "--limit", "10", "--offset", "0"}, &out, &errBuf); err != nil {
		t.Fatalf("authors failed: %v", err)
	}
	var authorsRes searchdb.AuthorsDirectoryResult
	if err := json.Unmarshal(out.Bytes(), &authorsRes); err != nil {
		t.Fatalf("unmarshal authors: %v", err)
	}
	if authorsRes.Total != 1 || len(authorsRes.Authors) != 1 || authorsRes.Authors[0].Norm != "ikuya kaneko" {
		t.Fatalf("unexpected authors result: %+v", authorsRes)
	}

	// 6. author detail (--norm).
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"author", "--db", fx.dbDir, "--norm", "ikuya kaneko"}, &out, &errBuf); err != nil {
		t.Fatalf("author --norm failed: %v", err)
	}
	var authorRes searchdb.AuthorDetailResult
	if err := json.Unmarshal(out.Bytes(), &authorRes); err != nil {
		t.Fatalf("unmarshal author: %v", err)
	}
	if authorRes.Author.Norm != "ikuya kaneko" || len(authorRes.Author.Coauthors) != 1 || authorRes.Author.Coauthors[0].Norm != "peter sarnak" {
		t.Fatalf("unexpected author detail: %+v", authorRes)
	}

	if err := run([]string{"author", "--db", fx.dbDir}, &out, &errBuf); err == nil {
		t.Fatal("expected error for author without --norm")
	}
	if err := run([]string{"author", "--db", fx.dbDir, "--norm", "nobody here"}, &out, &errBuf); err == nil {
		t.Fatal("expected error for unknown author --norm")
	}
}

func TestSkillMD_StaticContract(t *testing.T) {
	skillPath := filepath.Join("..", "..", "web", "SKILL.md")
	raw, err := os.ReadFile(skillPath)
	if err != nil {
		t.Fatalf("read %s: %v", skillPath, err)
	}
	content := string(raw)

	// 1. YAML frontmatter contract.
	if !strings.HasPrefix(content, "---\n") {
		t.Fatalf("SKILL.md must begin with YAML frontmatter")
	}
	if !strings.Contains(content, "\nname: frontier-math-treedb\n") {
		t.Fatalf("SKILL.md frontmatter missing 'name: frontier-math-treedb'")
	}
	if !strings.Contains(content, "\ndescription: ") {
		t.Fatalf("SKILL.md frontmatter missing 'description:'")
	}

	// 2. Manifest stats markers present and ordered.
	startIdx := strings.Index(content, "<!-- MANIFEST_STATS:START -->")
	endIdx := strings.Index(content, "<!-- MANIFEST_STATS:END -->")
	if startIdx < 0 || endIdx < 0 || endIdx <= startIdx {
		t.Fatalf("SKILL.md missing valid MANIFEST_STATS markers (start=%d end=%d)", startIdx, endIdx)
	}

	// 3. Broken mcp-remote against static manifest.json must be removed.
	if strings.Contains(content, "mcp-remote") {
		t.Fatalf("SKILL.md must not contain broken mcp-remote configuration")
	}

	// 4. Must not reference @latest (tools/v* tags are not cut per release).
	if strings.Contains(content, "tools/treedb-index@latest") {
		t.Fatalf("SKILL.md must use @main (or local build), not @latest")
	}

	// 5. Static CLI contract: every treedb-index command in fenced code blocks
	// must reference only supported subcommands and flags.
	allowedFlags := map[string]map[string]bool{
		"query": {
			"--db": true, "--pack": true, "--q": true, "--lab": true, "--repo": true,
			"--area": true, "--subarea": true, "--kind": true, "--mega": true,
			"--carriers": true, "--corrections": true, "--semantic": true,
			"--sort": true, "--limit": true, "--offset": true,
		},
		"decl":    {"--db": true, "--pack": true, "--id": true},
		"module":  {"--db": true, "--pack": true, "--name": true},
		"paper":   {"--db": true, "--pack": true, "--id": true, "--limit": true},
		"authors": {"--db": true, "--pack": true, "--q": true, "--limit": true, "--offset": true},
		"author":  {"--db": true, "--pack": true, "--norm": true},
		"stats":   {"--db": true, "--pack": true},
		"verify":  {"--pack": true, "--max-pack-mb": true},
		"build": {
			"--repo": true, "--sources-json": true, "--out": true, "--work-dir": true,
			"--commit": true, "--max-pack-mb": true, "--max-decls-per-file": true,
			"--semantic-docs-out": true, "--no-pack": true,
		},
		"embed-import": {
			"--work-dir": true, "--vocab-bin": true, "--docs-bin": true,
			"--model": true, "--out": true, "--max-pack-mb": true,
		},
	}

	codeBlockRe := regexp.MustCompile("(?s)```(?:sh|bash|shell)?\\n(.*?)\\n```")
	flagRe := regexp.MustCompile(`--[a-z][a-z0-9-]*`)
	cmdStartRe := regexp.MustCompile(`(?:^|\s)(?:go\s+run\s+\S+/treedb-index\S*|treedb-index)\s+([a-z][a-z0-9-]*)`)

	blocks := codeBlockRe.FindAllStringSubmatch(content, -1)
	checkedCmds := 0
	for _, blk := range blocks {
		// Join backslash-continued lines into logical commands.
		joined := strings.ReplaceAll(blk[1], "\\\n", " ")
		for _, rawLine := range strings.Split(joined, "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			m := cmdStartRe.FindStringSubmatchIndex(line)
			if m == nil {
				continue
			}
			subcmd := line[m[2]:m[3]]
			validFlags, ok := allowedFlags[subcmd]
			if !ok {
				t.Fatalf("SKILL.md invokes unsupported treedb-index subcommand %q in line: %s", subcmd, line)
			}
			rest := line[m[3]:]
			for _, fl := range flagRe.FindAllString(rest, -1) {
				if !validFlags[fl] {
					t.Fatalf("SKILL.md invokes unsupported flag %q for subcommand %q in line: %s", fl, subcmd, line)
				}
			}
			checkedCmds++
		}
	}
	if checkedCmds < 5 {
		t.Fatalf("expected SKILL.md to document at least 5 treedb-index CLI commands, found %d", checkedCmds)
	}
}
