package buffer

import (
	"testing"

	"github.com/sahil0017/aurex/core/page"
	"github.com/sahil0017/aurex/core/storage"
	"github.com/sahil0017/aurex/core/vfs"
)

// slowFile lets something happen between reading a page and returning it.
type slowFile struct {
	vfs.File
	read func()
}

func (f *slowFile) ReadAt(p []byte, off int64) (int, error) {
	n, err := f.File.ReadAt(p, off)
	if do := f.read; do != nil {
		f.read = nil
		do()
	}
	return n, err
}

func numbered(id page.ID, v byte) page.Page {
	p := page.New(4096, id, page.Leaf)
	p.Insert(0, []byte{v})
	p.Seal()
	return p
}

// A page that is replaced while a reader fetches it from the file, and has already left
// the cache again, must not come back as it was.
func TestReplacedWhileRead(t *testing.T) {
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, flush := range []bool{false, true} {
		f, err := vfs.NewMem().Create("/data")
		must(err)
		slow := &slowFile{File: f}
		file := storage.New(slow, 4096)
		b := New(file, 1) // one page in each shard
		const id, other = page.ID(3), page.ID(3 + numShards)
		must(file.Write(numbered(id, 1)))
		must(file.Write(numbered(other, 9)))
		slow.read = func() {
			must(b.InstallAt(numbered(id, 1), numbered(id, 2), 7, 6))
			if flush {
				must(b.Flush())
			}
			must(b.Prune(7))
			// Others take its place in the cache.
			for range 3 {
				_, err := b.Get(other)
				must(err)
				must(b.InstallAt(nil, numbered(other, 9), 7, 7))
			}
			if _, ok := b.shardFor(id).entries[id]; ok {
				t.Fatal("the page is still cached, so this tests nothing")
			}
		}
		_, err = b.GetAt(id, 7)
		must(err)
		p, err := b.Get(id)
		must(err)
		if got := p.Cell(0)[0]; got != 2 {
			t.Errorf("flush %v: the page is version %d again, after version 2 was committed", flush, got)
		}
	}
}
