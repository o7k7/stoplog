package record

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	filePrefix = "actions-"
	fileSuffix = ".jsonl"
	dayLayout  = "2006-01-02"
	// maxLine bounds one line when reading the files back. Entries are far
	// smaller; a longer line was not written by this program.
	maxLine = 4 << 20
)

// fileLog appends entries to one file per day (UTC) and chains them: each
// line carries the hash of the line before it. The day is the day of
// writing, not the entry's own time, so that the files in name order are
// always the lines in the order they were written. It is only used from the
// recorder's own goroutine.
type fileLog struct {
	dir       string
	retention int
	day       string
	f         *os.File
	last      string // hash of the last line written
	failed    bool   // a write failed and was reported; say so once, not per entry
	now       func() time.Time
}

// openFileLog prepares dir and picks the chain up where the newest file
// left off. It returns the last sequence number in the files.
func openFileLog(dir string, retentionDays int) (*fileLog, uint64, error) {
	// 0700 and 0600: the record names tools and can hold argument values.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, 0, fmt.Errorf("record directory: %w", err)
	}
	l := &fileLog{dir: dir, retention: retentionDays, now: time.Now}

	names, err := fileNames(dir)
	if err != nil {
		return nil, 0, fmt.Errorf("record directory: %w", err)
	}
	var seq uint64
	// The newest file that has a line in it is where the chain continues.
	for i := len(names) - 1; i >= 0; i-- {
		line, err := lastLine(filepath.Join(dir, names[i]))
		if err != nil {
			return nil, 0, fmt.Errorf("record file %s: %w", names[i], err)
		}
		if line == nil {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, 0, fmt.Errorf("record file %s: its last line is not an entry; move the file away to start a new record", names[i])
		}
		l.last, seq = hashLine(line), e.Seq
		break
	}
	l.prune()
	return l, seq, nil
}

// loadNewest reads the newest keep entries back from the files in dir,
// oldest first, so that what was recorded before a restart can still be
// looked at afterwards. A line that is not an entry is skipped: Verify is
// what reports those.
func loadNewest(dir string, keep int) []Entry {
	names, err := fileNames(dir)
	if err != nil {
		return nil
	}
	var out []Entry
	for i := len(names) - 1; i >= 0 && len(out) < keep; i-- {
		out = append(newestInFile(filepath.Join(dir, names[i]), keep-len(out)), out...)
	}
	return out
}

// newestInFile returns the last n entries of one file, oldest first. It
// reads the file from the start and holds on to n entries at most.
func newestInFile(path string, n int) []Entry {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	ring, start := make([]Entry, 0, n), 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), maxLine)
	for sc.Scan() {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil || e.Seq == 0 {
			continue
		}
		if len(ring) < n {
			ring = append(ring, e)
			continue
		}
		ring[start] = e
		start = (start + 1) % n
	}
	return append(ring[start:], ring[:start]...)
}

// append writes e as the next line and returns the hash it was chained to.
// A failure is logged and the entry stays in memory only.
func (l *fileLog) append(e *Entry) string {
	e.Prev = l.last
	line, err := json.Marshal(e)
	if err == nil {
		err = l.write(line)
	}
	if err != nil {
		if !l.failed {
			log.Printf("record: could not write to %s, entries are kept in memory only until it works again: %v", l.dir, err)
			l.failed = true
		}
		e.Prev = ""
		return ""
	}
	l.failed = false
	l.last = hashLine(line)
	return e.Prev
}

func (l *fileLog) write(line []byte) error {
	if day := l.now().UTC().Format(dayLayout); day != l.day || l.f == nil {
		if l.f != nil {
			l.f.Close()
			l.f = nil
		}
		f, err := os.OpenFile(filepath.Join(l.dir, filePrefix+day+fileSuffix), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		l.f, l.day = f, day
		l.prune()
	}
	if _, err := l.f.Write(append(line, '\n')); err != nil {
		l.f.Close()
		l.f = nil
		return err
	}
	return nil
}

// prune deletes files older than the retention period.
func (l *fileLog) prune() {
	if l.retention <= 0 {
		return
	}
	cutoff := l.now().UTC().AddDate(0, 0, -l.retention).Format(dayLayout)
	names, err := fileNames(l.dir)
	if err != nil {
		return
	}
	for _, name := range names {
		if fileDay(name) < cutoff {
			if err := os.Remove(filepath.Join(l.dir, name)); err != nil {
				log.Printf("record: could not delete %s: %v", name, err)
			}
		}
	}
}

func hashLine(line []byte) string {
	sum := sha256.Sum256(line)
	return hex.EncodeToString(sum[:])
}

func fileDay(name string) string {
	return strings.TrimSuffix(strings.TrimPrefix(name, filePrefix), fileSuffix)
}

// fileNames lists the record files in dir, oldest first.
func fileNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, filePrefix) || !strings.HasSuffix(name, fileSuffix) {
			continue
		}
		if _, err := time.Parse(dayLayout, fileDay(name)); err == nil {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// lastLine returns the last complete line of a file, without its newline,
// or nil for a file with none. A final piece without a newline is what a
// crash in the middle of a write leaves behind; it was never an entry, so
// it is cut off and the file ends at the last whole line again.
func lastLine(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := info.Size()
	start := max(size-maxLine, 0)
	tail := make([]byte, size-start)
	if _, err := f.ReadAt(tail, start); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}

	if end := bytes.LastIndexByte(tail, '\n'); end != len(tail)-1 {
		keep := start + int64(end) + 1 // end is -1 when there is no newline at all
		log.Printf("record: %s ended in the middle of a line (%d bytes); cut back to the last whole line", filepath.Base(path), size-keep)
		if err := f.Truncate(keep); err != nil {
			return nil, err
		}
		tail = tail[:end+1]
	}
	tail = bytes.TrimSuffix(tail, []byte("\n"))
	if len(tail) == 0 {
		return nil, nil
	}
	return tail[bytes.LastIndexByte(tail, '\n')+1:], nil
}

// Check is what Verify found.
type Check struct {
	Files   int
	Entries int
	First   time.Time // time of the oldest entry
	Last    time.Time // time of the newest entry
	// Problem says where the record first fails to hold together, or is
	// empty when it does.
	Problem string
}

// Verify reads the files in dir and checks that the record holds
// together: every line is an entry, each carries the hash of the line
// before it, and the sequence numbers have no gap.
//
// The oldest line is taken as it is, since the lines before it may have
// been deleted by the retention period. A record whose newest lines were
// cut off still verifies; noticing that takes a copy of the last hash
// kept somewhere else. And whoever can rewrite every line after a change
// can make it verify again: the chain shows a careless or partial edit,
// not one made with this program's source at hand.
func Verify(dir string) (Check, error) {
	var c Check
	names, err := fileNames(dir)
	if err != nil {
		return c, err
	}
	var prevHash string
	var prevSeq uint64
	for _, name := range names {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return c, err
		}
		c.Files++
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), maxLine)
		for n := 1; sc.Scan(); n++ {
			line := sc.Bytes()
			var e Entry
			if err := json.Unmarshal(line, &e); err != nil || e.Seq == 0 {
				c.Problem = fmt.Sprintf("%s line %d is not an entry", name, n)
			} else if c.Entries > 0 && e.Prev != prevHash {
				c.Problem = fmt.Sprintf("%s line %d (entry %d) does not follow the line before it: that line was changed, or lines between them were removed or added", name, n, e.Seq)
			} else if c.Entries > 0 && e.Seq != prevSeq+1 {
				c.Problem = fmt.Sprintf("%s line %d: entry %d follows entry %d", name, n, e.Seq, prevSeq)
			}
			if c.Problem != "" {
				f.Close()
				return c, nil
			}
			if c.Entries == 0 {
				c.First = e.Time
			}
			c.Entries++
			c.Last, prevHash, prevSeq = e.Time, hashLine(line), e.Seq
		}
		err = sc.Err()
		f.Close()
		if err != nil {
			return c, fmt.Errorf("%s: %w", name, err)
		}
	}
	return c, nil
}
