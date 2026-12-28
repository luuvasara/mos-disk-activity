package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"diskactivity/internal/activity"
)

const (
	savedName = "history.json"
	maxSaved  = 8 << 20
)

type savedHistory struct {
	At      time.Time        `json:"at"`
	Entries []activity.Entry `json:"entries"`
}

// openDir opens an absolute folder without going through any symbolic link.
func openDir(p string) (int, error) {
	const how = syscall.O_RDONLY | syscall.O_DIRECTORY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC
	fd, err := syscall.Open("/", how, 0)
	if err != nil {
		return -1, err
	}
	for _, part := range strings.Split(strings.Trim(filepath.Clean(p), "/"), "/") {
		next, err := syscall.Openat(fd, part, how, 0)
		syscall.Close(fd)
		if err != nil {
			return -1, fmt.Errorf("folder %s: %w", p, err)
		}
		fd = next
	}
	return fd, nil
}

// writeSaved replaces the saved history. It names files, so only root reads it.
func writeSaved(dir string, h savedHistory) error {
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if len(b) > maxSaved {
		return fmt.Errorf("the history is larger than %d MB; lower the number of kept lines", maxSaved>>20)
	}
	d, err := openDir(dir)
	if err != nil {
		return err
	}
	defer syscall.Close(d)
	tmp := savedName + ".new"
	_ = syscall.Unlinkat(d, tmp)
	fd, err := syscall.Openat(d, tmp, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), tmp)
	_, err = f.Write(b)
	err = errors.Join(err, f.Sync(), f.Close())
	if err == nil {
		err = syscall.Renameat(d, tmp, d, savedName)
	}
	if err != nil {
		_ = syscall.Unlinkat(d, tmp)
	}
	return err
}

// readSaved gives the saved history; none is not an error.
func readSaved(dir string) (savedHistory, error) {
	var h savedHistory
	d, err := openDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	defer syscall.Close(d)
	fd, err := syscall.Openat(d, savedName, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	f := os.NewFile(uintptr(fd), savedName)
	defer f.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return h, err
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG || st.Uid != uint32(os.Geteuid()) || st.Size > maxSaved {
		return h, fmt.Errorf("%s/%s is not a file this program wrote, so it is not read", dir, savedName)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSaved))
	if err != nil {
		return h, err
	}
	return h, json.Unmarshal(b, &h)
}

func removeSaved(dir string) error {
	d, err := openDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer syscall.Close(d)
	if err := syscall.Unlinkat(d, savedName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
