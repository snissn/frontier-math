//go:build !(js && wasm)

package remotestore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/snissn/frontier-math/tools/internal/searchdb"
)

type packedFixture struct {
	workDir  string
	outDir   string
	manifest *searchdb.Manifest
}

func buildPackedFixture(t *testing.T) packedFixture {
	t.Helper()

	repoDir := filepath.Join(t.TempDir(), "formal-papers")
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(repoDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("scripts/canonical_l2_taxonomy.json", `{
  "schema_version": 1,
  "areas": {"Algebra": {}, "Topology": {}}
}`)

	mustWrite("PaperLib/Algebra/Lie/Bialgebra.lean", `module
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

	mustWrite("PaperLib/Topology/MetricSpace/Complete.lean", `module
namespace PaperLib.Topology.MetricSpace

/-- A complete metric space carrier. -/
class CompleteSpace (X : Type*) where
  complete : True

/-- Banach fixed point theorem. -/
lemma banach_fixed_point (X : Type*) : True := trivial

end PaperLib.Topology.MetricSpace
`)

	mustWrite("annotations/PaperLib/Algebra/Lie/Bialgebra.jsonl",
		`{"relation":"exactMatch","object":[{"location":{"module":"PaperLib.Algebra.Lie.Bialgebra"}}],"subject":[{"uri":"https://doi.org/10.1007/drinfeld","citation":{"title":"Quantum Groups and Lie Bialgebras","author":[{"family":"Drinfeld","given":"Vladimir"},{"family":"Kontsevich","given":"Maxim"}],"issued":{"date-parts":[[1987]]},"DOI":"10.1007/drinfeld"}}]}
`)

	workDir := filepath.Join(t.TempDir(), "workdb")
	outDir := filepath.Join(t.TempDir(), "releaseout")

	m, err := searchdb.BuildIndex(searchdb.BuildOptions{
		RepoDir:   repoDir,
		WorkDir:   workDir,
		CommitSHA: "abcdef1234567890",
		Workers:   2,
	})
	if err != nil {
		t.Fatalf("BuildIndex: %v", err)
	}
	packed, err := searchdb.PackDir(workDir, outDir, m, searchdb.DefaultMaxPackMB)
	if err != nil {
		t.Fatalf("PackDir: %v", err)
	}
	if len(packed.RemoteSegments) == 0 {
		t.Fatal("expected PackDir to produce at least one remote segment")
	}

	return packedFixture{
		workDir:  workDir,
		outDir:   outDir,
		manifest: packed,
	}
}

func TestResolveAssetURL_SubpathAndVersionParity(t *testing.T) {
	tests := []struct {
		name        string
		manifestURL string
		rawRef      string
		sha         string
		want        string
	}{
		{
			name:        "custom domain meta_file appends ?v=",
			manifestURL: "https://math.treedb.dev/release/manifest.json",
			rawRef:      "formal-papers-meta.tar.gz",
			sha:         "0123456789abcdef999999",
			want:        "https://math.treedb.dev/release/formal-papers-meta.tar.gz?v=0123456789ab",
		},
		{
			name:        "custom domain redundant ./release/ stripped",
			manifestURL: "https://math.treedb.dev/release/manifest.json",
			rawRef:      "./release/segments/value_vlog/value-000001.log",
			sha:         "fedcba9876543210",
			want:        "https://math.treedb.dev/release/segments/value_vlog/value-000001.log?v=fedcba987654",
		},
		{
			name:        "subpath github pages redundant ./release/ stripped",
			manifestURL: "https://snissn.github.io/frontier-math/release/manifest.json",
			rawRef:      "./release/segments/leaf_vlog/leaf-000001.log",
			sha:         "1122334455667788",
			want:        "https://snissn.github.io/frontier-math/release/segments/leaf_vlog/leaf-000001.log?v=112233445566",
		},
		{
			name:        "non-release manifest dir preserves release/ prefix",
			manifestURL: "https://example.com/subpath/manifest.json",
			rawRef:      "./release/segments/value_vlog/value-000001.log",
			sha:         "aabbccddeeff0011",
			want:        "https://example.com/subpath/release/segments/value_vlog/value-000001.log?v=aabbccddeeff",
		},
		{
			name:        "absolute URL preserved and appends ?v=",
			manifestURL: "https://math.treedb.dev/release/manifest.json",
			rawRef:      "https://cdn.example.com/segments/a.log",
			sha:         "9988776655443322",
			want:        "https://cdn.example.com/segments/a.log?v=998877665544",
		},
		{
			name:        "existing v param preserved without overwrite",
			manifestURL: "https://math.treedb.dev/release/manifest.json",
			rawRef:      "https://cdn.example.com/segments/a.log?v=custom123",
			sha:         "9988776655443322",
			want:        "https://cdn.example.com/segments/a.log?v=custom123",
		},
		{
			name:        "empty sha omits v param",
			manifestURL: "https://math.treedb.dev/release/manifest.json",
			rawRef:      "formal-papers-meta.tar.gz",
			sha:         "",
			want:        "https://math.treedb.dev/release/formal-papers-meta.tar.gz",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			mu, err := url.Parse(tc.manifestURL)
			if err != nil {
				t.Fatal(err)
			}
			got, err := resolveAssetURL(manifestDirURL(mu), tc.rawRef, tc.sha)
			if err != nil {
				t.Fatalf("resolveAssetURL(%q, %q): %v", tc.manifestURL, tc.rawRef, err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOpenEngine_SubpathRangeStreamingAndCaching(t *testing.T) {
	fx := buildPackedFixture(t)

	var (
		mu             sync.Mutex
		manifestHits   int
		metaHits       int
		segHits        int
		metaVParams    []string
		segVParams     []string
		segRanges      []string
		segAcceptEncs  []string
		unexpectedURLs []string
	)

	const mountPrefix = "/subpath/release/"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, mountPrefix) {
			mu.Lock()
			unexpectedURLs = append(unexpectedURLs, r.URL.String())
			mu.Unlock()
			http.NotFound(w, r)
			return
		}
		rel := strings.TrimPrefix(r.URL.Path, mountPrefix)
		mu.Lock()
		switch {
		case rel == "manifest.json":
			manifestHits++
		case rel == fx.manifest.MetaFile:
			metaHits++
			metaVParams = append(metaVParams, r.URL.Query().Get("v"))
		case strings.HasPrefix(rel, "segments/"):
			segHits++
			segVParams = append(segVParams, r.URL.Query().Get("v"))
			segRanges = append(segRanges, r.Header.Get("Range"))
			segAcceptEncs = append(segAcceptEncs, r.Header.Get("Accept-Encoding"))
		default:
			unexpectedURLs = append(unexpectedURLs, r.URL.String())
		}
		mu.Unlock()

		fullPath := filepath.Join(fx.outDir, filepath.FromSlash(rel))
		http.ServeFile(w, r, fullPath)
	}))
	defer srv.Close()

	cacheDir := filepath.Join(t.TempDir(), "cache")
	manifestURL := srv.URL + mountPrefix + "manifest.json"

	// Open local baseline engine for exact result parity checks.
	localEng, err := searchdb.OpenEngine(fx.workDir)
	if err != nil {
		t.Fatalf("OpenEngine(local): %v", err)
	}
	defer func() { _ = localEng.Close() }()

	// First OpenEngine: downloads manifest, meta pack, and lazy Range blocks.
	eng1, err := OpenEngine(context.Background(), OpenOptions{
		ManifestURL: manifestURL,
		CacheDir:    cacheDir,
		HTTPClient:  srv.Client(),
	})
	if err != nil {
		t.Fatalf("OpenEngine(1): %v", err)
	}

	if !reflect.DeepEqual(eng1.Stats(), localEng.Stats()) {
		t.Fatalf("Stats mismatch:\nremote=%+v\nlocal=%+v", eng1.Stats(), localEng.Stats())
	}

	queries := []searchdb.SearchQuery{
		{Q: "bialgebra", Limit: 10},
		{Q: "drinfeld", Limit: 10},
		{Area: "Topology", CarriersOnly: true, Limit: 10},
	}
	for _, q := range queries {
		got, err := eng1.Search(q)
		if err != nil {
			t.Fatalf("eng1.Search(%+v): %v", q, err)
		}
		want, err := localEng.Search(q)
		if err != nil {
			t.Fatalf("localEng.Search(%+v): %v", q, err)
		}
		got.ElapsedMs = 0
		want.ElapsedMs = 0
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("Search(%+v) mismatch:\nremote=%+v\nlocal=%+v", q, got, want)
		}
	}

	mu.Lock()
	if len(unexpectedURLs) > 0 {
		t.Fatalf("unexpected HTTP URLs requested (subpath resolution bug): %v", unexpectedURLs)
	}
	if manifestHits != 1 || metaHits != 1 {
		t.Fatalf("expected 1 manifest hit and 1 meta hit, got manifest=%d meta=%d", manifestHits, metaHits)
	}
	if segHits == 0 {
		t.Fatalf("expected at least 1 HTTP Range segment fetch, got 0")
	}
	wantMetaV := fx.manifest.MetaSHA256[:12]
	if len(metaVParams) != 1 || metaVParams[0] != wantMetaV {
		t.Fatalf("expected meta ?v=%s, got %v", wantMetaV, metaVParams)
	}
	validSegV := make(map[string]bool)
	for _, s := range fx.manifest.RemoteSegments {
		if len(s.SHA256) >= 12 {
			validSegV[s.SHA256[:12]] = true
		}
	}
	for i, v := range segVParams {
		if !validSegV[v] {
			t.Fatalf("segment request %d missing/invalid ?v=%q (valid=%v)", i, v, validSegV)
		}
		if !strings.HasPrefix(segRanges[i], "bytes=") {
			t.Fatalf("segment request %d missing Range header: %q", i, segRanges[i])
		}
		if segAcceptEncs[i] != "identity" {
			t.Fatalf("segment request %d expected Accept-Encoding=identity, got %q", i, segAcceptEncs[i])
		}
	}
	segHitsAfterFirstRun := segHits
	mu.Unlock()

	// Repeat queries on the same engine: 0 additional HTTP requests (LRU cache hit).
	for _, q := range queries {
		if _, err := eng1.Search(q); err != nil {
			t.Fatalf("eng1 repeat Search(%+v): %v", q, err)
		}
	}
	mu.Lock()
	if segHits != segHitsAfterFirstRun {
		t.Fatalf("expected 0 HTTP segment requests on in-memory cache hit, got %d new", segHits-segHitsAfterFirstRun)
	}
	mu.Unlock()

	if err := eng1.Close(); err != nil {
		t.Fatalf("eng1.Close: %v", err)
	}

	// Reopen a brand new Engine against the same CacheDir:
	// - manifest.json is fetched once
	// - meta pack is NOT re-downloaded (.ready hit)
	// - previously cached segment blocks are served from disk with 0 HTTP requests.
	eng2, err := OpenEngine(context.Background(), OpenOptions{
		ManifestURL: manifestURL,
		CacheDir:    cacheDir,
		HTTPClient:  srv.Client(),
	})
	if err != nil {
		t.Fatalf("OpenEngine(2): %v", err)
	}
	defer func() { _ = eng2.Close() }()

	for _, q := range queries {
		got, err := eng2.Search(q)
		if err != nil {
			t.Fatalf("eng2.Search(%+v): %v", q, err)
		}
		if got.Total == 0 {
			t.Fatalf("eng2.Search(%+v) returned 0 hits", q)
		}
	}

	mu.Lock()
	if manifestHits != 2 {
		t.Fatalf("expected 2 total manifest hits after reopen, got %d", manifestHits)
	}
	if metaHits != 1 {
		t.Fatalf("expected meta pack to be cached on reopen (hits=1), got %d", metaHits)
	}
	if segHits != segHitsAfterFirstRun {
		t.Fatalf("expected 0 HTTP segment requests on disk-cached reopen, got %d new", segHits-segHitsAfterFirstRun)
	}
	mu.Unlock()
}

func TestOpenEngine_MetaSHA256TamperRejectedBeforeUnpack(t *testing.T) {
	fx := buildPackedFixture(t)

	const mountPrefix = "/subpath/release/"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rel := strings.TrimPrefix(r.URL.Path, mountPrefix)
		if rel == fx.manifest.MetaFile {
			raw, err := os.ReadFile(filepath.Join(fx.outDir, fx.manifest.MetaFile))
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			// Flip a byte in the meta archive to simulate tampering.
			raw[len(raw)-1] ^= 0xff
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(raw)
			return
		}
		http.ServeFile(w, r, filepath.Join(fx.outDir, filepath.FromSlash(rel)))
	}))
	defer srv.Close()

	cacheDir := filepath.Join(t.TempDir(), "cache")
	_, err := OpenEngine(context.Background(), OpenOptions{
		ManifestURL: srv.URL + mountPrefix + "manifest.json",
		CacheDir:    cacheDir,
		HTTPClient:  srv.Client(),
	})
	if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected meta SHA-256 mismatch error, got %v", err)
	}

	// Ensure meta directory was NOT unpacked or marked ready.
	readyPath := filepath.Join(cacheDir, strings.ToLower(fx.manifest.MetaSHA256), "meta", ".ready")
	if _, statErr := os.Stat(readyPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected no .ready marker after tamper rejection, stat err=%v", statErr)
	}
}

func TestOpenEngine_ManifestValidationErrors(t *testing.T) {
	t.Run("non-200 manifest", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		}))
		defer srv.Close()
		if _, err := OpenEngine(context.Background(), OpenOptions{
			ManifestURL: srv.URL + "/manifest.json",
			CacheDir:    t.TempDir(),
			HTTPClient:  srv.Client(),
		}); err == nil {
			t.Fatal("expected error for 503 manifest")
		}
	})

	t.Run("invalid JSON manifest", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("{not json"))
		}))
		defer srv.Close()
		if _, err := OpenEngine(context.Background(), OpenOptions{
			ManifestURL: srv.URL + "/manifest.json",
			CacheDir:    t.TempDir(),
			HTTPClient:  srv.Client(),
		}); err == nil {
			t.Fatal("expected error for invalid JSON manifest")
		}
	})

	badManifests := []struct {
		name string
		m    searchdb.Manifest
	}{
		{
			name: "missing meta_file",
			m: searchdb.Manifest{
				RemoteSegments: []searchdb.RemoteSegmentMeta{{Path: "value_vlog/a.log", URL: "./release/segments/value_vlog/a.log", Size: 10}},
			},
		},
		{
			name: "empty remote_segments",
			m: searchdb.Manifest{
				MetaFile: "formal-papers-meta.tar.gz",
			},
		},
		{
			name: "path traversal segment",
			m: searchdb.Manifest{
				MetaFile:       "formal-papers-meta.tar.gz",
				RemoteSegments: []searchdb.RemoteSegmentMeta{{Path: "../escape.log", URL: "./a.log", Size: 10}},
			},
		},
		{
			name: "nested path traversal segment",
			m: searchdb.Manifest{
				MetaFile:       "formal-papers-meta.tar.gz",
				RemoteSegments: []searchdb.RemoteSegmentMeta{{Path: "value_vlog/../../escape.log", URL: "./a.log", Size: 10}},
			},
		},
		{
			name: "absolute segment path",
			m: searchdb.Manifest{
				MetaFile:       "formal-papers-meta.tar.gz",
				RemoteSegments: []searchdb.RemoteSegmentMeta{{Path: "/etc/passwd", URL: "./a.log", Size: 10}},
			},
		},
		{
			name: "backslash segment path",
			m: searchdb.Manifest{
				MetaFile:       "formal-papers-meta.tar.gz",
				RemoteSegments: []searchdb.RemoteSegmentMeta{{Path: `value_vlog\evil.log`, URL: "./a.log", Size: 10}},
			},
		},
	}

	for _, tc := range badManifests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.m)
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write(raw)
			}))
			defer srv.Close()
			if _, err := OpenEngine(context.Background(), OpenOptions{
				ManifestURL: srv.URL + "/release/manifest.json",
				CacheDir:    t.TempDir(),
				HTTPClient:  srv.Client(),
			}); err == nil {
				t.Fatalf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestBlockReader_ContentRangeValidationBounded200AndEOF(t *testing.T) {
	payload := make([]byte, 200)
	for i := range payload {
		payload[i] = byte((i * 31) & 0xff)
	}
	payloadSum := sha256.Sum256(payload)
	payloadSHA := hex.EncodeToString(payloadSum[:])
	const blockSize int64 = 64

	t.Run("Content-Range total mismatch rejected without caching", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.Header().Set("Content-Range", "bytes 0-63/999999")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[:64])
		}))
		defer srv.Close()

		blocksDir := filepath.Join(t.TempDir(), "blocks")
		store := newBlockStore(srv.Client(), blocksDir, blockSize, 16)
		r := store.newSegmentReader("value_vlog/seg.log", srv.URL+"/seg.log", int64(len(payload)), "abc")
		defer func() { _ = r.Close() }()

		buf := make([]byte, 16)
		if _, err := r.ReadAt(buf, 0); err == nil || !strings.Contains(err.Error(), "total mismatch") {
			t.Fatalf("expected Content-Range total mismatch error, got %v", err)
		}
		// Must not be cached: a second ReadAt must hit the server again.
		if _, err := r.ReadAt(buf, 0); err == nil {
			t.Fatal("expected second ReadAt to fail as well")
		}
		if calls.Load() != 2 {
			t.Fatalf("expected 2 HTTP calls (no caching of failed block), got %d", calls.Load())
		}
		if entries, _ := os.ReadDir(filepath.Join(blocksDir, r.segKey)); len(entries) != 0 {
			t.Fatalf("expected 0 cached block files on disk, got %d", len(entries))
		}
	})

	t.Run("HTTP 206 truncated body rejected without caching", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-63/%d", len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[:20]) // short body
		}))
		defer srv.Close()

		store := newBlockStore(srv.Client(), filepath.Join(t.TempDir(), "blocks"), blockSize, 16)
		r := store.newSegmentReader("value_vlog/seg.log", srv.URL+"/seg.log", int64(len(payload)), "abc")
		defer func() { _ = r.Close() }()

		buf := make([]byte, 16)
		if _, err := r.ReadAt(buf, 0); err == nil || !strings.Contains(err.Error(), "body length mismatch") {
			t.Fatalf("expected HTTP 206 body length mismatch error, got %v", err)
		}
	})

	t.Run("HTTP 200 full body streams once and caches all blocks", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		}))
		defer srv.Close()

		blocksDir := filepath.Join(t.TempDir(), "blocks")
		store := newBlockStore(srv.Client(), blocksDir, blockSize, 16)
		r := store.newSegmentReader("value_vlog/seg.log", srv.URL+"/seg.log", int64(len(payload)), payloadSHA)
		defer func() { _ = r.Close() }()

		// Read distinct blocks (0, 1, 2, 3) sequentially: must issue ONLY 1 HTTP GET total.
		for _, tc := range []struct {
			off int64
			n   int
		}{
			{off: 0, n: 16},   // block 0
			{off: 64, n: 20},  // block 1
			{off: 128, n: 32}, // block 2
			{off: 192, n: 8},  // block 3 (tail)
			{off: 60, n: 80},  // spans blocks 0..2
		} {
			got := make([]byte, tc.n)
			n, err := r.ReadAt(got, tc.off)
			if err != nil || n != tc.n {
				t.Fatalf("ReadAt(%d, %d) = (%d, %v), want (%d, nil)", tc.off, tc.n, n, err, tc.n)
			}
			if !bytes.Equal(got, payload[tc.off:tc.off+int64(tc.n)]) {
				t.Fatalf("ReadAt(%d, %d) data mismatch on 200 OK fallback", tc.off, tc.n)
			}
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 1 HTTP GET across all 4 blocks on 200 OK origin, got %d", got)
		}

		// Cold in-memory LRU with warm disk cache must serve all blocks with 0 additional HTTP GETs.
		store2 := newBlockStore(srv.Client(), blocksDir, blockSize, 16)
		r2 := store2.newSegmentReader("value_vlog/seg.log", srv.URL+"/seg.log", int64(len(payload)), payloadSHA)
		defer func() { _ = r2.Close() }()
		full := make([]byte, len(payload))
		n, err := r2.ReadAt(full, 0)
		if err != nil || n != len(payload) || !bytes.Equal(full, payload) {
			t.Fatalf("cold-LRU ReadAt = (%d, %v), dataEqual=%v", n, err, bytes.Equal(full, payload))
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 0 additional HTTP GETs from disk cache, total calls=%d", got)
		}
	})

	t.Run("HTTP 200 oversized body rejected cleanly without OOM or caching", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			// Return more bytes than seg.Size.
			_, _ = w.Write(append(append([]byte{}, payload...), make([]byte, 1024)...))
		}))
		defer srv.Close()

		blocksDir := filepath.Join(t.TempDir(), "blocks")
		store := newBlockStore(srv.Client(), blocksDir, blockSize, 16)
		r := store.newSegmentReader("value_vlog/seg.log", srv.URL+"/seg.log", int64(len(payload)), payloadSHA)
		defer func() { _ = r.Close() }()

		buf := make([]byte, 16)
		if _, err := r.ReadAt(buf, 0); err == nil || !strings.Contains(err.Error(), "HTTP 200 body size mismatch") {
			t.Fatalf("expected HTTP 200 body size mismatch error, got %v", err)
		}
		if entries, _ := os.ReadDir(filepath.Join(blocksDir, r.segKey)); len(entries) != 0 {
			t.Fatalf("expected 0 cached block files after oversized 200 OK, got %d", len(entries))
		}
		if rootEntries, _ := os.ReadDir(blocksDir); len(rootEntries) != 0 {
			t.Fatalf("expected staging dir cleaned up after oversized 200 OK, found %d entries", len(rootEntries))
		}
	})

	t.Run("HTTP 200 truncated body rejected cleanly without caching", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload[:len(payload)-10])
		}))
		defer srv.Close()

		blocksDir := filepath.Join(t.TempDir(), "blocks")
		store := newBlockStore(srv.Client(), blocksDir, blockSize, 16)
		r := store.newSegmentReader("value_vlog/seg.log", srv.URL+"/seg.log", int64(len(payload)), payloadSHA)
		defer func() { _ = r.Close() }()

		buf := make([]byte, 16)
		if _, err := r.ReadAt(buf, 0); err == nil || !strings.Contains(err.Error(), "HTTP 200 body size mismatch") {
			t.Fatalf("expected HTTP 200 body size mismatch error, got %v", err)
		}
		if entries, _ := os.ReadDir(filepath.Join(blocksDir, r.segKey)); len(entries) != 0 {
			t.Fatalf("expected 0 cached block files after truncated 200 OK, got %d", len(entries))
		}
	})

	t.Run("HTTP 200 SHA-256 tamper rejected cleanly without caching", func(t *testing.T) {
		tampered := append([]byte(nil), payload...)
		tampered[len(tampered)-1] ^= 0xff
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(tampered)
		}))
		defer srv.Close()

		blocksDir := filepath.Join(t.TempDir(), "blocks")
		store := newBlockStore(srv.Client(), blocksDir, blockSize, 16)
		r := store.newSegmentReader("value_vlog/seg.log", srv.URL+"/seg.log", int64(len(payload)), payloadSHA)
		defer func() { _ = r.Close() }()

		buf := make([]byte, 16)
		if _, err := r.ReadAt(buf, 0); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
			t.Fatalf("expected HTTP 200 SHA-256 mismatch error, got %v", err)
		}
		if entries, _ := os.ReadDir(filepath.Join(blocksDir, r.segKey)); len(entries) != 0 {
			t.Fatalf("expected 0 cached block files after tampered 200 OK, got %d", len(entries))
		}
	})

	t.Run("io.ReaderAt EOF and bounds edge cases", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			http.ServeContent(w, req, "seg.log", time.Unix(0, 0), bytes.NewReader(payload))
		}))
		defer srv.Close()

		store := newBlockStore(srv.Client(), filepath.Join(t.TempDir(), "blocks"), blockSize, 16)
		r := store.newSegmentReader("value_vlog/seg.log", srv.URL+"/seg.log", int64(len(payload)), "abc")
		defer func() { _ = r.Close() }()

		// Negative offset -> error.
		if _, err := r.ReadAt(make([]byte, 4), -1); err == nil {
			t.Fatal("expected error for negative offset")
		}

		// off == size -> (0, io.EOF).
		if n, err := r.ReadAt(make([]byte, 4), int64(len(payload))); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("ReadAt(off==size) = (%d, %v), want (0, io.EOF)", n, err)
		}

		// off > size -> (0, io.EOF).
		if n, err := r.ReadAt(make([]byte, 4), int64(len(payload))+10); n != 0 || !errors.Is(err, io.EOF) {
			t.Fatalf("ReadAt(off>size) = (%d, %v), want (0, io.EOF)", n, err)
		}

		// Read spanning EOF -> (remaining, io.EOF) with exact tail bytes.
		tailBuf := make([]byte, 16)
		n, err := r.ReadAt(tailBuf, int64(len(payload))-7)
		if n != 7 || !errors.Is(err, io.EOF) {
			t.Fatalf("ReadAt(spanning EOF) = (%d, %v), want (7, io.EOF)", n, err)
		}
		if !bytes.Equal(tailBuf[:7], payload[len(payload)-7:]) {
			t.Fatalf("tail bytes mismatch: got %x want %x", tailBuf[:7], payload[len(payload)-7:])
		}

		// Multi-block full-file read spanning 4 blocks (200 bytes / 64 = 4 blocks).
		full := make([]byte, len(payload))
		n, err = r.ReadAt(full, 0)
		if n != len(payload) || err != nil {
			t.Fatalf("ReadAt(full) = (%d, %v), want (%d, nil)", n, err, len(payload))
		}
		if !bytes.Equal(full, payload) {
			t.Fatal("full multi-block payload mismatch")
		}
	})

	t.Run("concurrent same-block reads coalesce into single HTTP fetch", func(t *testing.T) {
		var calls atomic.Int32
		gate := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			calls.Add(1)
			<-gate
			http.ServeContent(w, req, "seg.log", time.Unix(0, 0), bytes.NewReader(payload))
		}))
		defer srv.Close()

		store := newBlockStore(srv.Client(), filepath.Join(t.TempDir(), "blocks"), blockSize, 16)
		r := store.newSegmentReader("value_vlog/seg.log", srv.URL+"/seg.log", int64(len(payload)), "abc")
		defer func() { _ = r.Close() }()

		const workers = 12
		var wg sync.WaitGroup
		errs := make(chan error, workers)
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				buf := make([]byte, 10)
				off := int64((idx % 5) * 4)
				n, err := r.ReadAt(buf, off)
				if err != nil || n != 10 {
					errs <- fmt.Errorf("worker %d: ReadAt = (%d, %v)", idx, n, err)
					return
				}
				if !bytes.Equal(buf, payload[off:off+10]) {
					errs <- fmt.Errorf("worker %d: data mismatch", idx)
				}
			}(i)
		}
		// Give goroutines a moment to pile onto singleflight before releasing.
		time.Sleep(40 * time.Millisecond)
		close(gate)
		wg.Wait()
		close(errs)

		for err := range errs {
			t.Fatal(err)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("expected 1 coalesced HTTP fetch across %d workers, got %d", workers, got)
		}
	})
}
