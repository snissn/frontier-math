package searchdb

import (
	"container/heap"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"sync/atomic"
)

const (
	hnswDefaultM              = 12
	hnswDefaultM0             = 24
	hnswDefaultEfConstruction = 48
	hnswDefaultEfSearch       = 64
	hnswDefaultBlockSize      = 256
	hnswParallelGetWorkers    = 16

	hnswUpperMagic = "HNUP"
	hnswBlockMagic = "HNBL"
)

var (
	KeyVecHNSWMeta  = []byte("vec:hnsw:meta")
	KeyVecHNSWUpper = []byte("vec:hnsw:upper")
)

// KeyVecHNSWBlock returns the TreeDB key for layer-0 HNSW block blockID.
func KeyVecHNSWBlock(blockID uint32) []byte {
	var b [len("vec:hnsw:blk:") + 4]byte
	copy(b[:], "vec:hnsw:blk:")
	binary.BigEndian.PutUint32(b[len("vec:hnsw:blk:"):], blockID)
	return b[:]
}

// HNSWMeta describes the persisted TreeDB-native SQ4 HNSW index.
type HNSWMeta struct {
	Dims       int    `json:"dims"`
	Count      int    `json:"count"`
	EntryPoint uint32 `json:"entryPoint"`
	MaxLevel   int    `json:"maxLevel"`
	M          int    `json:"m"`
	M0         int    `json:"m0"`
	BlockSize  int    `json:"blockSize"`
	ChunkSize  int    `json:"chunkSize"`
}

// sq4CodeSize returns the encoded byte length of one SQ4 (u4) vector:
// 4B min (float32le) + 4B scale (float32le) + ceil(dims/2) packed nibbles.
func sq4CodeSize(dims int) int {
	return 8 + (dims+1)/2
}

// quantizeSQ4 encodes an int8 vector into dst using per-vector affine SQ4 (u4)
// quantization with 2 dimensions packed per byte (low nibble = even dim,
// high nibble = odd dim). len(dst) must be >= sq4CodeSize(len(src)).
func quantizeSQ4(src []int8, dst []byte) {
	dims := len(src)
	if dims == 0 {
		return
	}
	minV := src[0]
	maxV := src[0]
	for i := 1; i < dims; i++ {
		v := src[i]
		if v < minV {
			minV = v
		}
		if v > maxV {
			maxV = v
		}
	}
	minF := float32(minV)
	span := float32(maxV) - minF
	var scale, invScale float32
	if span > 0 {
		scale = span / 15.0
		invScale = 15.0 / span
	}
	binary.LittleEndian.PutUint32(dst[0:4], math.Float32bits(minF))
	binary.LittleEndian.PutUint32(dst[4:8], math.Float32bits(scale))

	packed := dst[8:]
	pairs := dims / 2
	if span == 0 {
		for i := 0; i < (dims+1)/2; i++ {
			packed[i] = 0
		}
		return
	}
	for i := 0; i < pairs; i++ {
		lo := int((float32(src[2*i])-minF)*invScale + 0.5)
		if lo < 0 {
			lo = 0
		} else if lo > 15 {
			lo = 15
		}
		hi := int((float32(src[2*i+1])-minF)*invScale + 0.5)
		if hi < 0 {
			hi = 0
		} else if hi > 15 {
			hi = 15
		}
		packed[i] = byte(lo | (hi << 4))
	}
	if dims&1 == 1 {
		lo := int((float32(src[dims-1])-minF)*invScale + 0.5)
		if lo < 0 {
			lo = 0
		} else if lo > 15 {
			lo = 15
		}
		packed[pairs] = byte(lo)
	}
}

// dotSQ4 computes dot(q, dequant(code)) = min*qSum + scale*dot(q, u4)
// with zero heap allocations.
func dotSQ4(q []float32, qSum float32, code []byte, dims int) float32 {
	minF := math.Float32frombits(binary.LittleEndian.Uint32(code[0:4]))
	scale := math.Float32frombits(binary.LittleEndian.Uint32(code[4:8]))
	if scale == 0 {
		return minF * qSum
	}
	packed := code[8:]
	pairs := dims / 2
	var acc float32
	for i := 0; i < pairs; i++ {
		b := packed[i]
		acc += q[2*i]*float32(b&0x0F) + q[2*i+1]*float32(b>>4)
	}
	if dims&1 == 1 {
		acc += q[dims-1] * float32(packed[pairs]&0x0F)
	}
	return minF*qSum + scale*acc
}

func int8ToFloat32Query(qvec []int8) ([]float32, float32) {
	qf := make([]float32, len(qvec))
	var qSum float32
	for i, v := range qvec {
		fv := float32(v)
		qf[i] = fv
		qSum += fv
	}
	return qf, qSum
}

// hnswUpperNode stores an upper-layer node (level >= 1) in RAM.
type hnswUpperNode struct {
	nodeID    uint32
	docID     uint32
	level     uint8
	code      []byte
	neighbors [][]uint32 // index lvl-1 holds neighbors at layer lvl (1..level)
}

type hnswUpperGraph struct {
	nodes map[uint32]*hnswUpperNode
}

// hnswBlock stores up to blockSize consecutive layer-0 nodes in compact flat slices.
type hnswBlock struct {
	startID      uint32
	count        int
	codeSize     int
	docIDs       []uint32
	codes        []byte
	neighborOffs []uint32
	neighbors    []uint32
}

func (b *hnswBlock) code(slot int) []byte {
	off := slot * b.codeSize
	return b.codes[off : off+b.codeSize]
}

func (b *hnswBlock) nbrs(slot int) []uint32 {
	return b.neighbors[b.neighborOffs[slot]:b.neighborOffs[slot+1]]
}

// hnswState holds lazy-loaded HNSW metadata, upper graph, and block/chunk caches.
// Attached via VectorMeta so Engine requires no struct changes.
type hnswState struct {
	mu            sync.RWMutex
	checked       bool
	meta          *HNSWMeta
	upper         *hnswUpperGraph
	hnswBlocks    map[uint32]*hnswBlock
	vecChunkCache map[uint32]*vecDocChunk
	blocksFetched atomic.Uint64
}

func newHNSWState() *hnswState {
	return &hnswState{
		hnswBlocks:    make(map[uint32]*hnswBlock),
		vecChunkCache: make(map[uint32]*vecDocChunk),
	}
}

func decodeHNSWUpper(raw []byte, dims int) (*hnswUpperGraph, error) {
	if len(raw) == 0 {
		return &hnswUpperGraph{nodes: make(map[uint32]*hnswUpperNode)}, nil
	}
	if len(raw) < 8 || string(raw[0:4]) != hnswUpperMagic {
		return nil, errors.New("invalid vec:hnsw:upper header")
	}
	nodeCount := int(binary.LittleEndian.Uint32(raw[4:8]))
	codeSize := sq4CodeSize(dims)
	nodes := make(map[uint32]*hnswUpperNode, nodeCount)
	off := 8
	for i := 0; i < nodeCount; i++ {
		if off+9+codeSize > len(raw) {
			return nil, fmt.Errorf("truncated vec:hnsw:upper at node %d", i)
		}
		nodeID := binary.LittleEndian.Uint32(raw[off : off+4])
		docID := binary.LittleEndian.Uint32(raw[off+4 : off+8])
		level := raw[off+8]
		off += 9
		code := make([]byte, codeSize)
		copy(code, raw[off:off+codeSize])
		off += codeSize

		nbrs := make([][]uint32, int(level))
		for lvl := 0; lvl < int(level); lvl++ {
			if off+2 > len(raw) {
				return nil, fmt.Errorf("truncated vec:hnsw:upper degree at node %d lvl %d", i, lvl+1)
			}
			deg := int(binary.LittleEndian.Uint16(raw[off : off+2]))
			off += 2
			if off+deg*4 > len(raw) {
				return nil, fmt.Errorf("truncated vec:hnsw:upper neighbors at node %d lvl %d", i, lvl+1)
			}
			list := make([]uint32, deg)
			for j := 0; j < deg; j++ {
				list[j] = binary.LittleEndian.Uint32(raw[off : off+4])
				off += 4
			}
			nbrs[lvl] = list
		}
		nodes[nodeID] = &hnswUpperNode{
			nodeID:    nodeID,
			docID:     docID,
			level:     level,
			code:      code,
			neighbors: nbrs,
		}
	}
	return &hnswUpperGraph{nodes: nodes}, nil
}

func decodeHNSWBlock(raw []byte, dims int) (*hnswBlock, error) {
	if len(raw) < 10 || string(raw[0:4]) != hnswBlockMagic {
		return nil, errors.New("invalid vec:hnsw:blk header")
	}
	startID := binary.LittleEndian.Uint32(raw[4:8])
	count := int(binary.LittleEndian.Uint16(raw[8:10]))
	codeSize := sq4CodeSize(dims)

	docIDs := make([]uint32, count)
	codes := make([]byte, count*codeSize)
	offs := make([]uint32, count+1)
	neighbors := make([]uint32, 0, count*hnswDefaultM0/2)

	off := 10
	for i := 0; i < count; i++ {
		if off+4+codeSize+2 > len(raw) {
			return nil, fmt.Errorf("truncated vec:hnsw:blk at slot %d", i)
		}
		docIDs[i] = binary.LittleEndian.Uint32(raw[off : off+4])
		off += 4
		copy(codes[i*codeSize:(i+1)*codeSize], raw[off:off+codeSize])
		off += codeSize
		deg := int(binary.LittleEndian.Uint16(raw[off : off+2]))
		off += 2
		if off+deg*4 > len(raw) {
			return nil, fmt.Errorf("truncated vec:hnsw:blk neighbors at slot %d", i)
		}
		offs[i] = uint32(len(neighbors))
		for j := 0; j < deg; j++ {
			neighbors = append(neighbors, binary.LittleEndian.Uint32(raw[off:off+4]))
			off += 4
		}
	}
	offs[count] = uint32(len(neighbors))
	return &hnswBlock{
		startID:      startID,
		count:        count,
		codeSize:     codeSize,
		docIDs:       docIDs,
		codes:        codes,
		neighborOffs: offs,
		neighbors:    neighbors,
	}, nil
}

// parallelGetKeys fetches multiple TreeDB keys concurrently using a bounded
// worker pool so remote/range-backed reads overlap without waiting on perf-io.
func (e *Engine) parallelGetKeys(keys [][]byte) ([][]byte, error) {
	n := len(keys)
	if n == 0 {
		return nil, nil
	}
	if n == 1 {
		v, err := e.db.Get(keys[0])
		if err != nil {
			return nil, err
		}
		return [][]byte{v}, nil
	}
	results := make([][]byte, n)
	workers := hnswParallelGetWorkers
	if n < workers {
		workers = n
	}

	var nextIdx atomic.Int64
	var errMu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				idx := int(nextIdx.Add(1) - 1)
				if idx >= n {
					return
				}
				errMu.Lock()
				failed := firstErr != nil
				errMu.Unlock()
				if failed {
					return
				}
				v, err := e.db.Get(keys[idx])
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
					return
				}
				results[idx] = v
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return results, nil
}

// ensureHNSW loads vec:hnsw:meta and vec:hnsw:upper once and caches them on st.
// If vec:hnsw:meta is absent, returns (nil, nil, nil) so callers fall back cleanly.
func (e *Engine) ensureHNSW(st *hnswState) (*HNSWMeta, *hnswUpperGraph, error) {
	st.mu.RLock()
	if st.checked {
		meta, upper := st.meta, st.upper
		st.mu.RUnlock()
		return meta, upper, nil
	}
	st.mu.RUnlock()

	st.mu.Lock()
	defer st.mu.Unlock()
	if st.checked {
		return st.meta, st.upper, nil
	}
	raw, err := e.db.Get(KeyVecHNSWMeta)
	if err != nil {
		return nil, nil, err
	}
	if len(raw) == 0 {
		st.checked = true
		return nil, nil, nil
	}
	var meta HNSWMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, nil, err
	}
	if meta.Dims <= 0 || meta.Count <= 0 || meta.BlockSize <= 0 || meta.ChunkSize <= 0 {
		st.checked = true
		return nil, nil, nil
	}

	upperRaw, err := e.db.Get(KeyVecHNSWUpper)
	if err != nil {
		return nil, nil, err
	}
	upper, err := decodeHNSWUpper(upperRaw, meta.Dims)
	if err != nil {
		return nil, nil, err
	}
	st.meta = &meta
	st.upper = upper
	st.checked = true
	return st.meta, st.upper, nil
}

// fetchHNSWBlocks ensures all requested blockIDs are loaded and cached in st.hnswBlocks.
func (e *Engine) fetchHNSWBlocks(st *hnswState, dims int, blockIDs []uint32) error {
	if len(blockIDs) == 0 {
		return nil
	}
	var missing []uint32
	st.mu.RLock()
	for _, bid := range blockIDs {
		if _, ok := st.hnswBlocks[bid]; !ok {
			missing = append(missing, bid)
		}
	}
	st.mu.RUnlock()
	if len(missing) == 0 {
		return nil
	}

	// Deduplicate missing block IDs while preserving order.
	if len(missing) > 1 {
		seen := make(map[uint32]struct{}, len(missing))
		uniq := missing[:0]
		for _, bid := range missing {
			if _, ok := seen[bid]; !ok {
				seen[bid] = struct{}{}
				uniq = append(uniq, bid)
			}
		}
		missing = uniq
	}

	keys := make([][]byte, len(missing))
	for i, bid := range missing {
		keys[i] = KeyVecHNSWBlock(bid)
	}
	vals, err := e.parallelGetKeys(keys)
	if err != nil {
		return err
	}

	decoded := make([]*hnswBlock, len(missing))
	for i, raw := range vals {
		if len(raw) == 0 {
			return fmt.Errorf("missing vec:hnsw:blk:%d", missing[i])
		}
		blk, err := decodeHNSWBlock(raw, dims)
		if err != nil {
			return fmt.Errorf("decode vec:hnsw:blk:%d: %w", missing[i], err)
		}
		decoded[i] = blk
	}

	st.mu.Lock()
	var newlyAdded uint64
	for i, bid := range missing {
		if _, exists := st.hnswBlocks[bid]; !exists {
			st.hnswBlocks[bid] = decoded[i]
			newlyAdded++
		}
	}
	st.mu.Unlock()
	if newlyAdded > 0 {
		st.blocksFetched.Add(newlyAdded)
	}
	return nil
}

// fetchVecChunks ensures all requested vec:chunk:<cid> blocks are cached in st.vecChunkCache.
func (e *Engine) fetchVecChunks(st *hnswState, dims int, chunkIDs []uint32) error {
	if len(chunkIDs) == 0 {
		return nil
	}
	var missing []uint32
	st.mu.RLock()
	for _, cid := range chunkIDs {
		if _, ok := st.vecChunkCache[cid]; !ok {
			missing = append(missing, cid)
		}
	}
	st.mu.RUnlock()
	if len(missing) == 0 {
		return nil
	}

	if len(missing) > 1 {
		seen := make(map[uint32]struct{}, len(missing))
		uniq := missing[:0]
		for _, cid := range missing {
			if _, ok := seen[cid]; !ok {
				seen[cid] = struct{}{}
				uniq = append(uniq, cid)
			}
		}
		missing = uniq
	}

	keys := make([][]byte, len(missing))
	for i, cid := range missing {
		keys[i] = KeyVecChunk(cid)
	}
	vals, err := e.parallelGetKeys(keys)
	if err != nil {
		return err
	}

	decoded := make([]*vecDocChunk, len(missing))
	for i, raw := range vals {
		if len(raw) == 0 {
			continue
		}
		ch := decodeVecDocChunk(raw, dims)
		if ch != nil {
			decoded[i] = ch
		}
	}

	st.mu.Lock()
	for i, cid := range missing {
		if decoded[i] != nil {
			st.vecChunkCache[cid] = decoded[i]
		}
	}
	st.mu.Unlock()
	return nil
}

// hnswCandidate is used in both max-heap (frontier) and min-heap (top-ef beam).
type hnswCandidate struct {
	nodeID uint32
	docID  uint32
	score  float32
}

type maxCandHeap []hnswCandidate

func (h maxCandHeap) Len() int { return len(h) }
func (h maxCandHeap) Less(i, j int) bool {
	if h[i].score != h[j].score {
		return h[i].score > h[j].score
	}
	return h[i].nodeID < h[j].nodeID
}
func (h maxCandHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *maxCandHeap) Push(x any)   { *h = append(*h, x.(hnswCandidate)) }
func (h *maxCandHeap) Pop() any {
	old := *h
	n := len(old)
	v := old[n-1]
	*h = old[:n-1]
	return v
}

type minCandHeap []hnswCandidate

func (h minCandHeap) Len() int { return len(h) }
func (h minCandHeap) Less(i, j int) bool {
	if h[i].score != h[j].score {
		return h[i].score < h[j].score
	}
	return h[i].nodeID > h[j].nodeID
}
func (h minCandHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *minCandHeap) Push(x any)   { *h = append(*h, x.(hnswCandidate)) }
func (h *minCandHeap) Pop() any {
	old := *h
	n := len(old)
	v := old[n-1]
	*h = old[:n-1]
	return v
}

// hnswSearch performs greedy upper-layer descent in RAM, parallel-prefetched
// layer-0 SQ4 beam search, and exact int8 rerank over the top candidates.
func (e *Engine) hnswSearch(
	st *hnswState,
	meta *HNSWMeta,
	upper *hnswUpperGraph,
	qvec []int8,
	allowedSet map[uint32]struct{},
	topK int,
) ([]vecScore, error) {
	if topK <= 0 || meta.Count == 0 {
		return nil, nil
	}
	dims := meta.Dims
	blockSize := uint32(meta.BlockSize)
	chunkSize := uint32(meta.ChunkSize)
	qf, qSum := int8ToFloat32Query(qvec)

	// 1. Greedy descent through upper layers (0 remote fetches).
	ep := meta.EntryPoint
	if meta.MaxLevel >= 1 && upper != nil {
		if epNode := upper.nodes[ep]; epNode != nil {
			epScore := dotSQ4(qf, qSum, epNode.code, dims)
			for lvl := meta.MaxLevel; lvl >= 1; lvl-- {
				for {
					improved := false
					if int(epNode.level) >= lvl {
						for _, nb := range epNode.neighbors[lvl-1] {
							nbNode := upper.nodes[nb]
							if nbNode == nil {
								continue
							}
							sc := dotSQ4(qf, qSum, nbNode.code, dims)
							if sc > epScore {
								ep = nb
								epNode = nbNode
								epScore = sc
								improved = true
							}
						}
					}
					if !improved {
						break
					}
				}
			}
		}
	}

	// 2. Layer-0 beam search with parallel block prefetching.
	efSearch := hnswDefaultEfSearch
	if topK > efSearch {
		efSearch = topK
	}
	rerankK := topK * 3
	if rerankK < 64 {
		rerankK = 64
	}
	if allowedSet != nil {
		// Expand search beam when filtering so selective filters still achieve high recall.
		if efSearch < topK*6 {
			efSearch = topK * 6
		}
		if efSearch < 256 {
			efSearch = 256
		}
		if rerankK < efSearch {
			rerankK = efSearch
		}
	}
	if efSearch > meta.Count {
		efSearch = meta.Count
	}

	// Fetch entry point's layer-0 block.
	epBid := ep / blockSize
	if err := e.fetchHNSWBlocks(st, dims, []uint32{epBid}); err != nil {
		return nil, err
	}

	visited := make([]uint64, (meta.Count+63)/64)
	markVisited := func(id uint32) bool {
		idx := id >> 6
		mask := uint64(1) << (id & 63)
		if visited[idx]&mask != 0 {
			return false
		}
		visited[idx] |= mask
		return true
	}

	st.mu.RLock()
	epBlk := st.hnswBlocks[epBid]
	st.mu.RUnlock()
	if epBlk == nil {
		return nil, fmt.Errorf("missing hnsw block %d for entry point %d", epBid, ep)
	}
	epSlot := int(ep - epBlk.startID)
	epScore := dotSQ4(qf, qSum, epBlk.code(epSlot), dims)
	epDocID := epBlk.docIDs[epSlot]
	markVisited(ep)

	cands := &maxCandHeap{{nodeID: ep, docID: epDocID, score: epScore}}
	results := &minCandHeap{{nodeID: ep, docID: epDocID, score: epScore}}
	heap.Init(cands)
	heap.Init(results)

	unvisitedNbrs := make([]uint32, 0, hnswDefaultM0)
	neededBids := make([]uint32, 0, hnswDefaultM0)

	for cands.Len() > 0 {
		curr := heap.Pop(cands).(hnswCandidate)
		if results.Len() >= efSearch && curr.score < (*results)[0].score {
			break
		}

		cbid := curr.nodeID / blockSize
		st.mu.RLock()
		cblk := st.hnswBlocks[cbid]
		st.mu.RUnlock()
		if cblk == nil {
			continue
		}
		cslot := int(curr.nodeID - cblk.startID)
		nbrs := cblk.nbrs(cslot)

		unvisitedNbrs = unvisitedNbrs[:0]
		neededBids = neededBids[:0]
		for _, nb := range nbrs {
			if int(nb) >= meta.Count {
				continue
			}
			if !markVisited(nb) {
				continue
			}
			unvisitedNbrs = append(unvisitedNbrs, nb)
			neededBids = append(neededBids, nb/blockSize)
		}
		if len(unvisitedNbrs) == 0 {
			continue
		}

		if err := e.fetchHNSWBlocks(st, dims, neededBids); err != nil {
			return nil, err
		}

		st.mu.RLock()
		for _, nb := range unvisitedNbrs {
			nbid := nb / blockSize
			nblk := st.hnswBlocks[nbid]
			if nblk == nil {
				continue
			}
			nslot := int(nb - nblk.startID)
			if nslot < 0 || nslot >= nblk.count {
				continue
			}
			sc := dotSQ4(qf, qSum, nblk.code(nslot), dims)
			if results.Len() < efSearch || sc > (*results)[0].score {
				cand := hnswCandidate{nodeID: nb, docID: nblk.docIDs[nslot], score: sc}
				heap.Push(cands, cand)
				heap.Push(results, cand)
				if results.Len() > efSearch {
					heap.Pop(results)
				}
			}
		}
		st.mu.RUnlock()
	}

	// 3. Sort beam candidates descending by SQ4 score and select rerankK.
	beam := make([]hnswCandidate, results.Len())
	copy(beam, *results)
	sort.Slice(beam, func(i, j int) bool {
		if beam[i].score != beam[j].score {
			return beam[i].score > beam[j].score
		}
		return beam[i].nodeID < beam[j].nodeID
	})

	rerank := make([]hnswCandidate, 0, min(len(beam), rerankK))
	for _, c := range beam {
		if allowedSet != nil {
			if _, ok := allowedSet[c.docID]; !ok {
				continue
			}
		}
		rerank = append(rerank, c)
		if len(rerank) >= rerankK {
			break
		}
	}
	if len(rerank) == 0 {
		return nil, nil
	}

	// 4. Parallel-fetch ONLY the distinct vec:chunk:<cid> blocks needed for exact int8 rerank.
	chunkIDs := make([]uint32, 0, len(rerank))
	for _, c := range rerank {
		chunkIDs = append(chunkIDs, c.nodeID/chunkSize)
	}
	if err := e.fetchVecChunks(st, dims, chunkIDs); err != nil {
		return nil, err
	}

	scored := make([]vecScore, 0, len(rerank))
	st.mu.RLock()
	for _, c := range rerank {
		cid := c.nodeID / chunkSize
		slot := int(c.nodeID % chunkSize)
		ch := st.vecChunkCache[cid]
		if ch == nil || slot >= len(ch.ids) {
			continue
		}
		id := ch.ids[slot]
		if allowedSet != nil {
			if _, ok := allowedSet[id]; !ok {
				continue
			}
		}
		base := slot * dims
		var dot int32
		for d := 0; d < dims; d++ {
			dot += int32(ch.vecs[base+d]) * int32(qvec[d])
		}
		if dot >= vecMinDot {
			scored = append(scored, vecScore{id: id, score: float32(dot) / 16129.0})
		}
	}
	st.mu.RUnlock()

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
