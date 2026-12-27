package vfs

import (
	"errors"
	"io"
	"io/fs"
	"math/rand"
	"path/filepath"
	"sort"
	"sync"
)

// ErrCrashed is returned by every operation after a simulated crash.
var ErrCrashed = errors.New("vfs: simulated crash")

const sector = 512

// MemFS is an in-memory filesystem that models what a power loss may do:
//
//   - data written but not synced may survive in full, in part (at sector
//     granularity, in any order) or not at all;
//   - name changes not covered by SyncDir survive only up to some prefix.
//
// Directories themselves are treated as always durable.
type MemFS struct {
	mu       sync.Mutex
	names    map[string]*inode // what the running process sees
	durable  map[string]*inode // what the disk is guaranteed to hold
	dirOps   []dirOp
	locks    map[string]bool
	ops      int
	crashAt  int
	crashed  bool
	failSync error
}

type inode struct {
	data    []byte
	durable []byte
	pending []write
}

type write struct {
	off  int64
	data []byte
}

type dirOp struct {
	dir   string
	apply func(map[string]*inode)
}

func NewMem() *MemFS {
	return &MemFS{names: map[string]*inode{}, durable: map[string]*inode{}, locks: map[string]bool{}}
}

// CrashAt makes the nth mutating operation from now, and everything after it,
// fail. Zero disables crashing.
func (m *MemFS) CrashAt(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ops, m.crashAt = 0, n
}

// FailSync makes every later file Sync return err without persisting anything.
func (m *MemFS) FailSync(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failSync = err
}

// Ops counts mutating operations since creation or the last CrashAt.
func (m *MemFS) Ops() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ops
}

// AfterCrash returns the filesystem a machine might find on restart. rng picks
// which unsynced effects survived.
func (m *MemFS) AfterCrash(rng *rand.Rand) *MemFS {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := map[string]*inode{}
	for k, v := range m.durable {
		names[k] = v
	}
	for _, op := range m.dirOps[:rng.Intn(len(m.dirOps)+1)] {
		op.apply(names)
	}
	out := NewMem()
	mode := rng.Intn(4) // 0: nothing survives, 1: everything, 2-3: random sectors
	for name, n := range names {
		data := append([]byte(nil), n.durable...)
		for _, w := range n.pending {
			for i := 0; i < len(w.data); {
				end := min(i+sector-int((w.off+int64(i))%sector), len(w.data))
				if mode == 1 || mode >= 2 && rng.Intn(2) == 0 {
					data = put(data, w.off+int64(i), w.data[i:end])
				}
				i = end
			}
		}
		ni := &inode{data: data, durable: append([]byte(nil), data...)}
		out.names[name], out.durable[name] = ni, ni
	}
	return out
}

// Corrupt flips one bit of a file, in both the live and durable copies.
func (m *MemFS) Corrupt(path string, off int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.names[path]
	n.data[off] ^= 1
	if off < int64(len(n.durable)) {
		n.durable[off] ^= 1
	}
}

func put(dst []byte, off int64, src []byte) []byte {
	if need := int(off) + len(src); need > len(dst) {
		dst = append(dst, make([]byte, need-len(dst))...)
	}
	copy(dst[off:], src)
	return dst
}

// step accounts for one mutating operation. The caller holds mu.
func (m *MemFS) step() error {
	if m.crashed {
		return ErrCrashed
	}
	m.ops++
	if m.crashAt > 0 && m.ops >= m.crashAt {
		m.crashed = true
		return ErrCrashed
	}
	return nil
}

func (m *MemFS) nameOp(path string, apply func(map[string]*inode)) error {
	err := m.step()
	if err != nil && m.ops != m.crashAt {
		return err
	}
	// An operation interrupted by the crash may still have reached the disk.
	apply(m.names)
	m.dirOps = append(m.dirOps, dirOp{filepath.Dir(path), apply})
	return err
}

func (m *MemFS) Create(path string) (File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.crashed {
		return nil, ErrCrashed
	}
	n := &inode{}
	if err := m.nameOp(path, func(d map[string]*inode) { d[path] = n }); err != nil {
		return nil, err
	}
	return &memFile{m, n}, nil
}

func (m *MemFS) Open(path string) (File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.crashed {
		return nil, ErrCrashed
	}
	n, ok := m.names[path]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	}
	return &memFile{m, n}, nil
}

func (m *MemFS) Rename(from, to string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.crashed {
		return ErrCrashed
	}
	n, ok := m.names[from]
	if !ok {
		return &fs.PathError{Op: "rename", Path: from, Err: fs.ErrNotExist}
	}
	return m.nameOp(to, func(d map[string]*inode) { delete(d, from); d[to] = n })
}

func (m *MemFS) Remove(path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.crashed {
		return ErrCrashed
	}
	if _, ok := m.names[path]; !ok {
		return &fs.PathError{Op: "remove", Path: path, Err: fs.ErrNotExist}
	}
	return m.nameOp(path, func(d map[string]*inode) { delete(d, path) })
}

func (m *MemFS) MkdirAll(string) error { return nil }

func (m *MemFS) List(dir string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.crashed {
		return nil, ErrCrashed
	}
	var out []string
	for name := range m.names {
		if filepath.Dir(name) == filepath.Clean(dir) {
			out = append(out, filepath.Base(name))
		}
	}
	sort.Strings(out)
	return out, nil
}

func (m *MemFS) SyncDir(dir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.step(); err != nil {
		return err
	}
	var rest []dirOp
	for _, op := range m.dirOps {
		if op.dir == filepath.Clean(dir) {
			op.apply(m.durable)
		} else {
			rest = append(rest, op)
		}
	}
	m.dirOps = rest
	return nil
}

type memLock struct {
	m    *MemFS
	path string
}

func (l memLock) Close() error {
	l.m.mu.Lock()
	defer l.m.mu.Unlock()
	delete(l.m.locks, l.path)
	return nil
}

func (m *MemFS) Lock(path string) (io.Closer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.locks[path] {
		return nil, errors.New("vfs: already locked: " + path)
	}
	m.locks[path] = true
	return memLock{m, path}, nil
}

type memFile struct {
	m *MemFS
	n *inode
}

func (f *memFile) ReadAt(p []byte, off int64) (int, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if f.m.crashed {
		return 0, ErrCrashed
	}
	if off >= int64(len(f.n.data)) {
		return 0, io.EOF
	}
	n := copy(p, f.n.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *memFile) WriteAt(p []byte, off int64) (int, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if f.m.crashed {
		return 0, ErrCrashed
	}
	err := f.m.step()
	f.n.data = put(f.n.data, off, p)
	f.n.pending = append(f.n.pending, write{off, append([]byte(nil), p...)})
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (f *memFile) Sync() error {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if err := f.m.step(); err != nil {
		return err
	}
	if f.m.failSync != nil {
		return f.m.failSync
	}
	for _, w := range f.n.pending {
		f.n.durable = put(f.n.durable, w.off, w.data)
	}
	f.n.pending = nil
	return nil
}

func (f *memFile) Size() (int64, error) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	if f.m.crashed {
		return 0, ErrCrashed
	}
	return int64(len(f.n.data)), nil
}

func (f *memFile) Close() error { return nil }
