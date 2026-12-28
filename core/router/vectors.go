package router

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sync/atomic"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
	"github.com/sahil0017/aurex/internal/simd"
)

// Embeddings are stored as a log ordered by when they were given. Entries are never
// changed, and a later one for the same content replaces it. So a copy in memory
// needs only the entries after its last to be current, and can also serve a
// transaction that began earlier, which ignores entries later than it can see.

// content is a claim's text. Versions of a claim with the same text share it.
type content struct {
	id   string
	text uint64
}

type vector struct {
	seq     uint64
	id      string    // of the claim
	unit    []float32 // scaled to length 1
	earlier int       // the entry this replaces, or -1
}

type vectors struct {
	room    *room
	made    int // changes when all embeddings are removed
	bytes   int
	last    uint64 // every entry up to here is in memory
	full    bool   // no more fit
	all     []vector
	byClaim map[content]int // latest entry
	grouped grouping
}

// room is how much memory embeddings may take, in all the routers that share it.
type room struct {
	limit int64
	used  atomic.Int64
}

func (r *room) take(n int) bool {
	if r.used.Add(int64(n)) <= r.limit {
		return true
	}
	r.used.Add(-int64(n))
	return false
}

func newVectors(r *room, made int) *vectors {
	return &vectors{room: r, made: made, byClaim: map[content]int{}}
}

const (
	vectorSize = "embedding size"
	vectorMade = "embeddings cleared" // how many times
)

// ClearVectors removes all embeddings, so that others, of any size, can take their place.
func ClearVectors(tx *engine.Tx) error {
	if err := tx.DropCollection(kv.Vectors); err != nil {
		return err
	}
	if _, err := tx.CreateCollection(kv.Vectors); err != nil {
		return err
	}
	c, err := tx.Collection(kv.Meta)
	if err != nil {
		return err
	}
	if err := c.Delete([]byte(vectorSize)); err != nil && !errors.Is(err, engine.ErrNotFound) {
		return err
	}
	n, _, err := kv.Get[int](tx, kv.Meta, vectorMade)
	if err != nil {
		return err
	}
	return kv.Put(tx, kv.Meta, vectorMade, n+1)
}

// EachVector visits the texts that have embeddings.
func EachVector(tx *engine.Tx, fn func(id string, text uint64)) error {
	return kv.ScanBytes(tx, kv.Vectors, "", func(k string, b []byte) error {
		_, at, _, err := parseVector(k, b)
		if err == nil {
			fn(at.id, at.text)
		}
		return err
	})
}

// PutVector stores the embedding of a claim's text. seq is the stamp of the change
// and must be later than any other. All embeddings in a database have one size, as
// those from different models cannot be compared.
func PutVector(tx *engine.Tx, seq uint64, id string, text uint64, v []float32) error {
	if _, err := unit(v); err != nil {
		return err
	}
	n, ok, err := kv.Get[int](tx, kv.Meta, vectorSize)
	if err != nil {
		return err
	}
	if !ok {
		if err := kv.Put(tx, kv.Meta, vectorSize, len(v)); err != nil {
			return err
		}
	} else if n != len(v) {
		return sizeError(len(v), n)
	}
	b := binary.AppendUvarint(nil, text)
	b = binary.AppendUvarint(b, uint64(len(id)))
	b = append(b, id...)
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(x))
	}
	return kv.PutBytes(tx, kv.Vectors, kv.Seq(seq), b)
}

// DropVectors removes the embeddings of texts that nothing can lead to any more. Copies in
// memory stay until the database is closed, and are never looked for.
func DropVectors(tx *engine.Tx, unused func(id string, text uint64) bool) error {
	c, err := tx.Collection(kv.Vectors)
	if err != nil {
		return err
	}
	return c.Scan(nil, nil, func(k, b []byte) error {
		_, at, _, err := parseVector(string(k), b)
		if err == nil && unused(at.id, at.text) {
			err = c.Delete(k)
		}
		return err
	})
}

// HasVectors reports whether any embedding has been stored.
func HasVectors(tx *engine.Tx) (bool, error) {
	_, ok, err := kv.Get[int](tx, kv.Meta, vectorSize)
	return ok, err
}

func sizeError(got, want int) error {
	return fmt.Errorf("the embedding has %d numbers, but those in this database have %d", got, want)
}

func parseVector(key string, b []byte) (seq uint64, c content, v []float32, err error) {
	bad := fmt.Errorf("%w: embedding", engine.ErrCorrupt)
	if seq, err = kv.ParseSeq(key); err != nil {
		return 0, c, nil, bad
	}
	text, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, c, nil, bad
	}
	b = b[n:]
	size, n := binary.Uvarint(b)
	if n <= 0 || size > uint64(len(b)-n) || (uint64(len(b)-n)-size)%4 != 0 {
		return 0, c, nil, bad
	}
	c = content{string(b[n : n+int(size)]), text}
	b = b[n+int(size):]
	v = make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	if v, err = unit(v); err != nil {
		return 0, c, nil, bad
	}
	return seq, c, v, nil
}

// unit returns v scaled to length 1, so that comparing two takes one product.
func unit(v []float32) ([]float32, error) {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 || math.IsInf(sum, 0) || math.IsNaN(sum) {
		return nil, errors.New("an embedding needs finite numbers that are not all zero")
	}
	n := math.Sqrt(sum)
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) / n)
	}
	return out, nil
}

// Similarity is the cosine of the angle between unit vectors, from -1 to 1.
func Similarity(a, b []float32) float64 {
	return max(-1, min(1, float64(simd.Dot(a, b))))
}

// Embeddings are those visible to one transaction.
type Embeddings struct {
	size   int
	until  uint64
	r      *Router
	m      *vectors              // those in memory, or nil if they are not the ones it sees
	extra  map[content][]float32 // too recent, or too many, to be in memory
	Loaded int                   // entries read from the store for this query
}

// Embeddings returns the embeddings a transaction sees.
func (r *Router) Embeddings(tx *engine.Tx) (*Embeddings, error) {
	return r.embeddings(tx, nil)
}

// Load reads into memory the embeddings that fit, before anyone asks for them, until stop
// returns true. What was read by then is kept. If there are enough, it then has them grouped
// in the background. tx must be read-only.
func (r *Router) Load(tx *engine.Tx, stop func() bool) error {
	e, err := r.embeddings(tx, stop)
	if err == nil && e.m != nil && e.InMemory() >= r.GroupFrom && !stop() {
		r.mu.Lock()
		all := e.m.all
		r.mu.Unlock()
		e.m.groups(all)
	}
	return err
}

// embeddings reads those not in memory yet. With stop, it reads only what is to stay there.
func (r *Router) embeddings(tx *engine.Tx, stop func() bool) (*Embeddings, error) {
	size, _, err := kv.Get[int](tx, kv.Meta, vectorSize)
	if err != nil {
		return nil, err
	}
	stamp, _, err := kv.Get[kv.Stamp](tx, kv.Meta, "stamp")
	if err != nil {
		return nil, err
	}
	made, _, err := kv.Get[int](tx, kv.Meta, vectorMade)
	if err != nil {
		return nil, err
	}
	r.fill.Lock()
	defer r.fill.Unlock()
	if made > r.vectors.made && !tx.Writable() { // others may still be using the old ones
		r.room.used.Add(-int64(r.vectors.bytes))
		r.vectors = newVectors(r.room, made)
	}
	m := r.vectors
	e := &Embeddings{size: size, until: stamp.Seq, r: r, m: m, extra: map[content][]float32{}}
	if made != m.made {
		e.m, m = nil, newVectors(&room{}, made) // which has room for none
	}
	c, err := tx.Collection(kv.Vectors)
	if err != nil {
		return nil, err
	}
	err = c.Scan([]byte(kv.Seq(m.last+1)), nil, func(k, b []byte) error {
		if stop != nil && (m.full || stop()) {
			return engine.ErrStop
		}
		seq, at, v, err := parseVector(string(k), b)
		if err != nil {
			return err
		}
		e.Loaded++
		if tx.Writable() || m.full || !m.room.take(4*len(v)) {
			m.full = m.full || !tx.Writable()
			if stop == nil {
				e.extra[at] = v
			}
			return nil
		}
		r.mu.Lock()
		earlier, ok := m.byClaim[at]
		if !ok {
			earlier = -1
		}
		m.byClaim[at] = len(m.all)
		m.all = append(m.all, vector{seq, at.id, v, earlier})
		r.mu.Unlock()
		m.bytes += 4 * len(v)
		m.last = seq
		return nil
	})
	if err != nil && !errors.Is(err, engine.ErrStop) {
		return nil, err
	}
	return e, nil
}

// Query prepares an embedding to compare others with.
func (e *Embeddings) Query(v []float32) ([]float32, error) {
	if e.size != 0 && len(v) != e.size {
		return nil, sizeError(len(v), e.size)
	}
	return unit(v)
}

// Get returns the embedding of a claim's text, scaled to length 1, or nil.
func (e *Embeddings) Get(id string, text uint64) []float32 {
	at := content{id, text}
	if v := e.extra[at]; v != nil {
		return v
	}
	if e.m == nil {
		return nil
	}
	e.r.mu.Lock()
	i, ok := e.m.byClaim[at]
	for ok && i >= 0 && e.m.all[i].seq > e.until {
		i = e.m.all[i].earlier
	}
	var v []float32
	if ok && i >= 0 {
		v = e.m.all[i].unit
	}
	e.r.mu.Unlock()
	return v
}

// Memory describes the copies held in memory.
func (r *Router) Memory() (relations, embeddings, bytes int) {
	r.graph.mu.RLock()
	if r.graph.index != nil {
		relations = r.graph.index.EdgeCount()
	}
	r.graph.mu.RUnlock()
	r.fill.Lock()
	defer r.fill.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	return relations, len(r.vectors.all), r.vectors.bytes
}
