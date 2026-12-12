package staging

import (
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCompressedDonePreservesReceiptReplayAndRetention(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := example()
	in.Payload = bytes.Repeat([]byte("original-retained-bytes\n"), 1000)
	key, err := s.Put(in)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(key); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root, "done", key+".json")
	before := time.Now().Add(-15 * 24 * time.Hour).Truncate(time.Second)
	if err = os.Chtimes(path, before, before); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.CompressDone(key, "wrong"); !errors.Is(err, ErrConflict) {
		t.Fatal("wrong receipt compressed", err)
	}
	plain, zipped, err := s.CompressDone(key, in.Digest())
	if err != nil || plain <= zipped || zipped <= 0 {
		t.Fatal(plain, zipped, err)
	}
	if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("plain not removed", err)
	}
	info, err := os.Stat(path + ".gz")
	if err != nil || !info.ModTime().Equal(before) {
		t.Fatal("retention age changed", err)
	}
	got, err := s.ReadDone(key)
	if err != nil || !bytes.Equal(got.Payload, in.Payload) || got.Digest() != in.Digest() {
		t.Fatal("archive changed", err)
	}
	if _, err = s.Put(in); err != nil {
		t.Fatal("duplicate not recognized", err)
	}
	other := in
	other.Payload = []byte("changed")
	if _, err = s.Put(other); !errors.Is(err, ErrConflict) {
		t.Fatal("receipt conflict lost", err)
	}
	if err = s.Finish(key); err != nil {
		t.Fatal("completion replay failed", err)
	}
	if a, b, err := s.CompressDone(key, in.Digest()); err != nil || a != 0 || b != 0 {
		t.Fatal("not idempotent", a, b, err)
	}
	if ok, err := s.PruneDone(key, in.Digest(), before); err != nil || ok {
		t.Fatal("retention bypass", ok, err)
	}
	if ok, err := s.PruneDone(key, in.Digest(), time.Now().Add(-14*24*time.Hour)); err != nil || !ok {
		t.Fatal("not pruned", ok, err)
	}
	if _, err = s.ReadDone(key); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("archive retained", err)
	}
}

func TestCompressionRejectsCorruptPublishedCopyAndPreservesOriginal(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	in := example()
	in.Payload = bytes.Repeat([]byte("retain"), 1000)
	key, err := s.Put(in)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Finish(key); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Root, "done", key+".json")
	if err = os.WriteFile(path+".gz", []byte("incomplete"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.CompressDone(key, in.Digest()); err == nil {
		t.Fatal("corrupt copy accepted")
	}
	if _, err = s.ReadDone(key); err != nil {
		t.Fatal("original lost", err)
	}
	// Simulate a crash after publishing a valid compressed copy, before removing
	// the original. Retrying must verify and finish without changing source bytes.
	if err = os.Remove(path + ".gz"); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	z := gzip.NewWriter(f)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = z.Write(body); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.CompressDone(key, in.Digest()); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReadDone(key)
	if err != nil || got.Digest() != in.Digest() {
		t.Fatal("crash recovery lost bytes", err)
	}
	// CRC failure must never be treated as an absent/available receipt.
	data, err := os.ReadFile(path + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err = os.WriteFile(path+".gz", data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Put(in); err == nil {
		t.Fatal("corrupt archive accepted as missing")
	}
}
