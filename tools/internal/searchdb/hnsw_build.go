//go:build !(js && wasm)

package searchdb

import (
	"container/heap"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"sort"

	treedb "github.com/snissn/gomap/TreeDB"
)

type buildCand struct {
	id    uint32
	score int32
}

type buildMaxHeap []buildCand

func (h buildMaxHeap) Len() int { return len(h) }
func (h buildMaxHeap) Less(i, j int) bool {
	if h[i].score != h[j].score {
		return h[i].score > h[j].score
	}
	return h[i].id < h[j].id
}
func (h buildMaxHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *buildMaxHeap) Push(x any)   { *h = append(*h, x.(buildCand)) }
func (h *buildMaxHeap) Pop() any {
	old := *h
	n := len(old)
	v := old[n-1]
	*h = old[:n-1]
	return v
}

type buildMinHeap []buildCand

func (h buildMinHeap) Len() int { return len(h) }
func (h buildMinHeap) Less(i, j int) bool {
	if h[i].score != h[j].score {
		return h[i].score < h[j].score
	}
	return h[i].id > h[j].id
}
func (h buildMinHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *buildMinHeap) Push(x any)   { *h = append(*h, x.(buildCand)) }
func (h *buildMinHeap) Pop() any {
	old := *h
	n := len(old)
	v := old[n-1]
	*h = old[:n-1]
	return v
}

type hnswBuildGraph struct {
	dims       int
	count      int
	m          int
	m0         int
	efConst    int
	blockSize  int
	entryPoint uint32
	maxLevel   int

	docIDs    []uint32
	vecs      []int8 // flat: count * dims
	levels    []uint8
	neighbors [][][]uint32 // neighbors[nodeID][level] = []neighborIDs
	sq4Codes  []byte       // flat: count * sq4CodeSize(dims)

	visited    []uint32
	visitEpoch uint32
}

func dotInt8(a, b []int8) int32 {
	var sum int32
	for i := 0; i < len(a); i++ {
		sum += int32(a[i]) * int32(b[i])
	}
	return sum
}

func (g *hnswBuildGraph) vec(id uint32) []int8 {
	off := int(id) * g.dims
	return g.vecs[off : off+g.dims]
}

func (g *hnswBuildGraph) nextEpoch() uint32 {
	g.visitEpoch++
	if g.visitEpoch == 0 {
		clear(g.visited)
		g.visitEpoch = 1
	}
	return g.visitEpoch
}

func (g *hnswBuildGraph) searchLayer(qvec []int8, ep uint32, ef int, level int) []buildCand {
	epoch := g.nextEpoch()
	g.visited[ep] = epoch

	epScore := dotInt8(qvec, g.vec(ep))
	cands := &buildMaxHeap{{id: ep, score: epScore}}
	results := &buildMinHeap{{id: ep, score: epScore}}
	heap.Init(cands)
	heap.Init(results)

	for cands.Len() > 0 {
		curr := heap.Pop(cands).(buildCand)
		if results.Len() >= ef && curr.score < (*results)[0].score {
			break
		}
		if level >= len(g.neighbors[curr.id]) {
			continue
		}
		for _, nb := range g.neighbors[curr.id][level] {
			if g.visited[nb] == epoch {
				continue
			}
			g.visited[nb] = epoch
			sc := dotInt8(qvec, g.vec(nb))
			if results.Len() < ef || sc > (*results)[0].score {
				c := buildCand{id: nb, score: sc}
				heap.Push(cands, c)
				heap.Push(results, c)
				if results.Len() > ef {
					heap.Pop(results)
				}
			}
		}
	}

	out := make([]buildCand, results.Len())
	copy(out, *results)
	sort.Slice(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].id < out[j].id
	})
	return out
}

// selectNeighborsHeuristic implements Malkov & Yashunin Algorithm 4 with keepPruned=true.
func (g *hnswBuildGraph) selectNeighborsHeuristic(cands []buildCand, maxM int) []uint32 {
	if len(cands) <= maxM {
		out := make([]uint32, len(cands))
		for i, c := range cands {
			out[i] = c.id
		}
		return out
	}

	selected := make([]uint32, 0, maxM)
	discarded := make([]uint32, 0, len(cands))
	for _, c := range cands {
		if len(selected) >= maxM {
			break
		}
		cvec := g.vec(c.id)
		good := true
		for _, s := range selected {
			if dotInt8(cvec, g.vec(s)) >= c.score {
				good = false
				break
			}
		}
		if good {
			selected = append(selected, c.id)
		} else {
			discarded = append(discarded, c.id)
		}
	}
	for i := 0; i < len(discarded) && len(selected) < maxM; i++ {
		selected = append(selected, discarded[i])
	}
	return selected
}

func buildHNSW(docIDs []uint32, vecs []int8, dims int) *hnswBuildGraph {
	n := len(docIDs)
	g := &hnswBuildGraph{
		dims:      dims,
		count:     n,
		m:         hnswDefaultM,
		m0:        hnswDefaultM0,
		efConst:   hnswDefaultEfConstruction,
		blockSize: hnswDefaultBlockSize,
		docIDs:    docIDs,
		vecs:      vecs,
		levels:    make([]uint8, n),
		neighbors: make([][][]uint32, n),
		visited:   make([]uint32, n),
	}
	if n == 0 {
		return g
	}

	// Deterministic seeded RNG for reproducible graph construction.
	rng := rand.New(rand.NewSource(42))
	mL := 1.0 / math.Log(float64(g.m))

	for id := uint32(0); id < uint32(n); id++ {
		u := rng.Float64()
		if u < 1e-12 {
			u = 1e-12
		}
		lvl := int(math.Floor(-math.Log(u) * mL))
		if lvl > 16 {
			lvl = 16
		}
		g.levels[id] = uint8(lvl)
		g.neighbors[id] = make([][]uint32, lvl+1)

		if id == 0 {
			g.entryPoint = 0
			g.maxLevel = lvl
			continue
		}

		qvec := g.vec(id)
		ep := g.entryPoint
		epScore := dotInt8(qvec, g.vec(ep))

		// Greedy descent on upper layers above lvl.
		for lc := g.maxLevel; lc > lvl; lc-- {
			for {
				improved := false
				if lc < len(g.neighbors[ep]) {
					for _, nb := range g.neighbors[ep][lc] {
						sc := dotInt8(qvec, g.vec(nb))
						if sc > epScore {
							ep = nb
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

		topLayer := lvl
		if g.maxLevel < topLayer {
			topLayer = g.maxLevel
		}
		for lc := topLayer; lc >= 0; lc-- {
			cands := g.searchLayer(qvec, ep, g.efConst, lc)
			if len(cands) > 0 {
				ep = cands[0].id
			}
			maxM := g.m
			if lc == 0 {
				maxM = g.m0
			}
			selected := g.selectNeighborsHeuristic(cands, maxM)
			g.neighbors[id][lc] = selected

			for _, nb := range selected {
				nbList := g.neighbors[nb][lc]
				dup := false
				for _, x := range nbList {
					if x == id {
						dup = true
						break
					}
				}
				if dup {
					continue
				}
				nbList = append(nbList, id)
				if len(nbList) > maxM {
					nbVec := g.vec(nb)
					nbCands := make([]buildCand, len(nbList))
					for i, x := range nbList {
						nbCands[i] = buildCand{id: x, score: dotInt8(nbVec, g.vec(x))}
					}
					sort.Slice(nbCands, func(i, j int) bool {
						if nbCands[i].score != nbCands[j].score {
							return nbCands[i].score > nbCands[j].score
						}
						return nbCands[i].id < nbCands[j].id
					})
					nbList = g.selectNeighborsHeuristic(nbCands, maxM)
				}
				g.neighbors[nb][lc] = nbList
			}
		}

		if lvl > g.maxLevel {
			g.entryPoint = id
			g.maxLevel = lvl
		}
	}

	// Precompute SQ4 (u4) codes for all vectors.
	codeSize := sq4CodeSize(dims)
	g.sq4Codes = make([]byte, n*codeSize)
	for i := 0; i < n; i++ {
		quantizeSQ4(g.vec(uint32(i)), g.sq4Codes[i*codeSize:(i+1)*codeSize])
	}
	return g
}

func encodeHNSWUpper(g *hnswBuildGraph) []byte {
	codeSize := sq4CodeSize(g.dims)
	upperIDs := make([]uint32, 0, g.count/g.m+1)
	totalBytes := 8
	for i := 0; i < g.count; i++ {
		lvl := int(g.levels[i])
		if lvl < 1 {
			continue
		}
		upperIDs = append(upperIDs, uint32(i))
		totalBytes += 9 + codeSize
		for lc := 1; lc <= lvl; lc++ {
			totalBytes += 2 + 4*len(g.neighbors[i][lc])
		}
	}

	buf := make([]byte, 0, totalBytes)
	buf = append(buf, hnswUpperMagic...)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(upperIDs)))
	for _, id := range upperIDs {
		lvl := g.levels[id]
		buf = binary.LittleEndian.AppendUint32(buf, id)
		buf = binary.LittleEndian.AppendUint32(buf, g.docIDs[id])
		buf = append(buf, lvl)
		off := int(id) * codeSize
		buf = append(buf, g.sq4Codes[off:off+codeSize]...)
		for lc := 1; lc <= int(lvl); lc++ {
			nbrs := g.neighbors[id][lc]
			buf = binary.LittleEndian.AppendUint16(buf, uint16(len(nbrs)))
			for _, nb := range nbrs {
				buf = binary.LittleEndian.AppendUint32(buf, nb)
			}
		}
	}
	return buf
}

func encodeHNSWBlock(g *hnswBuildGraph, blockID uint32) []byte {
	codeSize := sq4CodeSize(g.dims)
	startID := int(blockID) * g.blockSize
	endID := startID + g.blockSize
	if endID > g.count {
		endID = g.count
	}
	n := endID - startID

	totalBytes := 10
	for id := startID; id < endID; id++ {
		totalBytes += 4 + codeSize + 2 + 4*len(g.neighbors[id][0])
	}

	buf := make([]byte, 0, totalBytes)
	buf = append(buf, hnswBlockMagic...)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(startID))
	buf = binary.LittleEndian.AppendUint16(buf, uint16(n))
	for id := startID; id < endID; id++ {
		buf = binary.LittleEndian.AppendUint32(buf, g.docIDs[id])
		off := id * codeSize
		buf = append(buf, g.sq4Codes[off:off+codeSize]...)
		nbrs := g.neighbors[id][0]
		buf = binary.LittleEndian.AppendUint16(buf, uint16(len(nbrs)))
		for _, nb := range nbrs {
			buf = binary.LittleEndian.AppendUint32(buf, nb)
		}
	}
	return buf
}

// writeHNSWToDB builds the SQ4 HNSW index over (docIDs, vecs) and persists
// vec:hnsw:upper, vec:hnsw:blk:<uint32be>, and vec:hnsw:meta into db.
func writeHNSWToDB(db *treedb.DB, docIDs []uint32, vecs []int8, dims, chunkSize int) (*HNSWMeta, error) {
	if len(docIDs) == 0 || dims <= 0 {
		return nil, nil
	}
	g := buildHNSW(docIDs, vecs, dims)

	batch := db.NewBatch()
	inBatch := 0
	const maxBatch = 256
	flush := func() error {
		if inBatch == 0 {
			return nil
		}
		if err := batch.Write(); err != nil {
			return err
		}
		if err := batch.Close(); err != nil {
			return err
		}
		batch = db.NewBatch()
		inBatch = 0
		return nil
	}

	upperBytes := encodeHNSWUpper(g)
	if err := batch.Set(KeyVecHNSWUpper, upperBytes); err != nil {
		_ = batch.Close()
		return nil, fmt.Errorf("set vec:hnsw:upper: %w", err)
	}
	inBatch++

	numBlocks := (g.count + g.blockSize - 1) / g.blockSize
	for bid := uint32(0); bid < uint32(numBlocks); bid++ {
		blkBytes := encodeHNSWBlock(g, bid)
		if err := batch.Set(KeyVecHNSWBlock(bid), blkBytes); err != nil {
			_ = batch.Close()
			return nil, fmt.Errorf("set vec:hnsw:blk:%d: %w", bid, err)
		}
		inBatch++
		if inBatch >= maxBatch {
			if err := flush(); err != nil {
				return nil, err
			}
		}
	}

	meta := &HNSWMeta{
		Dims:       g.dims,
		Count:      g.count,
		EntryPoint: g.entryPoint,
		MaxLevel:   g.maxLevel,
		M:          g.m,
		M0:         g.m0,
		BlockSize:  g.blockSize,
		ChunkSize:  chunkSize,
	}
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		_ = batch.Close()
		return nil, err
	}
	if err := batch.Set(KeyVecHNSWMeta, metaBytes); err != nil {
		_ = batch.Close()
		return nil, fmt.Errorf("set vec:hnsw:meta: %w", err)
	}
	inBatch++

	if err := flush(); err != nil {
		return nil, err
	}
	if err := batch.Close(); err != nil {
		return nil, err
	}
	return meta, nil
}
