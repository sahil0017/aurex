// Package hash implements a concurrent, sharded hash index with O(1) point
// lookups and durable CRC-32C-verified snapshot persistence over core/vfs.
package hash

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"

	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/vfs"
)

const (
	numShards   = 64
	snapMagic   = "AUREXHSH"
	snapVersion = 1
)

var (
	le          = binary.LittleEndian
	ErrNotFound = errors.New("hash: key not found")
	ErrCorrupt  = errors.New("hash: corrupt snapshot")
)

type shard struct {
	mu   sync.RWMutex
	data map[string][]byte
	_    [64]byte // avoid false sharing
}

// Index is a concurrent, 64-way sharded hash index for O(1) exact-match lookups.
type Index struct {
	shards [numShards]shard
	count  atomic.Int64
}

// New creates an empty hash index.
func New() *Index {
	idx := &Index{}
	for i := range numShards {
		idx.shards[i].data = make(map[string][]byte)
	}
	return idx
}

func shardFor(key []byte) int {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for _, b := range key {
		h ^= uint64(b)
		h *= prime64
	}
	return int(h & (numShards - 1))
}

// Put inserts or replaces the value for key.
func (idx *Index) Put(key, val []byte) {
	s := &idx.shards[shardFor(key)]
	s.mu.Lock()
	if _, exists := s.data[string(key)]; !exists {
		idx.count.Add(1)
	}
	s.data[string(key)] = bytes.Clone(val)
	s.mu.Unlock()
}

// Get returns a copy of the value for key, or ErrNotFound.
func (idx *Index) Get(key []byte) ([]byte, error) {
	s := &idx.shards[shardFor(key)]
	s.mu.RLock()
	v, ok := s.data[string(key)]
	if !ok {
		s.mu.RUnlock()
		return nil, ErrNotFound
	}
	out := bytes.Clone(v)
	s.mu.RUnlock()
	return out, nil
}

// Delete removes key, reporting whether it existed.
func (idx *Index) Delete(key []byte) bool {
	s := &idx.shards[shardFor(key)]
	s.mu.Lock()
	_, ok := s.data[string(key)]
	if ok {
		delete(s.data, string(key))
		idx.count.Add(-1)
	}
	s.mu.Unlock()
	return ok
}

// Len returns the number of keys currently in the index.
func (idx *Index) Len() int { return int(idx.count.Load()) }

// Save atomically persists the hash index to path using fs with a CRC-32C checksum.
// Format: 8B magic | u32 version | u64 count | {u32 klen, u32 vlen, key, val}... | u32 crc32c.
func (idx *Index) Save(fs vfs.FS, dir, path string) error {
	var buf []byte
	buf = append(buf, snapMagic...)
	buf = le.AppendUint32(buf, snapVersion)
	countPos := len(buf)
	buf = le.AppendUint64(buf, 0)

	var total uint64
	for i := range numShards {
		s := &idx.shards[i]
		s.mu.RLock()
		for k, v := range s.data {
			buf = le.AppendUint32(buf, uint32(len(k)))
			buf = le.AppendUint32(buf, uint32(len(v)))
			buf = append(buf, k...)
			buf = append(buf, v...)
			total++
		}
		s.mu.RUnlock()
	}
	le.PutUint64(buf[countPos:], total)
	buf = le.AppendUint32(buf, page.Checksum(buf))

	tmp := path + ".tmp"
	f, err := fs.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := f.WriteAt(buf, 0); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := fs.Rename(tmp, path); err != nil {
		return err
	}
	return fs.SyncDir(dir)
}

// Load restores a hash index previously written by Save.
func Load(fs vfs.FS, path string) (*Index, error) {
	f, err := fs.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	size, err := f.Size()
	if err != nil {
		return nil, err
	}
	if size < 24 {
		return nil, fmt.Errorf("%w: truncated snapshot", ErrCorrupt)
	}
	buf := make([]byte, size)
	if n, err := f.ReadAt(buf, 0); err != nil && !(errors.Is(err, io.EOF) && n == len(buf)) {
		return nil, err
	}
	if string(buf[:8]) != snapMagic || le.Uint32(buf[8:12]) != snapVersion {
		return nil, fmt.Errorf("%w: invalid header", ErrCorrupt)
	}
	body := buf[:len(buf)-4]
	if le.Uint32(buf[len(buf)-4:]) != page.Checksum(body) {
		return nil, fmt.Errorf("%w: checksum mismatch", ErrCorrupt)
	}
	count := le.Uint64(body[12:20])
	idx := New()
	pos := 20
	for range count {
		if pos+8 > len(body) {
			return nil, ErrCorrupt
		}
		klen := int(le.Uint32(body[pos:]))
		vlen := int(le.Uint32(body[pos+4:]))
		pos += 8
		if pos+klen+vlen > len(body) {
			return nil, ErrCorrupt
		}
		idx.Put(body[pos:pos+klen], body[pos+klen:pos+klen+vlen])
		pos += klen + vlen
	}
	if pos != len(body) {
		return nil, ErrCorrupt
	}
	return idx, nil
}
