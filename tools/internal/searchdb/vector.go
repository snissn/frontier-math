package searchdb

import (
	"encoding/binary"
	"encoding/json"
	"math"
	"sort"
	"strings"
)

const (
	KeyVecMetaPrefix = "vec:meta"
	vecChunkSize     = 2048
	vecMinDot        = 2200 // ~0.136 cosine threshold (127*127 = 16129)
)

var KeyVecMeta = []byte("vec:meta")

func KeyVecTok(tok string) []byte {
	return []byte("vec:tok:" + tok)
}

func KeyVecChunk(chunkID uint32) []byte {
	var b [len("vec:chunk:") + 4]byte
	copy(b[:], "vec:chunk:")
	binary.BigEndian.PutUint32(b[len("vec:chunk:"):], chunkID)
	return b[:]
}

// VectorMeta describes the TreeDB-native int8 static embedding index.
type VectorMeta struct {
	Model     string `json:"model"`
	Dims      int    `json:"dims"`
	Count     int    `json:"count"`
	ChunkSize int    `json:"chunk_size"`
	Chunks    int    `json:"chunks"`

	hnsw *hnswState // lazy-loaded HNSW metadata, upper graph, and layer-0 block cache
}

type vecDocChunk struct {
	ids  []uint32
	vecs []int8 // len == len(ids) * dims
}

type vecScore struct {
	id    uint32
	score float32
}

func decodeVecDocChunk(cb []byte, dims int) *vecDocChunk {
	recSize := 4 + dims
	if dims <= 0 || len(cb) == 0 || len(cb)%recSize != 0 {
		return nil
	}
	n := len(cb) / recSize
	ids := make([]uint32, n)
	vecs := make([]int8, n*dims)
	for i := 0; i < n; i++ {
		off := i * recSize
		ids[i] = binary.LittleEndian.Uint32(cb[off : off+4])
		voff := i * dims
		for d := 0; d < dims; d++ {
			vecs[voff+d] = int8(cb[off+4+d])
		}
	}
	return &vecDocChunk{ids: ids, vecs: vecs}
}

func (e *Engine) ensureVecMeta() (*VectorMeta, error) {
	e.mu.RLock()
	if e.vecMeta != nil {
		meta := e.vecMeta
		e.mu.RUnlock()
		return meta, nil
	}
	if e.vecChecked {
		e.mu.RUnlock()
		return nil, nil
	}
	e.mu.RUnlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.vecMeta != nil {
		return e.vecMeta, nil
	}
	if e.vecChecked {
		return nil, nil
	}
	raw, err := e.db.Get(KeyVecMeta)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		e.vecChecked = true
		return nil, nil
	}
	var meta VectorMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, err
	}
	if meta.Dims <= 0 || meta.Count <= 0 || meta.Chunks <= 0 {
		e.vecChecked = true
		return nil, nil
	}
	meta.hnsw = newHNSWState()
	e.vecMeta = &meta
	return e.vecMeta, nil
}

func (e *Engine) ensureVectors() (*VectorMeta, []vecDocChunk, error) {
	e.mu.RLock()
	if e.vecChecked {
		meta, chunks := e.vecMeta, e.vecChunks
		e.mu.RUnlock()
		return meta, chunks, nil
	}
	e.mu.RUnlock()

	meta, err := e.ensureVecMeta()
	if err != nil || meta == nil {
		return nil, nil, err
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.vecChecked {
		return e.vecMeta, e.vecChunks, nil
	}

	chunks := make([]vecDocChunk, 0, meta.Chunks)
	for cid := uint32(0); cid < uint32(meta.Chunks); cid++ {
		cb, err := e.db.Get(KeyVecChunk(cid))
		if err != nil {
			return nil, nil, err
		}
		ch := decodeVecDocChunk(cb, meta.Dims)
		if ch == nil {
			continue
		}
		chunks = append(chunks, *ch)
	}
	e.vecChunks = chunks
	e.vecChecked = true
	return e.vecMeta, e.vecChunks, nil
}

// embedQuery computes an L2-normalized int8 query vector by looking up each
// query token's static Potion-8M embedding directly in TreeDB (`vec:tok:<word>`).
func (e *Engine) embedQuery(terms []string, dims int) ([]int8, bool) {
	if len(terms) == 0 || dims <= 0 {
		return nil, false
	}
	acc := make([]float64, dims)
	hits := 0
	for _, t := range terms {
		w := strings.ToLower(strings.TrimSpace(t))
		if w == "" {
			continue
		}
		raw, err := e.db.Get(KeyVecTok(w))
		if err != nil || len(raw) != dims {
			// Try simple singular/stem fallback (trailing 's')
			if len(w) > 3 && strings.HasSuffix(w, "s") {
				raw, err = e.db.Get(KeyVecTok(w[:len(w)-1]))
			}
		}
		if err != nil || len(raw) != dims {
			continue
		}
		for d := 0; d < dims; d++ {
			acc[d] += float64(int8(raw[d]))
		}
		hits++
	}
	if hits == 0 {
		return nil, false
	}
	var normSq float64
	for d := 0; d < dims; d++ {
		normSq += acc[d] * acc[d]
	}
	if normSq == 0 {
		return nil, false
	}
	invNorm := 127.0 / math.Sqrt(normSq)
	out := make([]int8, dims)
	for d := 0; d < dims; d++ {
		v := math.Round(acc[d] * invNorm)
		if v > 127 {
			v = 127
		} else if v < -127 {
			v = -127
		}
		out[d] = int8(v)
	}
	return out, true
}

// vectorSearch returns the top-K docIDs by cosine similarity against qvec,
// optionally restricted to allowedSet (nil means unrestricted). Uses HNSW inline
// SQ4 scoring when vec:hnsw:meta is present (zero vec:chunk:* reads), and falls
// back cleanly to full vec:chunk:* scanning on older packs.
func (e *Engine) vectorSearch(terms []string, allowedSet map[uint32]struct{}, topK int) ([]vecScore, error) {
	vmeta, err := e.ensureVecMeta()
	if err != nil || vmeta == nil {
		return nil, err
	}
	qvec, ok := e.embedQuery(terms, vmeta.Dims)
	if !ok {
		return nil, nil
	}
	return e.vectorSearchByVec(vmeta, qvec, allowedSet, topK)
}

func (e *Engine) vectorSearchByVec(vmeta *VectorMeta, qvec []int8, allowedSet map[uint32]struct{}, topK int) ([]vecScore, error) {
	if vmeta.hnsw != nil {
		hmeta, upper, err := e.ensureHNSW(vmeta.hnsw)
		if err != nil {
			return nil, err
		}
		if hmeta != nil {
			return e.hnswSearch(vmeta.hnsw, hmeta, upper, qvec, allowedSet, topK)
		}
	}
	return e.vectorSearchBruteForce(qvec, allowedSet, topK)
}

func (e *Engine) vectorSearchBruteForce(qvec []int8, allowedSet map[uint32]struct{}, topK int) ([]vecScore, error) {
	meta, chunks, err := e.ensureVectors()
	if err != nil || meta == nil || len(chunks) == 0 {
		return nil, err
	}
	dims := meta.Dims
	scored := make([]vecScore, 0, topK*2)

	for ci := range chunks {
		ids := chunks[ci].ids
		vecs := chunks[ci].vecs
		for i, id := range ids {
			if allowedSet != nil {
				if _, ok := allowedSet[id]; !ok {
					continue
				}
			}
			base := i * dims
			var dot int32
			for d := 0; d < dims; d++ {
				dot += int32(vecs[base+d]) * int32(qvec[d])
			}
			if dot >= vecMinDot {
				scored = append(scored, vecScore{id: id, score: float32(dot) / 16129.0})
			}
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].id < scored[j].id
	})
	if len(scored) > topK {
		scored = scored[:topK]
	}
	return scored, nil
}
