package vfs

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"math/rand"
	"testing"
)

func unhex(t testing.TB, s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Vector 10 of IEEE 1619, for AES-256 and data unit 0xff.
func TestXTSVector(t *testing.T) {
	x, err := xtsFrom(
		unhex(t, "2718281828459045235360287471352662497757247093699959574966967627"),
		unhex(t, "3141592653589793238462643383279502884197169399375105820974944592"))
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 512)
	for i := range b {
		b[i] = byte(i)
	}
	plain := bytes.Clone(b)
	x.crypt(b, 0xff*encUnit, true)
	if want := unhex(t, "1c3b3a102f770386e4836c99e370cf9bea00803f5e482357a4ae12d414a3e63b"); !bytes.Equal(b[:32], want) {
		t.Fatalf("got %x", b[:32])
	}
	x.crypt(b, 0xff*encUnit, false)
	if !bytes.Equal(b, plain) {
		t.Fatal("does not decrypt")
	}
}

func TestEncryptedFileActsLikeAPlainOne(t *testing.T) {
	key := bytes.Repeat([]byte{7}, KeySize)
	mem := NewMem()
	enc, err := Encrypt(mem, key)
	if err != nil {
		t.Fatal(err)
	}
	f, err := enc.Create("/f")
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := NewMem().Create("/f")
	rng := rand.New(rand.NewSource(1))
	size := int64(0)
	for range 3000 {
		off, p := rng.Int63n(size+1), make([]byte, 1+rng.Intn(1200))
		rng.Read(p)
		before := bytes.Clone(p)
		if _, err := f.WriteAt(p, off); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(p, before) {
			t.Fatal("changed the caller's data")
		}
		plain.WriteAt(p, off)
		size = max(size, off+int64(len(p)))
		at, n := rng.Int63n(size), 1+rng.Intn(1500)
		n = int(min(int64(n), size-at))
		a, b := make([]byte, n), make([]byte, n)
		if got, err := f.ReadAt(a, at); err != nil || got != n {
			t.Fatal(got, err)
		}
		plain.ReadAt(b, at)
		if !bytes.Equal(a, b) {
			t.Fatalf("differs at %d, length %d", at, n)
		}
	}
	if n, _ := f.Size(); n < size || n >= size+encBlock {
		t.Fatalf("size %d, want about %d", n, size)
	}
	if n, err := f.ReadAt(make([]byte, 100), size+100); n != 0 || err != io.EOF {
		t.Fatal(n, err)
	}
	if n, err := f.ReadAt(make([]byte, 100), size-10); n < 10 || err != io.EOF {
		t.Fatal(n, err)
	}
	if _, err := enc.Open("/f"); err != nil {
		t.Fatal(err)
	}
	other, _ := Encrypt(mem, bytes.Repeat([]byte{8}, KeySize))
	if _, err := other.Open("/f"); !errors.Is(err, ErrBadKey) {
		t.Fatal(err)
	}
	mem.Create("/plain")
	if _, err := enc.Open("/plain"); !errors.Is(err, ErrPlain) {
		t.Fatal(err)
	}
	// The same content in two files looks different.
	g, _ := enc.Create("/g")
	h, _ := enc.Create("/h")
	raw := func(path string) []byte {
		r, _ := mem.Open(path)
		b := make([]byte, 64)
		r.ReadAt(b, encHeader)
		return b
	}
	g.WriteAt(make([]byte, 64), 0)
	h.WriteAt(make([]byte, 64), 0)
	if a, b := raw("/g"), raw("/h"); bytes.Equal(a, b) || bytes.Equal(a[:16], a[16:32]) {
		t.Fatal("equal data can be recognised")
	}
	if _, err := Encrypt(mem, key[:16]); err == nil {
		t.Fatal("accepted a short key")
	}
}

func BenchmarkEncryptPage(b *testing.B) {
	x, _ := newXTS(make([]byte, KeySize), make([]byte, 16))
	p := make([]byte, 8192)
	b.SetBytes(8192)
	for b.Loop() {
		x.crypt(p, 0, true)
	}
}
