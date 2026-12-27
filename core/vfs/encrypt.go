package vfs

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// KeySize is the length of an encryption key in bytes.
const KeySize = 32

var (
	ErrNoKey  = errors.New("the database is encrypted, so its key is needed")
	ErrBadKey = errors.New("this is not the key the database was encrypted with")
	ErrPlain  = errors.New("the database is not encrypted, so it cannot be opened with a key")
)

// Encrypted files start with a header, in a block of its own so that pages stay
// aligned:
//
//	0 magic "AUREXENC" | 8 u32 version | 12 file id | 28 key check
//
// The rest is encrypted with AES-256-XTS, the usual mode for disks, using keys made
// from the database key and the file id. XTS keeps the length, up to a multiple of 16
// bytes, and always encrypts the same bytes at the same place in a file in the same way.
// Appending to the log rewrites up to 15 bytes that were already durable, inside one
// sector, so a power cut leaves them readable, as it would without encryption.
//
// It hides data from whoever gets the files. It does not prove that nobody changed them.
const (
	encHeader = 4096
	encMagic  = "AUREXENC"
	encUnit   = 512 // each has its own tweak
	encBlock  = aes.BlockSize
)

// IsEncrypted reports whether a file that starts with b is encrypted.
func IsEncrypted(b []byte) bool {
	return len(b) >= len(encMagic) && string(b[:len(encMagic)]) == encMagic
}

type encryptedFS struct {
	FS
	key []byte
}

// Encrypt returns fs with the contents of all its files encrypted. File names, sizes
// and times are not hidden.
func Encrypt(fs FS, key []byte) (FS, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("an encryption key must have %d bytes, not %d", KeySize, len(key))
	}
	return encryptedFS{fs, append([]byte(nil), key...)}, nil
}

func (e encryptedFS) Create(path string) (File, error) {
	h := make([]byte, encHeader)
	copy(h, encMagic)
	binary.LittleEndian.PutUint32(h[8:], 1)
	rand.Read(h[12:28])
	copy(h[28:60], e.check(h[12:28]))
	x, err := newXTS(e.key, h[12:28])
	if err != nil {
		return nil, err
	}
	f, err := e.FS.Create(path)
	if err != nil {
		return nil, err
	}
	// Made durable by the caller's first Sync, before which the file means nothing.
	if _, err := f.WriteAt(h, 0); err != nil {
		f.Close()
		return nil, err
	}
	return &encryptedFile{f, x}, nil
}

func (e encryptedFS) check(id []byte) []byte {
	m := hmac.New(sha256.New, e.key)
	m.Write([]byte("aurex key check"))
	m.Write(id)
	return m.Sum(nil)
}

func (e encryptedFS) Open(path string) (File, error) {
	f, err := e.FS.Open(path)
	if err != nil {
		return nil, err
	}
	x, err := e.open(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return &encryptedFile{f, x}, nil
}

func (e encryptedFS) open(f File) (*xts, error) {
	h := make([]byte, 60)
	if n, err := f.ReadAt(h, 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	} else if !IsEncrypted(h[:n]) || n < len(h) {
		return nil, ErrPlain
	}
	if v := binary.LittleEndian.Uint32(h[8:]); v != 1 {
		return nil, fmt.Errorf("unsupported encryption version %d", v)
	}
	if !hmac.Equal(h[28:60], e.check(h[12:28])) {
		return nil, ErrBadKey
	}
	return newXTS(e.key, h[12:28])
}

type encryptedFile struct {
	f File
	x *xts
}

func (f *encryptedFile) Sync() error  { return f.f.Sync() }
func (f *encryptedFile) Close() error { return f.f.Close() }

// Size can be up to 15 bytes more than was written.
func (f *encryptedFile) Size() (int64, error) {
	n, err := f.f.Size()
	return max(0, n-encHeader), err
}

func (f *encryptedFile) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	skip := int(off % encBlock)
	b := p
	if skip != 0 || len(p)%encBlock != 0 {
		b = make([]byte, (skip+len(p)+encBlock-1)/encBlock*encBlock)
	}
	n, err := f.f.ReadAt(b, encHeader+off-int64(skip))
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	n -= n % encBlock // a block cut short cannot be read
	f.x.crypt(b[:n], off-int64(skip), false)
	got := max(0, n-skip)
	if len(b) != len(p) || skip != 0 {
		got = copy(p, b[min(skip, n):n])
	}
	if got < len(p) {
		return got, io.EOF
	}
	return got, nil
}

// WriteAt must not run at the same time as another write to the same 16 bytes.
func (f *encryptedFile) WriteAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	start := off - off%encBlock
	end := (off + int64(len(p)) + encBlock - 1) / encBlock * encBlock
	b := make([]byte, end-start)
	// Keep what shares the first and last blocks with p.
	if start != off {
		if _, err := f.ReadAt(b[:encBlock], start); err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
	}
	if end != off+int64(len(p)) && (start == off || len(b) > encBlock) {
		if _, err := f.ReadAt(b[len(b)-encBlock:], end-encBlock); err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
	}
	copy(b[off-start:], p)
	f.x.crypt(b, start, true)
	if _, err := f.f.WriteAt(b, encHeader+start); err != nil {
		return 0, err
	}
	return len(p), nil
}

// xts is AES-256-XTS (IEEE 1619) for data that is a multiple of 16 bytes.
type xts struct{ data, tweak cipher.Block }

func newXTS(key, fileID []byte) (*xts, error) {
	k, err := hkdf.Key(sha256.New, key, fileID, "aurex file", 64)
	if err != nil {
		return nil, err
	}
	return xtsFrom(k[:32], k[32:])
}

func xtsFrom(data, tweak []byte) (x *xts, err error) {
	x = &xts{}
	if x.data, err = aes.NewCipher(data); err == nil {
		x.tweak, err = aes.NewCipher(tweak)
	}
	return x, err
}

// crypt works in place on b, which is at off in the file. Both are multiples of 16.
func (x *xts) crypt(b []byte, off int64, encrypt bool) {
	le := binary.LittleEndian
	for len(b) > 0 {
		var t [encBlock]byte
		le.PutUint64(t[:], uint64(off/encUnit))
		x.tweak.Encrypt(t[:], t[:])
		lo, hi := le.Uint64(t[:]), le.Uint64(t[8:])
		first := int(off % encUnit)
		for range first / encBlock {
			lo, hi = double(lo, hi)
		}
		n := min(encUnit-first, len(b))
		for i := 0; i < n; i += encBlock {
			c := b[i : i+encBlock : i+encBlock]
			le.PutUint64(c, le.Uint64(c)^lo)
			le.PutUint64(c[8:], le.Uint64(c[8:])^hi)
			if encrypt {
				x.data.Encrypt(c, c)
			} else {
				x.data.Decrypt(c, c)
			}
			le.PutUint64(c, le.Uint64(c)^lo)
			le.PutUint64(c[8:], le.Uint64(c[8:])^hi)
			lo, hi = double(lo, hi)
		}
		b, off = b[n:], off+int64(n)
	}
}

// double multiplies by x in GF(2^128).
func double(lo, hi uint64) (uint64, uint64) {
	return lo<<1 ^ 0x87&-(hi>>63), hi<<1 | lo>>63
}
