package staging

import (
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// CompressDone losslessly compresses only a retained committed archive whose
// receipt digest the caller verified in PostgreSQL. Pending/quarantined sources
// are untouched. The original remains until the compressed bytes have been
// reread, hash-checked and durably published. Compression preserves retention age.
// Rollback to readers predating gzip support requires expanding retained .gz
// files first; do not deploy an old reader without that compatibility step.
func (s *Spool) CompressDone(key, digest string) (before, after int64, err error) {
	lock, err := s.lock(key)
	if err != nil {
		return 0, 0, err
	}
	defer lock.Close()
	in, err := s.read(key, "done")
	if err != nil {
		return 0, 0, err
	}
	if in.Digest() != digest {
		return 0, 0, ErrConflict
	}
	src, _ := s.path(key, "done")
	f, err := openFile(src)
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return 0, 0, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(src), ".compress-")
	if err != nil {
		return 0, 0, err
	}
	defer os.Remove(tmp.Name())
	z, err := gzip.NewWriterLevel(tmp, gzip.BestSpeed)
	if err != nil {
		tmp.Close()
		return 0, 0, err
	}
	original := sha256.New()
	_, err = io.Copy(z, io.TeeReader(f, original))
	if closeErr := z.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return 0, 0, err
	}
	verify := func(path string) error {
		file, err := openFile(path)
		if err != nil {
			return err
		}
		defer file.Close()
		r, err := gzip.NewReader(file)
		if err != nil {
			return err
		}
		defer r.Close()
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(r, MaxEnvelope+1))
		if err != nil {
			return err
		}
		if n != info.Size() || string(h.Sum(nil)) != string(original.Sum(nil)) {
			return fmt.Errorf("compressed archive verification failed")
		}
		return nil
	}
	if err = verify(tmp.Name()); err != nil {
		return 0, 0, err
	}
	if compressed, err := os.Stat(tmp.Name()); err != nil {
		return 0, 0, err
	} else if compressed.Size() >= info.Size() {
		return 0, 0, nil
	}
	if err = os.Chtimes(tmp.Name(), info.ModTime(), info.ModTime()); err != nil {
		return 0, 0, err
	}
	dst := src + ".gz"
	if err = publish(tmp.Name(), dst); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return 0, 0, err
		}
		if err = verify(dst); err != nil {
			return 0, 0, err
		}
	}
	if err = syncDir(filepath.Dir(src)); err != nil {
		return 0, 0, err
	}
	compressed, err := os.Stat(dst)
	if err != nil {
		return 0, 0, err
	}
	if err = os.Remove(src); err != nil {
		return 0, 0, err
	}
	if err = syncDir(filepath.Dir(src)); err != nil {
		return 0, 0, err
	}
	return info.Size(), compressed.Size(), nil
}
