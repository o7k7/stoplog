package cli

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/o7k7/stoplog/record"
)

// defaultRetentionDays is how long record files are kept unless
// RECORD_RETENTION_DAYS says otherwise. The record holds what agents did
// for people, so it should not pile up for ever by default.
const defaultRetentionDays = 30

type recordConfig struct {
	record.Config
	// argumentValues records the start of each argument's value, masked,
	// and not only its name and size.
	argumentValues bool
}

// loadRecordConfig reads where the record is kept. RECORD_DIR is the
// directory for its files; without it the record is kept in memory only.
// RECORD_RETENTION_DAYS is how many days files are kept (0 keeps them
// all). RECORD_ARGUMENTS=true also records argument values.
func loadRecordConfig() recordConfig {
	cfg := recordConfig{Config: record.Config{
		Dir:           os.Getenv("RECORD_DIR"),
		RetentionDays: defaultRetentionDays,
	}}
	if v, err := strconv.Atoi(os.Getenv("RECORD_RETENTION_DAYS")); err == nil && v >= 0 {
		cfg.RetentionDays = v
	}
	cfg.argumentValues, _ = strconv.ParseBool(os.Getenv("RECORD_ARGUMENTS"))
	return cfg
}

func (c recordConfig) describe() string {
	what := "tool names, argument names and sizes"
	if c.argumentValues {
		what = "tool names and the start of each argument's value, masked"
	}
	if c.Dir == "" {
		return fmt.Sprintf("recording agent actions in memory only (%s); set RECORD_DIR to keep them", what)
	}
	keep := fmt.Sprintf("files are deleted after %d days", c.RetentionDays)
	if c.RetentionDays == 0 {
		keep = "files are kept until you delete them"
	}
	return fmt.Sprintf("recording agent actions in %s (%s); %s", c.Dir, what, keep)
}

// verifyCommand checks the record in a directory, RECORD_DIR unless one is
// given. It returns the exit code: 0 if the record holds together, 1 if it
// doesn't, 2 if it could not be read.
func verifyCommand(w io.Writer, b Build, args []string) int {
	dir := os.Getenv("RECORD_DIR")
	if len(args) > 0 {
		dir = args[0]
	}
	if dir == "" {
		fmt.Fprintf(w, "%[1]s verify: set RECORD_DIR, or name the directory: %[1]s verify <directory>\n", b.name())
		return 2
	}
	check, err := record.Verify(dir)
	if err != nil {
		fmt.Fprintf(w, "%s verify could not read the record: %v\n", b.name(), err)
		return 2
	}
	if check.Problem != "" {
		fmt.Fprintf(w, "The record in %s does NOT hold together.\n  %s\n  %d entries before that point are in order.\n", dir, check.Problem, check.Entries)
		return 1
	}
	if check.Entries == 0 {
		fmt.Fprintf(w, "The record in %s is empty.\n", dir)
		return 0
	}
	const layout = "2 January 2006 15:04 MST"
	files := "files"
	if check.Files == 1 {
		files = "file"
	}
	fmt.Fprintf(w, "The record in %s holds together: %d entries in %d %s, from %s to %s.\n",
		dir, check.Entries, check.Files, files, check.First.UTC().Format(layout), check.Last.UTC().Format(layout))
	fmt.Fprintln(w, "This shows that no line was changed or removed in between. It can't show whether the newest lines were cut off.")
	return 0
}

// watchToolDefinitions reports whether Stoplog looks for tools whose
// definition changed (see detect.ToolWatch). It does unless
// WATCH_TOOL_DEFINITIONS says false.
func watchToolDefinitions() bool {
	on, err := strconv.ParseBool(os.Getenv("WATCH_TOOL_DEFINITIONS"))
	return err != nil || on
}

// rereadHistory reports whether every request's whole conversation is
// read and checked again (REREAD_HISTORY=true), in place of only what the
// request adds to it (see detect.ProxyDetector.RereadHistory). The outcome
// is the same either way; this is the way back to how it was done before,
// should reading only the new part ever be in doubt.
func rereadHistory() bool {
	on, err := strconv.ParseBool(os.Getenv("REREAD_HISTORY"))
	return err == nil && on
}

// userTokenBudget is the tokens one end user may use in a day
// (USER_TOKEN_BUDGET). Zero, which is no budget, when unset or unreadable.
func userTokenBudget() int {
	n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("USER_TOKEN_BUDGET")))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// unreadableUserBudget reports a USER_TOKEN_BUDGET that is set and is not
// a number of tokens, which would otherwise quietly mean no budget.
func unreadableUserBudget() []string {
	raw := strings.TrimSpace(os.Getenv("USER_TOKEN_BUDGET"))
	if n, err := strconv.Atoi(raw); raw == "" || (err == nil && n >= 0) {
		return nil
	}
	return []string{fmt.Sprintf("USER_TOKEN_BUDGET is %q, which is not a number of tokens. No user is limited.", raw)}
}
