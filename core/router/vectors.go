package router

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sync"

	"github.com/sahil0017/aurex/core/engine"
	"github.com/sahil0017/aurex/internal/kv"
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
	unit    []float32 // scaled to length 1
	earlier int       // the entry this replaces, or -1
}

type vectors struct {
	fill    sync.Mutex // held while reading the store into memory
	limit   int
	bytes   int
	last    uint64 // every entry up to here is in memory
	full    bool   // no more fit
	all     []vector
	byClaim map[content]int // latest entry
}

const vectorSize = "embedding size"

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
	b = b[:len(a)]
	var s, t, u, v float32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		s += a[i] * b[i]
		t += a[i+1] * b[i+1]
		u += a[i+2] * b[i+2]
		v += a[i+3] * b[i+3]
	}
	for ; i < len(a); i++ {
		s += a[i] * b[i]
	}
	return max(-1, min(1, float64(s+t+u+v)))
}

// Embeddings are those visible to one transaction.
type Embeddings struct {
	size   int
	until  uint64
	r      *Router
	extra  map[content][]float32 // too recent, or too many, to be in memory
	Loaded int                   // entries read from the store for this query
}

// Embeddings returns the embeddings a transaction sees.
func (r *Router) Embeddings(tx *engine.Tx) (*Embeddings, error) {
	size, _, err := kv.Get[int](tx, kv.Meta, vectorSize)
	if err != nil {
		return nil, err
	}
	stamp, _, err := kv.Get[kv.Stamp](tx, kv.Meta, "stamp")
	if err != nil {
		return nil, err
	}
	e := &Embeddings{size: size, until: stamp.Seq, r: r, extra: map[content][]float32{}}
	m := &r.vectors
	m.fill.Lock()
	defer m.fill.Unlock()
	c, err := tx.Collection(kv.Vectors)
	if err != nil {
		return nil, err
	}
	err = c.Scan([]byte(kv.Seq(m.last+1)), nil, func(k, b []byte) error {
		seq, at, v, err := parseVector(string(k), b)
		if err != nil {
			return err
		}
		e.Loaded++
		if tx.Writable() || m.full || m.bytes+4*len(v) > m.limit {
			m.full = m.full || !tx.Writable()
			e.extra[at] = v
			return nil
		}
		r.mu.Lock()
		earlier, ok := m.byClaim[at]
		if !ok {
			earlier = -1
		}
		m.byClaim[at] = len(m.all)
		m.all = append(m.all, vector{seq, v, earlier})
		r.mu.Unlock()
		m.bytes += 4 * len(v)
		m.last = seq
		return nil
	})
	if err != nil {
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
	e.r.mu.Lock()
	i, ok := e.r.vectors.byClaim[at]
	for ok && i >= 0 && e.r.vectors.all[i].seq > e.until {
		i = e.r.vectors.all[i].earlier
	}
	var v []float32
	if ok && i >= 0 {
		v = e.r.vectors.all[i].unit
	}
	e.r.mu.Unlock()
	return v
}

// Memory describes the copies held in memory.
func (r *Router) Memory() (relations, embeddings, bytes int) {
	r.vectors.fill.Lock()
	defer r.vectors.fill.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.graph != nil {
		relations = r.graph.EdgeCount()
	}
	return relations, len(r.vectors.all), r.vectors.bytes
}
