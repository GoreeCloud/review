// Package witness keeps checkpoints of review histories on a machine that the
// review database's administrator does not control, and uses them to notice when
// stored history was rewritten, shortened or replaced by an old backup.
//
// The witness pulls. The database host needs no access to the witness, so
// control of the database is not enough to change what was witnessed.
package witness

import (
	"bufio"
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

	"github.com/GoreeCloud/review/server/policies"
	"github.com/GoreeCloud/review/server/reviews"
)

var (
	// ErrLog means the witness log itself is missing, damaged or in use.
	ErrLog = errors.New("witness log unusable")
	// ErrRegression means a checkpoint contradicts or precedes a recorded one.
	ErrRegression = errors.New("checkpoint contradicts the witness log")
)

const (
	logFormat = 1
	logKind   = "goreecloud-review-witness"
	maxLine   = 2048
)

type header struct {
	Format    int       `json:"format"`
	Kind      string    `json:"kind"`
	CreatedAt time.Time `json:"created_at"`
}

type entry struct {
	Repository  string    `json:"repository"`
	Change      string    `json:"change"`
	Version     uint64    `json:"version"`
	Digest      string    `json:"digest"`
	WitnessedAt time.Time `json:"witnessed_at"`
	// Previous is the SHA-256 of the line before, so damage to this file shows.
	Previous string `json:"previous"`
}

// Log is an append-only file of checkpoints. It is not safe for concurrent use;
// a file lock keeps other writing processes out.
type Log struct {
	file   *os.File // nil when read-only
	last   [sha256.Size]byte
	latest map[reviews.Key]reviews.Checkpoint
	keys   []reviews.Key // first-seen order
	broken bool
}

// Create starts a new log and refuses to touch an existing file. It is separate
// from opening on purpose: silently starting over would forget every checkpoint.
func Create(path string, now time.Time) error {
	line, err := json.Marshal(header{logFormat, logKind, now.UTC()})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create witness log: %w", err)
	}
	_, err = f.Write(append(line, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = syncDir(filepath.Dir(path))
	}
	if err != nil {
		return fmt.Errorf("create witness log: %w", err)
	}
	return nil
}

// OpenLog opens an existing log for recording and takes an exclusive lock.
func OpenLog(path string) (*Log, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrLog, err)
	}
	if err := lock(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("%w: another process is using it: %w", ErrLog, err)
	}
	l, size, err := parse(f)
	if err == nil {
		// An unfinished last line was never acknowledged as recorded.
		if err = f.Truncate(size); err == nil {
			_, err = f.Seek(size, io.SeekStart)
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	l.file = f
	return l, nil
}

// ReadLog reads an existing log without locking or changing it.
func ReadLog(path string) (*Log, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrLog, err)
	}
	defer f.Close()
	l, _, err := parse(f)
	return l, err
}

// parse verifies every complete line and returns the size they occupy.
func parse(r io.Reader) (*Log, int64, error) {
	l := &Log{latest: map[reviews.Key]reviews.Checkpoint{}}
	br := bufio.NewReaderSize(r, maxLine)
	var size int64
	for n := 1; ; n++ {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, io.EOF) {
			if n == 1 {
				return nil, 0, fmt.Errorf("%w: it is empty or was never initialized", ErrLog)
			}
			return l, size, nil
		}
		if err != nil {
			return nil, 0, fmt.Errorf("%w: line %d: %w", ErrLog, n, err)
		}
		size += int64(len(line))
		line = line[:len(line)-1]
		if n == 1 {
			err = checkHeader(line)
		} else {
			err = l.accept(line)
		}
		if err != nil {
			return nil, 0, fmt.Errorf("%w: line %d: %w", ErrLog, n, err)
		}
		l.last = sha256.Sum256(line)
	}
}

func checkHeader(line []byte) error {
	var h header
	if err := canonical(line, &h); err != nil {
		return err
	}
	if h.Format != logFormat || h.Kind != logKind {
		return errors.New("not a witness log of a known format")
	}
	return nil
}

// canonical decodes a line and requires that it encodes back to the same bytes.
func canonical(line []byte, v any) error {
	if err := json.Unmarshal(line, v); err != nil {
		return errors.New("malformed line")
	}
	if again, err := json.Marshal(v); err != nil || !bytes.Equal(again, line) {
		return errors.New("line is not canonical")
	}
	return nil
}

func (l *Log) accept(line []byte) error {
	var e entry
	if err := canonical(line, &e); err != nil {
		return err
	}
	if e.Previous != hex.EncodeToString(l.last[:]) {
		return errors.New("does not follow the line before it")
	}
	digest, err := hex.DecodeString(e.Digest)
	if err != nil || len(digest) != sha256.Size {
		return errors.New("malformed digest")
	}
	c := reviews.Checkpoint{Repository: e.Repository, Change: e.Change, Version: e.Version, Digest: reviews.Digest(digest)}
	if fresh, err := l.check(c); err != nil {
		return err
	} else if !fresh {
		return errors.New("repeats a checkpoint")
	}
	l.remember(c)
	return nil
}

// check reports whether c is news, or ErrRegression if it cannot be true.
func (l *Log) check(c reviews.Checkpoint) (bool, error) {
	if !policies.ValidIdentifier(c.Repository) || !policies.ValidIdentifier(c.Change) || c.Version == 0 || c.Version > reviews.MaxEvents {
		return false, fmt.Errorf("%w: invalid checkpoint", ErrRegression)
	}
	known, ok := l.latest[c.Key()]
	if c == known {
		return false, nil
	}
	if ok && c.Version <= known.Version {
		return false, fmt.Errorf("%w: version %d after version %d", ErrRegression, c.Version, known.Version)
	}
	return true, nil
}

func (l *Log) remember(c reviews.Checkpoint) {
	if _, ok := l.latest[c.Key()]; !ok {
		l.keys = append(l.keys, c.Key())
	}
	l.latest[c.Key()] = c
}

// Latest returns the newest checkpoint recorded for a history.
func (l *Log) Latest(k reviews.Key) (reviews.Checkpoint, bool) {
	c, ok := l.latest[k]
	return c, ok
}

// Len returns the number of witnessed histories.
func (l *Log) Len() int { return len(l.keys) }

// Record durably adds a checkpoint and reports whether it was news. The caller
// must already have verified that the history still contains Latest.
func (l *Log) Record(c reviews.Checkpoint, now time.Time) (bool, error) {
	if l.file == nil || l.broken {
		return false, fmt.Errorf("%w: not open for recording", ErrLog)
	}
	fresh, err := l.check(c)
	if err != nil || !fresh {
		return false, err
	}
	line, err := json.Marshal(entry{c.Repository, c.Change, c.Version, c.Digest.String(), now.UTC(), hex.EncodeToString(l.last[:])})
	if err != nil {
		return false, err
	}
	_, err = l.file.Write(append(line, '\n'))
	if err == nil {
		err = l.file.Sync()
	}
	if err != nil {
		// The file may now end in part of a line. Only reopening can repair it.
		l.broken = true
		return false, fmt.Errorf("%w: %w", ErrLog, err)
	}
	l.last = sha256.Sum256(line)
	l.remember(c)
	return true, nil
}

// Close releases the lock.
func (l *Log) Close() error {
	if l.file == nil {
		return nil
	}
	return l.file.Close()
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
