// Package vfs is the only route from the storage engine to the filesystem.
// Keeping it narrow lets tests substitute a disk that crashes (see MemFS).
package vfs

import (
	"io"
	"os"
	"path/filepath"
)

// File is a random-access file. WriteAt data is not durable until Sync returns.
type File interface {
	io.ReaderAt
	io.WriterAt
	io.Closer
	Sync() error
	Size() (int64, error)
}

// FS is the set of filesystem operations the engine relies on. Creating,
// renaming and removing names is not durable until SyncDir on the parent.
type FS interface {
	// Create opens a new empty file, truncating any existing one.
	Create(path string) (File, error)
	// Open opens an existing file for reading and writing.
	Open(path string) (File, error)
	Rename(from, to string) error
	Remove(path string) error
	MkdirAll(path string) error
	// List returns the names of the files in a directory, sorted.
	List(dir string) ([]string, error)
	SyncDir(dir string) error
	// Lock takes an exclusive lock, failing at once if it is already held.
	Lock(path string) (io.Closer, error)
}

// OS is the real filesystem.
type OS struct{}

type osFile struct{ *os.File }

func (f osFile) Size() (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

func open(path string, flag int) (File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|flag, 0o600)
	if err != nil {
		return nil, err
	}
	return osFile{f}, nil
}

func (OS) Create(path string) (File, error) { return open(path, os.O_CREATE|os.O_TRUNC) }
func (OS) Open(path string) (File, error)   { return open(path, 0) }
func (OS) Rename(from, to string) error     { return os.Rename(from, to) }
func (OS) Remove(path string) error         { return os.Remove(path) }

// MkdirAll creates path and makes the new directory entries durable.
func (fs OS) MkdirAll(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	parent := filepath.Dir(path)
	if parent != path {
		if err := fs.MkdirAll(parent); err != nil {
			return err
		}
	}
	if err := os.Mkdir(path, 0o700); err != nil && !os.IsExist(err) {
		return err
	}
	return fs.SyncDir(parent)
}

func (OS) List(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

func (OS) SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	return err
}
