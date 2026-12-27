//go:build !(darwin || linux || freebsd || netbsd || openbsd)

package vfs

import (
	"errors"
	"io"
)

func (OS) Lock(string) (io.Closer, error) {
	return nil, errors.New("aurex: file locking is not implemented on this platform")
}
