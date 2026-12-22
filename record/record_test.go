package record

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func call(session, tool string) Entry {
	return Entry{Kind: KindToolCall, Session: session, Tool: tool, Decision: Allowed}
}

func newRecorder(t *testing.T, cfg Config) *Recorder {
	t.Helper()
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func lines(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

func onlyFile(t *testing.T, dir string) string {
	t.Helper()
	names, err := fileNames(dir)
	if err != nil || len(names) != 1 {
		t.Fatalf("files in %s: %v (%v)", dir, names, err)
	}
	return filepath.Join(dir, names[0])
}

func TestRecorder_KeepsTheNewestEntriesInOrder(t *testing.T) {
	r := newRecorder(t, Config{Keep: 3})
	for i := 1; i <= 5; i++ {
		r.Add(call("s", fmt.Sprintf("tool_%d", i)))
	}
	r.Flush()

	got := r.Entries()
	if len(got) != 3 {
		t.Fatalf("kept %d entries, want 3", len(got))
	}
	for i, e := range got {
		if want := fmt.Sprintf("tool_%d", i+3); e.Tool != want || e.Seq != uint64(i+3) || e.Time.IsZero() {
			t.Errorf("entry %d: tool %q seq %d time %v, want %s seq %d", i, e.Tool, e.Seq, e.Time, want, i+3)
		}
		if e.Prev != "" {
			t.Errorf("entry %d has a chain hash although nothing is written to files", i)
		}
	}
}

// Add is called from the request path: a full queue must cost an entry,
// never time.
func TestRecorder_AddNeverBlocks(t *testing.T) {
	r := &Recorder{queue: make(chan Entry, 2)} // nothing reads the queue
	done := make(chan struct{})
	go func() {
		for range 10 {
			r.Add(call("s", "t"))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Add blocked on a full queue")
	}
	if r.Dropped() != 8 {
		t.Fatalf("dropped %d, want 8", r.Dropped())
	}
}

func TestFiles_ChainVerifiesAndContinuesAfterARestart(t *testing.T) {
	dir := t.TempDir()
	r := newRecorder(t, Config{Dir: dir})
	for i := range 3 {
		r.Add(call("s", fmt.Sprintf("first_%d", i)))
	}
	r.Flush()

	// A second recorder on the same directory is the program started again.
	r2 := newRecorder(t, Config{Dir: dir})
	r2.Add(call("s", "after_restart"))
	r2.Flush()

	got := lines(t, onlyFile(t, dir))
	if len(got) != 4 {
		t.Fatalf("%d lines, want 4", len(got))
	}
	if strings.Contains(got[0], `"prev"`) || !strings.Contains(got[3], `"prev":"`+hashLine([]byte(got[2]))+`"`) {
		t.Errorf("chain not as expected:\n%s", strings.Join(got, "\n"))
	}
	if !strings.Contains(got[3], `"seq":4`) {
		t.Errorf("numbering did not continue after the restart: %s", got[3])
	}

	check, err := Verify(dir)
	if err != nil || check.Problem != "" || check.Entries != 4 || check.Files != 1 {
		t.Fatalf("Verify: %+v, %v", check, err)
	}
	if info, _ := os.Stat(onlyFile(t, dir)); info.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v, want 0600", info.Mode().Perm())
	}
}

func TestVerify_FindsWhatWasDoneToTheFile(t *testing.T) {
	for name, damage := range map[string]func([]string) []string{
		"a changed line": func(l []string) []string {
			l[2] = strings.Replace(l[2], "tool_2", "harmless", 1)
			return l
		},
		"a removed line": func(l []string) []string { return append(l[:2], l[3:]...) },
		"a line that is not an entry": func(l []string) []string {
			l[3] = "not json"
			return l
		},
		"an added line": func(l []string) []string {
			return append(l[:3], append([]string{l[2]}, l[3:]...)...)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			r := newRecorder(t, Config{Dir: dir})
			for i := range 6 {
				r.Add(call("s", fmt.Sprintf("tool_%d", i)))
			}
			r.Flush()
			path := onlyFile(t, dir)
			damaged := strings.Join(damage(lines(t, path)), "\n") + "\n"
			if err := os.WriteFile(path, []byte(damaged), 0o600); err != nil {
				t.Fatal(err)
			}

			check, err := Verify(dir)
			if err != nil {
				t.Fatal(err)
			}
			if check.Problem == "" {
				t.Fatalf("Verify found nothing wrong: %+v", check)
			}
			if !strings.Contains(check.Problem, "line 3") && !strings.Contains(check.Problem, "line 4") {
				t.Errorf("problem reported in the wrong place: %s", check.Problem)
			}
		})
	}
}

// A crash in the middle of a write leaves half a line. It was never an
// entry: the next start cuts it off and the record still verifies.
func TestFiles_TornLastLineIsCutOff(t *testing.T) {
	dir := t.TempDir()
	r := newRecorder(t, Config{Dir: dir})
	r.Add(call("s", "whole"))
	r.Flush()
	path := onlyFile(t, dir)
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	f.WriteString(`{"seq":2,"kind":"tool_c`)
	f.Close()

	r2 := newRecorder(t, Config{Dir: dir})
	r2.Add(call("s", "next"))
	r2.Flush()

	if got := lines(t, path); len(got) != 2 || !strings.Contains(got[1], `"seq":2`) || !strings.Contains(got[1], "next") {
		t.Fatalf("file after the restart:\n%s", strings.Join(got, "\n"))
	}
	if check, err := Verify(dir); err != nil || check.Problem != "" || check.Entries != 2 {
		t.Fatalf("Verify: %+v, %v", check, err)
	}
}

func TestFiles_OneFilePerDayAndOldOnesAreDeleted(t *testing.T) {
	dir := t.TempDir()
	r := newRecorder(t, Config{Dir: dir, RetentionDays: 2})
	day := time.Date(2026, 12, 20, 23, 0, 0, 0, time.UTC)
	r.mu.Lock()
	r.files.now = func() time.Time { return day }
	r.mu.Unlock()

	for i := range 5 { // 20, 21, 22, 23 and 24 December
		r.Add(call("s", fmt.Sprintf("day_%d", i)))
		r.Flush()
		r.mu.Lock()
		day = day.AddDate(0, 0, 1)
		r.mu.Unlock()
	}

	names, _ := fileNames(dir)
	want := []string{"actions-2026-12-22.jsonl", "actions-2026-12-23.jsonl", "actions-2026-12-24.jsonl"}
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Fatalf("files: %v\nwant:  %v", names, want)
	}
	// The oldest line left points at a deleted one; that is not a fault.
	if check, err := Verify(dir); err != nil || check.Problem != "" || check.Entries != 3 || check.Files != 3 {
		t.Fatalf("Verify after old files were deleted: %+v, %v", check, err)
	}
}

func TestVerify_EmptyDirectory(t *testing.T) {
	if check, err := Verify(t.TempDir()); err != nil || check.Problem != "" || check.Entries != 0 {
		t.Fatalf("Verify: %+v, %v", check, err)
	}
	if _, err := Verify(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("a directory that does not exist verified")
	}
}

func TestRecorder_ReadsTheNewestEntriesBackAfterARestart(t *testing.T) {
	dir := t.TempDir()
	r := newRecorder(t, Config{Dir: dir})
	for i := 1; i <= 5; i++ {
		r.Add(call("s1", fmt.Sprintf("tool_%d", i)))
	}
	r.Flush()

	// A line that is not an entry must not stop the rest being read.
	path := onlyFile(t, dir)
	all := lines(t, path)
	all = append(all[:4], "not an entry", all[4])
	if err := os.WriteFile(path, []byte(strings.Join(all, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	r = newRecorder(t, Config{Dir: dir, Keep: 3})
	got := r.Entries()
	if len(got) != 3 {
		t.Fatalf("entries after restart = %d, want the newest 3", len(got))
	}
	for i, e := range got {
		if want := fmt.Sprintf("tool_%d", i+3); e.Tool != want || e.Seq != uint64(i+3) {
			t.Errorf("entry %d = %s (seq %d), want %s (seq %d)", i, e.Tool, e.Seq, want, i+3)
		}
	}
}

func TestRecorder_ReadsBackAcrossDailyFiles(t *testing.T) {
	dir := t.TempDir()
	day := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	r := newRecorder(t, Config{Dir: dir})
	r.files.now = func() time.Time { return day }
	r.Add(call("s1", "first_day"))
	r.Flush()
	day = day.AddDate(0, 0, 1)
	r.Add(call("s1", "second_day_a"))
	r.Add(call("s1", "second_day_b"))
	r.Flush()

	got := newRecorder(t, Config{Dir: dir}).Entries()
	var tools []string
	for _, e := range got {
		tools = append(tools, e.Tool)
	}
	if want := "first_day second_day_a second_day_b"; strings.Join(tools, " ") != want {
		t.Errorf("entries after restart = %v, want %s", tools, want)
	}
}
