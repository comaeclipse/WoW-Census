// Package staging durably accepts submissions without a database connection.
// A successful Put means queued, never imported. Only a worker can finish a file.
package staging

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
	"wowcensus.io/go-site/internal/ingest/bundle"
)

const MaxPayload = 64 << 20
const MaxEnvelope = 90 << 20 // JSON's base64 expansion, plus bounded metadata.

var ErrConflict = errors.New("submission id already has different contents")

// Submission retains source identity independently of the transport filename.
// Kind names a versioned import adapter, not a new change-feed kind.
type Submission struct {
	Source             string          `json:"source"`
	ID                 string          `json:"id"`
	Edition            string          `json:"edition"`
	Kind               string          `json:"kind"`
	Payload            []byte          `json:"payload"`
	Filename           string          `json:"filename,omitempty"`
	Author             string          `json:"author,omitempty"`
	Region             string          `json:"region,omitempty"`
	AccountID          string          `json:"account_id,omitempty"`
	UploadedAt         time.Time       `json:"uploaded_at,omitempty"`
	ReplaceReusedNames bool            `json:"replace_reused_names,omitempty"`
	Receipt            *bundle.Receipt `json:"receipt,omitempty"`
}

func (s Submission) Validate() error {
	for _, v := range []string{s.Source, s.ID, s.Edition, s.Kind} {
		if len(v) == 0 || len(v) > 256 {
			return fmt.Errorf("missing or oversized submission metadata")
		}
	}
	if len(s.Payload) == 0 || len(s.Payload) > MaxPayload {
		return fmt.Errorf("payload size outside limits")
	}
	if len(s.Region) > 5 || len(s.AccountID) > 256 {
		return fmt.Errorf("oversized source provenance")
	}
	if len(s.Filename) > 256 || len(s.Author) > 256 {
		return fmt.Errorf("oversized source metadata")
	}
	return nil
}

func Hash(b []byte) string       { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func (s Submission) Key() string { b, _ := json.Marshal([]string{s.Source, s.ID}); return Hash(b) }
func (s Submission) Digest() string {
	b, _ := json.Marshal(s)
	return Hash(b)
}

type Spool struct{ Root string }

func Open(root string) (*Spool, error) {
	if root == "" {
		return nil, fmt.Errorf("spool directory is required")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	for _, dir := range []string{root, filepath.Join(root, "pending"), filepath.Join(root, "done"), filepath.Join(root, "locks")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return nil, err
		}
		if err := syncDir(filepath.Dir(dir)); err != nil {
			return nil, err
		}
	}
	return &Spool{Root: root}, nil
}

func (s *Spool) path(key, state string) (string, error) {
	b, err := hex.DecodeString(key)
	if err != nil || len(b) != sha256.Size || key != hex.EncodeToString(b) {
		return "", fmt.Errorf("invalid spool key")
	}
	return filepath.Join(s.Root, state, key+".json"), nil
}

// Put publishes a complete, flushed file atomically. Retries with the same
// source/id must have identical contents. Concurrent publications never replace
// an existing submission. Partial temporary files are invisible to workers.
func (s *Spool) Put(in Submission) (string, error) {
	if err := in.Validate(); err != nil {
		return "", err
	}
	key := in.Key()
	lock, err := s.lock(key)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if prior, err := s.read(key, "done"); err == nil {
		if prior.Digest() != in.Digest() {
			return "", ErrConflict
		}
		if err := syncDir(filepath.Join(s.Root, "done")); err != nil {
			return "", err
		}
		return key, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	body, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	dst, _ := s.path(key, "pending")
	f, err := os.CreateTemp(filepath.Dir(dst), ".partial-")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(body); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return "", err
	}
	if err = publish(f.Name(), dst); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		prior, readErr := s.Read(key)
		if errors.Is(readErr, os.ErrNotExist) {
			prior, readErr = s.read(key, "done")
		}
		if readErr != nil {
			return "", readErr
		}
		if prior.Digest() != in.Digest() {
			return "", ErrConflict
		}
		if err := syncDir(filepath.Join(s.Root, "pending")); err != nil {
			return "", err
		}
		if err := syncDir(filepath.Join(s.Root, "done")); err != nil {
			return "", err
		}
	}
	return key, nil
}

func (s *Spool) Read(key string) (Submission, error) {
	return s.read(key, "pending")
}

func (s *Spool) read(key, state string) (Submission, error) {
	var in Submission
	path, err := s.path(key, state)
	if err != nil {
		return in, err
	}
	f, err := openFile(path)
	if err != nil {
		return in, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, MaxEnvelope+1))
	if err != nil {
		return in, err
	}
	if len(b) > MaxEnvelope {
		return in, fmt.Errorf("oversized spool file")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err = d.Decode(&in); err != nil {
		return in, err
	}
	if err = d.Decode(new(any)); err != io.EOF {
		return in, fmt.Errorf("trailing spool data")
	}
	if err = in.Validate(); err != nil {
		return in, err
	}
	if in.Key() != key {
		return in, fmt.Errorf("spool key mismatch")
	}
	return in, nil
}

// Finish is called only after the database receipt has committed. A crash
// before this rename safely replays against that receipt and performs no writes.
func (s *Spool) Finish(key string) error {
	lock, err := s.lock(key)
	if err != nil {
		return err
	}
	defer lock.Close()
	src, err := s.path(key, "pending")
	if err != nil {
		return err
	}
	dst, _ := s.path(key, "done")
	if err := publish(src, dst); err != nil {
		if !errors.Is(err, os.ErrExist) && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		done, readErr := s.read(key, "done")
		if readErr != nil {
			return readErr
		}
		pending, readErr := s.Read(key)
		if readErr == nil && pending.Digest() != done.Digest() {
			return ErrConflict
		}
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return readErr
		}
	}
	if err := os.Remove(src); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(filepath.Dir(src))
}

// Put and Finish serialize their filesystem transitions for a source receipt.
// These OS locks release on process death; empty lock files are retained so
// unlinking/recreating a lock cannot let two processes lock different inodes.
func (s *Spool) lock(key string) (*os.File, error) {
	if _, err := s.path(key, "pending"); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.Root, "locks", key+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = lockFile(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Walk streams directory entries rather than loading the backlog into memory.
// Entries added during a pass are picked up by the next pass.
func (s *Spool) Walk(fn func(string) error) error {
	d, err := os.Open(filepath.Join(s.Root, "pending"))
	if err != nil {
		return err
	}
	defer d.Close()
	for {
		entries, err := d.ReadDir(64)
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || len(name) != 69 || filepath.Ext(name) != ".json" {
				continue
			}
			key := name[:64]
			if _, err := s.path(key, "pending"); err != nil {
				continue
			}
			if err := fn(key); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
