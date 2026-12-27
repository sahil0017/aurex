//go:build darwin || linux || freebsd || netbsd || openbsd

package vfs

import (
	"fmt"
	"io"
	"os"
	"syscall"
)

func (OS) Lock(path string) (io.Closer, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("database is in use by another process (%s): %w", path, err)
	}
	return f, nil
}
