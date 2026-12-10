//go:build !(js && wasm)

package remotestore

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/snissn/frontier-math/tools/internal/searchdb"
	"github.com/snissn/gomap/TreeDB/readonly"
)

const (
	// DefaultManifestURL is the production static manifest URL for math.treedb.dev.
	DefaultManifestURL = "https://math.treedb.dev/release/manifest.json"

	defaultLRUCapacity   = 256
	defaultHTTPTimeout   = 60 * time.Second
	maxManifestJSONBytes = 16 << 20  // 16 MiB
	maxMetaArchiveBytes  = 512 << 20 // 512 MiB
)

// OpenOptions configures remotestore.OpenEngine.
type OpenOptions struct {
	// ManifestURL points to the static release manifest.json.
	// Defaults to DefaultManifestURL when empty.
	ManifestURL string

	// CacheDir stores unpacked metadata and cached HTTP Range segment blocks.
	// Defaults to <os.UserCacheDir()>/frontier-math-treedb (or TempDir fallback).
	CacheDir string

	// HTTPClient overrides the default HTTP client used for manifest, metadata,
	// and Range requests.
	HTTPClient *http.Client
}

// OpenEngine fetches manifest.json, ensures the metadata pack is verified and
// atomically unpacked in CacheDir, and opens a read-only searchdb.Engine whose
// value-log and leaf-log segments stream lazily over cached HTTP 206 Range reads.
func OpenEngine(ctx context.Context, opts OpenOptions) (*searchdb.Engine, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	rawManifestURL := strings.TrimSpace(opts.ManifestURL)
	if rawManifestURL == "" {
		rawManifestURL = DefaultManifestURL
	}
	parsedManifestURL, err := url.Parse(rawManifestURL)
	if err != nil {
		return nil, fmt.Errorf("invalid manifest URL %q: %w", rawManifestURL, err)
	}
	if (parsedManifestURL.Scheme != "http" && parsedManifestURL.Scheme != "https") || parsedManifestURL.Host == "" {
		return nil, fmt.Errorf("manifest URL must be http(s) with host, got %q", rawManifestURL)
	}

	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: defaultHTTPTimeout}
	}

	cacheDir, err := resolveCacheDir(opts.CacheDir)
	if err != nil {
		return nil, err
	}

	manifest, rawManifest, err := fetchManifest(ctx, client, parsedManifestURL.String())
	if err != nil {
		return nil, err
	}
	if err := validateManifest(manifest); err != nil {
		return nil, err
	}

	manifestDir := manifestDirURL(parsedManifestURL)
	metaURL, err := resolveAssetURL(manifestDir, manifest.MetaFile, manifest.MetaSHA256)
	if err != nil {
		return nil, fmt.Errorf("resolve meta_file URL %q: %w", manifest.MetaFile, err)
	}

	blockSize := int64(manifest.BlockSize)
	if blockSize <= 0 {
		blockSize = searchdb.DefaultRangeBlockSize
	}

	verKey := versionCacheKey(manifest.MetaSHA256, rawManifest)
	verDir := filepath.Join(cacheDir, verKey)
	metaDir := filepath.Join(verDir, "meta")
	if err := ensureMetaUnpacked(ctx, client, metaURL, manifest.MetaSHA256, verDir, metaDir); err != nil {
		return nil, err
	}

	blocksRoot := filepath.Join(verDir, "blocks")
	store := newBlockStore(client, blocksRoot, blockSize, defaultLRUCapacity)

	remoteSegs := make([]readonly.RemoteSegment, 0, len(manifest.RemoteSegments))
	readers := make([]*httpSegmentReader, 0, len(manifest.RemoteSegments))
	closeReaders := func() {
		for _, r := range readers {
			_ = r.Close()
		}
	}

	for _, seg := range manifest.RemoteSegments {
		segURL, err := resolveAssetURL(manifestDir, seg.URL, seg.SHA256)
		if err != nil {
			closeReaders()
			return nil, fmt.Errorf("resolve segment URL %q (%s): %w", seg.URL, seg.Path, err)
		}
		r := store.newSegmentReader(seg.Path, segURL, seg.Size, seg.SHA256)
		readers = append(readers, r)
		remoteSegs = append(remoteSegs, readonly.RemoteSegment{
			Path:   seg.Path,
			Size:   seg.Size,
			Reader: r,
			Closer: r,
		})
	}

	if err := ctx.Err(); err != nil {
		closeReaders()
		return nil, err
	}

	eng, err := searchdb.OpenEngineReadOnlyRemote(metaDir, remoteSegs)
	if err != nil {
		closeReaders()
		return nil, fmt.Errorf("open remote TreeDB engine: %w", err)
	}
	return eng, nil
}

func resolveCacheDir(override string) (string, error) {
	if s := strings.TrimSpace(override); s != "" {
		return s, nil
	}
	if base, err := os.UserCacheDir(); err == nil && strings.TrimSpace(base) != "" {
		return filepath.Join(base, "frontier-math-treedb"), nil
	}
	return filepath.Join(os.TempDir(), "frontier-math-treedb"), nil
}

func fetchManifest(ctx context.Context, client *http.Client, manifestURL string) (*searchdb.Manifest, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("build manifest request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("fetch manifest %s: %w", manifestURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("fetch manifest %s: unexpected HTTP %d %s", manifestURL, resp.StatusCode, resp.Status)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestJSONBytes+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read manifest %s: %w", manifestURL, err)
	}
	if len(raw) > maxManifestJSONBytes {
		return nil, nil, fmt.Errorf("manifest %s exceeds %d byte safety limit", manifestURL, maxManifestJSONBytes)
	}

	var manifest searchdb.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, nil, fmt.Errorf("parse manifest JSON %s: %w", manifestURL, err)
	}
	return &manifest, raw, nil
}

func validateManifest(m *searchdb.Manifest) error {
	if m == nil {
		return errors.New("manifest is nil")
	}
	if strings.TrimSpace(m.MetaFile) == "" {
		return errors.New("manifest missing required meta_file")
	}
	if len(m.RemoteSegments) == 0 {
		return errors.New("manifest missing required remote_segments")
	}
	seen := make(map[string]struct{}, len(m.RemoteSegments))
	for i, seg := range m.RemoteSegments {
		if err := validateSegmentPath(seg.Path); err != nil {
			return fmt.Errorf("remote_segments[%d]: %w", i, err)
		}
		if _, dup := seen[seg.Path]; dup {
			return fmt.Errorf("remote_segments[%d]: duplicate segment path %q", i, seg.Path)
		}
		seen[seg.Path] = struct{}{}
		if strings.TrimSpace(seg.URL) == "" {
			return fmt.Errorf("remote_segments[%d] (%s): missing url", i, seg.Path)
		}
		if seg.Size < 0 {
			return fmt.Errorf("remote_segments[%d] (%s): negative size %d", i, seg.Path, seg.Size)
		}
	}
	return nil
}

func validateSegmentPath(p string) error {
	if p == "" {
		return errors.New("empty segment path")
	}
	if strings.ContainsRune(p, 0) {
		return fmt.Errorf("invalid segment path %q: contains NUL byte", p)
	}
	if strings.Contains(p, "\\") {
		return fmt.Errorf("invalid segment path %q: backslashes not allowed", p)
	}
	if strings.HasPrefix(p, "/") || filepath.IsAbs(p) {
		return fmt.Errorf("invalid segment path %q: absolute path rejected", p)
	}
	parts := strings.Split(p, "/")
	for _, part := range parts {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("invalid segment path %q: path traversal or empty element rejected", p)
		}
	}
	cleaned := path.Clean(p)
	if cleaned != p || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return fmt.Errorf("invalid segment path %q: path escape rejected", p)
	}
	return nil
}

func manifestDirURL(manifestURL *url.URL) *url.URL {
	u := *manifestURL
	u.RawQuery = ""
	u.Fragment = ""
	p := u.Path
	if p == "" {
		p = "/"
	} else if !strings.HasSuffix(p, "/") {
		idx := strings.LastIndexByte(p, '/')
		if idx >= 0 {
			p = p[:idx+1]
		} else {
			p = "/"
		}
	}
	u.Path = p
	u.RawPath = ""
	return &u
}

func resolveAssetURL(manifestDir *url.URL, rawRef, sha256Hex string) (string, error) {
	ref := strings.TrimSpace(rawRef)
	if ref == "" {
		return "", errors.New("empty asset URL")
	}
	parsedRef, err := url.Parse(ref)
	if err != nil {
		return "", err
	}

	var resolved *url.URL
	switch {
	case parsedRef.Scheme == "http" || parsedRef.Scheme == "https":
		if parsedRef.Host == "" {
			return "", fmt.Errorf("absolute URL %q missing host", ref)
		}
		u := *parsedRef
		resolved = &u
	case parsedRef.Scheme != "":
		return "", fmt.Errorf("unsupported URL scheme %q in %q", parsedRef.Scheme, ref)
	default:
		rel := ref
		for strings.HasPrefix(rel, "./") {
			rel = strings.TrimPrefix(rel, "./")
		}
		if strings.HasSuffix(manifestDir.Path, "/release/") && strings.HasPrefix(rel, "release/") {
			rel = strings.TrimPrefix(rel, "release/")
		}
		relURL, err := url.Parse(rel)
		if err != nil {
			return "", err
		}
		resolved = manifestDir.ResolveReference(relURL)
	}

	if resolved.Scheme != "http" && resolved.Scheme != "https" {
		return "", fmt.Errorf("resolved URL %q has unsupported scheme %q", resolved.String(), resolved.Scheme)
	}
	appendVersionQuery(resolved, sha256Hex)
	return resolved.String(), nil
}

func appendVersionQuery(u *url.URL, sha256Hex string) {
	sha := strings.TrimSpace(sha256Hex)
	if sha == "" {
		return
	}
	v := sha
	if len(v) > 12 {
		v = v[:12]
	}
	q := u.Query()
	if !q.Has("v") {
		q.Set("v", v)
		u.RawQuery = q.Encode()
	}
}

func versionCacheKey(metaSHA string, rawManifest []byte) string {
	s := strings.ToLower(strings.TrimSpace(metaSHA))
	if isHexString(s) {
		return s
	}
	sum := sha256.Sum256(rawManifest)
	return hex.EncodeToString(sum[:])
}

func isHexString(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func ensureMetaUnpacked(ctx context.Context, client *http.Client, metaURL, expectedSHA, verDir, metaDir string) error {
	readyMarker := filepath.Join(metaDir, ".ready")
	if st, err := os.Stat(readyMarker); err == nil && st.Mode().IsRegular() {
		return nil
	}

	if err := os.MkdirAll(verDir, 0o755); err != nil {
		return fmt.Errorf("create cache version dir %s: %w", verDir, err)
	}

	tmpArchive, err := os.CreateTemp(verDir, "meta-*.tar.gz.tmp")
	if err != nil {
		return fmt.Errorf("create temp meta archive: %w", err)
	}
	tmpArchivePath := tmpArchive.Name()
	defer func() { _ = os.Remove(tmpArchivePath) }()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
	if err != nil {
		_ = tmpArchive.Close()
		return fmt.Errorf("build meta request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		_ = tmpArchive.Close()
		return fmt.Errorf("fetch meta pack %s: %w", metaURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		_ = tmpArchive.Close()
		return fmt.Errorf("fetch meta pack %s: unexpected HTTP %d %s", metaURL, resp.StatusCode, resp.Status)
	}

	hasher := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmpArchive, hasher), io.LimitReader(resp.Body, maxMetaArchiveBytes+1))
	closeErr := tmpArchive.Close()
	if copyErr != nil {
		return fmt.Errorf("download meta pack %s: %w", metaURL, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close meta pack temp file: %w", closeErr)
	}
	if n > maxMetaArchiveBytes {
		return fmt.Errorf("meta pack %s exceeds %d byte safety limit", metaURL, maxMetaArchiveBytes)
	}

	actualSHA := hex.EncodeToString(hasher.Sum(nil))
	if want := strings.ToLower(strings.TrimSpace(expectedSHA)); want != "" && actualSHA != want {
		return fmt.Errorf("meta pack SHA-256 mismatch for %s: got %s, want %s", metaURL, actualSHA, want)
	}

	tmpUnpackDir, err := os.MkdirTemp(verDir, "meta-unpack-*")
	if err != nil {
		return fmt.Errorf("create temp unpack dir: %w", err)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.RemoveAll(tmpUnpackDir)
		}
	}()

	if err := searchdb.UnpackTarGz(tmpArchivePath, tmpUnpackDir, 0); err != nil {
		return fmt.Errorf("unpack meta archive %s: %w", metaURL, err)
	}
	if err := os.WriteFile(filepath.Join(tmpUnpackDir, ".ready"), []byte(actualSHA+"\n"), 0o644); err != nil {
		return fmt.Errorf("write meta ready marker: %w", err)
	}

	if err := os.Rename(tmpUnpackDir, metaDir); err != nil {
		// Another process or goroutine may have completed unpacking concurrently.
		if st, statErr := os.Stat(readyMarker); statErr == nil && st.Mode().IsRegular() {
			return nil
		}
		// Remove any stale incomplete metaDir and retry once.
		_ = os.RemoveAll(metaDir)
		if retryErr := os.Rename(tmpUnpackDir, metaDir); retryErr != nil {
			if st, statErr := os.Stat(readyMarker); statErr == nil && st.Mode().IsRegular() {
				return nil
			}
			return fmt.Errorf("commit meta dir %s: %w", metaDir, retryErr)
		}
	}
	cleanupTmp = false
	return nil
}

type blockCacheKey struct {
	segKey   string
	blockIdx int64
}

type lruEntry struct {
	key  blockCacheKey
	data []byte
}

type inflightBlock struct {
	wg   sync.WaitGroup
	data []byte
	err  error
}

type blockStore struct {
	client     *http.Client
	blocksRoot string
	blockSize  int64
	lruCap     int

	lruMu   sync.Mutex
	lruList *list.List
	lruMap  map[blockCacheKey]*list.Element

	inflightMu sync.Mutex
	inflight   map[blockCacheKey]*inflightBlock
}

func newBlockStore(client *http.Client, blocksRoot string, blockSize int64, lruCap int) *blockStore {
	if lruCap <= 0 {
		lruCap = defaultLRUCapacity
	}
	return &blockStore{
		client:     client,
		blocksRoot: blocksRoot,
		blockSize:  blockSize,
		lruCap:     lruCap,
		lruList:    list.New(),
		lruMap:     make(map[blockCacheKey]*list.Element, lruCap),
		inflight:   make(map[blockCacheKey]*inflightBlock),
	}
}

func (s *blockStore) lruGet(key blockCacheKey) ([]byte, bool) {
	s.lruMu.Lock()
	defer s.lruMu.Unlock()
	if elem, ok := s.lruMap[key]; ok {
		s.lruList.MoveToFront(elem)
		return elem.Value.(*lruEntry).data, true
	}
	return nil, false
}

func (s *blockStore) lruPut(key blockCacheKey, data []byte) {
	s.lruMu.Lock()
	defer s.lruMu.Unlock()
	if elem, ok := s.lruMap[key]; ok {
		elem.Value.(*lruEntry).data = data
		s.lruList.MoveToFront(elem)
		return
	}
	elem := s.lruList.PushFront(&lruEntry{key: key, data: data})
	s.lruMap[key] = elem
	for s.lruList.Len() > s.lruCap {
		back := s.lruList.Back()
		if back == nil {
			break
		}
		entry := s.lruList.Remove(back).(*lruEntry)
		delete(s.lruMap, entry.key)
	}
}

func segmentCacheKey(segPath, segSHA string) string {
	h := sha256.Sum256([]byte(segPath + "\x00" + segSHA))
	return hex.EncodeToString(h[:16])
}

func (s *blockStore) newSegmentReader(segPath, segURL string, size int64, segSHA string) *httpSegmentReader {
	ctx, cancel := context.WithCancel(context.Background())
	return &httpSegmentReader{
		store:   s,
		segPath: segPath,
		segKey:  segmentCacheKey(segPath, segSHA),
		segURL:  segURL,
		size:    size,
		ctx:     ctx,
		cancel:  cancel,
	}
}

func (s *blockStore) getBlock(ctx context.Context, r *httpSegmentReader, blockIdx int64) ([]byte, error) {
	key := blockCacheKey{segKey: r.segKey, blockIdx: blockIdx}
	if data, ok := s.lruGet(key); ok {
		return data, nil
	}

	s.inflightMu.Lock()
	// Re-check LRU under inflight lock in case a concurrent fetch just completed.
	if data, ok := s.lruGet(key); ok {
		s.inflightMu.Unlock()
		return data, nil
	}
	if call, ok := s.inflight[key]; ok {
		s.inflightMu.Unlock()
		call.wg.Wait()
		return call.data, call.err
	}
	call := &inflightBlock{}
	call.wg.Add(1)
	s.inflight[key] = call
	s.inflightMu.Unlock()

	data, err := s.loadOrFetchBlock(ctx, r, blockIdx)
	if err == nil {
		s.lruPut(key, data)
	}

	s.inflightMu.Lock()
	call.data = data
	call.err = err
	delete(s.inflight, key)
	call.wg.Done()
	s.inflightMu.Unlock()

	return data, err
}

func (s *blockStore) loadOrFetchBlock(ctx context.Context, r *httpSegmentReader, blockIdx int64) ([]byte, error) {
	start := blockIdx * s.blockSize
	end := start + s.blockSize - 1
	if end >= r.size {
		end = r.size - 1
	}
	expectedLen := end - start + 1
	if expectedLen <= 0 {
		return nil, io.EOF
	}

	diskDir := filepath.Join(s.blocksRoot, r.segKey)
	diskPath := filepath.Join(diskDir, strconv.FormatInt(blockIdx, 10)+".bin")
	if cached, err := os.ReadFile(diskPath); err == nil && int64(len(cached)) == expectedLen {
		return cached, nil
	}

	data, err := s.fetchRangeBlock(ctx, r.segURL, r.size, start, end, expectedLen)
	if err != nil {
		return nil, fmt.Errorf("fetch segment %s block %d (bytes %d-%d/%d): %w", r.segPath, blockIdx, start, end, r.size, err)
	}

	// Atomically persist validated block to disk cache.
	_ = writeBlockFileAtomic(diskDir, diskPath, blockIdx, data)
	return data, nil
}

func writeBlockFileAtomic(dir, dstPath string, blockIdx int64, data []byte) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, fmt.Sprintf("%d.*.tmp", blockIdx))
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (s *blockStore) fetchRangeBlock(ctx context.Context, segURL string, totalSize, start, end, expectedLen int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, segURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	req.Header.Set("Accept-Encoding", "identity")

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusPartialContent:
		crStart, crEnd, crTotal, err := parseContentRange(resp.Header.Get("Content-Range"))
		if err != nil {
			return nil, err
		}
		if crTotal != totalSize {
			return nil, fmt.Errorf("Content-Range total mismatch: got %d, want %d (index may have rotated)", crTotal, totalSize)
		}
		if crStart != start || crEnd != end {
			return nil, fmt.Errorf("Content-Range span mismatch: got %d-%d, want %d-%d", crStart, crEnd, start, end)
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, expectedLen+1))
		if err != nil {
			return nil, err
		}
		if int64(len(body)) != expectedLen {
			return nil, fmt.Errorf("HTTP 206 body length mismatch: got %d bytes, want %d", len(body), expectedLen)
		}
		return body, nil

	case http.StatusOK:
		// Origin ignored Range; read bounded to totalSize+1 so it cannot OOM.
		full, err := io.ReadAll(io.LimitReader(resp.Body, totalSize+1))
		if err != nil {
			return nil, err
		}
		if int64(len(full)) != totalSize {
			return nil, fmt.Errorf("HTTP 200 body size mismatch: got %d bytes, want %d", len(full), totalSize)
		}
		out := make([]byte, expectedLen)
		copy(out, full[start:end+1])
		return out, nil

	default:
		return nil, fmt.Errorf("unexpected HTTP %d %s", resp.StatusCode, resp.Status)
	}
}

func parseContentRange(hdr string) (start, end, total int64, err error) {
	s := strings.TrimSpace(hdr)
	if s == "" {
		return 0, 0, 0, errors.New("missing Content-Range header on HTTP 206 response")
	}
	if !strings.HasPrefix(strings.ToLower(s), "bytes ") {
		return 0, 0, 0, fmt.Errorf("unsupported Content-Range unit in %q", hdr)
	}
	rest := strings.TrimSpace(s[len("bytes "):])
	slashIdx := strings.IndexByte(rest, '/')
	if slashIdx < 0 || strings.IndexByte(rest[slashIdx+1:], '/') >= 0 {
		return 0, 0, 0, fmt.Errorf("malformed Content-Range %q", hdr)
	}
	spanStr := strings.TrimSpace(rest[:slashIdx])
	totalStr := strings.TrimSpace(rest[slashIdx+1:])
	if totalStr == "*" || totalStr == "" {
		return 0, 0, 0, fmt.Errorf("Content-Range %q missing known total length", hdr)
	}
	total, err = strconv.ParseInt(totalStr, 10, 64)
	if err != nil || total < 0 {
		return 0, 0, 0, fmt.Errorf("invalid Content-Range total in %q", hdr)
	}

	dashIdx := strings.IndexByte(spanStr, '-')
	if dashIdx < 0 || strings.IndexByte(spanStr[dashIdx+1:], '-') >= 0 {
		return 0, 0, 0, fmt.Errorf("malformed Content-Range span in %q", hdr)
	}
	start, err = strconv.ParseInt(strings.TrimSpace(spanStr[:dashIdx]), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, 0, fmt.Errorf("invalid Content-Range start in %q", hdr)
	}
	end, err = strconv.ParseInt(strings.TrimSpace(spanStr[dashIdx+1:]), 10, 64)
	if err != nil || end < start {
		return 0, 0, 0, fmt.Errorf("invalid Content-Range end in %q", hdr)
	}
	return start, end, total, nil
}

type httpSegmentReader struct {
	store   *blockStore
	segPath string
	segKey  string
	segURL  string
	size    int64
	ctx     context.Context
	cancel  context.CancelFunc
}

func (r *httpSegmentReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("remotestore: negative offset")
	}
	if off >= r.size {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}

	want := len(p)
	hitEOF := false
	if off+int64(want) > r.size {
		want = int(r.size - off)
		hitEOF = true
	}

	copied := 0
	curOff := off
	for copied < want {
		blockIdx := curOff / r.store.blockSize
		inBlockOff := int(curOff % r.store.blockSize)
		blk, err := r.store.getBlock(r.ctx, r, blockIdx)
		if err != nil {
			return copied, err
		}
		if inBlockOff >= len(blk) {
			return copied, io.ErrUnexpectedEOF
		}
		n := copy(p[copied:want], blk[inBlockOff:])
		copied += n
		curOff += int64(n)
	}

	if hitEOF {
		return copied, io.EOF
	}
	return copied, nil
}

func (r *httpSegmentReader) Close() error {
	r.cancel()
	return nil
}
