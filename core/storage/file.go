// Package storage reads and writes whole pages in the data file.
package storage

import (
	"errors"
	"fmt"
	"io"

	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/vfs"
)

type File struct {
	f        vfs.File
	pageSize int
}

func New(f vfs.File, pageSize int) *File { return &File{f, pageSize} }

func (s *File) PageSize() int { return s.pageSize }

// Read returns a freshly allocated, verified page.
func (s *File) Read(id page.ID) (page.Page, error) {
	p := make(page.Page, s.pageSize)
	if _, err := s.f.ReadAt(p, int64(id)*int64(s.pageSize)); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%w: page %d is past the end of the data file", page.ErrCorrupt, id)
		}
		return nil, fmt.Errorf("read page %d: %w", id, err)
	}
	return p, p.Verify(id)
}

// Write stores a sealed page. It is not durable until Sync.
func (s *File) Write(p page.Page) error {
	if _, err := s.f.WriteAt(p, int64(p.ID())*int64(s.pageSize)); err != nil {
		return fmt.Errorf("write page %d: %w", p.ID(), err)
	}
	return nil
}

func (s *File) Size() (int64, error) { return s.f.Size() }

func (s *File) Sync() error  { return s.f.Sync() }
func (s *File) Close() error { return s.f.Close() }
