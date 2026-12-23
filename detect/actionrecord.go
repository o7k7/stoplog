package detect

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/o7k7/stoplog/record"
	"github.com/o7k7/stoplog/transport"
)

// ActionRecorder is where the record of what the agent did goes: every
// tool call the model asks for, every answer of the model, every request
// that is refused. Findings (see Reporter) only say what went wrong.
// Implementations must not block; record.Recorder is the one in use.
type ActionRecorder interface {
	Add(record.Entry)
}

type noRecord struct{}

func (noRecord) Add(record.Entry) {}

const (
	// maxDescribedArgs is the size up to which a call's arguments are
	// split into names and sizes. Larger ones are recorded as one item:
	// taking them apart would cost the request path time it doesn't have.
	maxDescribedArgs = 64 << 10
	// maxRecordedValue is how much of an argument's value is kept when
	// values are recorded at all.
	maxRecordedValue = 200
)

// RecordTo makes the detector write what it sees to r. Set it before the
// proxy starts serving. With argumentValues, the start of each argument's
// value is recorded too, masked like a finding's detail; without it, only
// the arguments' names and sizes are.
func (p *ProxyDetector) RecordTo(r ActionRecorder, argumentValues bool) {
	if r == nil {
		r = noRecord{}
	}
	p.recorder, p.recordValues = r, argumentValues
}

// RecordTo makes the sink write one entry per answer of the model, with
// its token counts, to r. Set it before the proxy starts serving.
func (s *CostSink) RecordTo(r ActionRecorder) {
	if r == nil {
		r = noRecord{}
	}
	s.recorder = r
}

// recordKey identifies a tool call within a session for the record. The
// arguments are left out: an agent sends a call back with its arguments
// written out again, not always byte for byte.
func recordKey(tc transport.ToolCall) string {
	return "a:" + tc.ID + ":" + tc.Name
}

// callEntry is the record of one tool call. stopped says that it never
// reached the agent.
func (p *ProxyDetector) callEntry(req *http.Request, sessionID string, tc transport.ToolCall, source string, findings []Finding, stopped bool) record.Entry {
	e := p.entry(req, sessionID, record.KindToolCall, findings)
	e.Tool, e.CallID, e.Source = tc.Name, tc.ID, source
	e.Args = describeArgs(tc.Arguments, p.recordValues)
	if stopped {
		e.Decision = record.Blocked
	}
	return e
}

// entry starts an entry about the session a request belongs to. Its
// decision is "flagged" when there are findings and "allowed" otherwise;
// the caller overrides it for what was stopped.
func (p *ProxyDetector) entry(req *http.Request, sessionID, kind string, findings []Finding) record.Entry {
	e := record.Entry{
		Kind:     kind,
		Session:  sessionID,
		Parent:   parentSessionIDFromRequest(req),
		Role:     roleFromRequest(req),
		User:     userFromRequest(req),
		Decision: record.Allowed,
	}
	if len(findings) > 0 {
		e.Decision = record.Flagged
		e.Findings = make([]record.Finding, len(findings))
		for i, f := range findings {
			e.Findings[i] = record.Finding{Type: f.Type, Severity: string(f.Severity), Detail: f.Detail}
		}
	}
	return e
}

// describeArgs lists a call's arguments by name and size, in name order.
// Arguments that are not a JSON object, or too large to take apart in
// time, are one item without a name.
func describeArgs(raw json.RawMessage, values bool) []record.Arg {
	if len(raw) == 0 {
		return nil
	}
	var object map[string]json.RawMessage
	if len(raw) > maxDescribedArgs || json.Unmarshal(raw, &object) != nil || object == nil {
		return []record.Arg{{Size: len(raw), Value: recordedValue(raw, values)}}
	}
	args := make([]record.Arg, 0, len(object))
	for name, value := range object {
		args = append(args, record.Arg{Name: name, Size: len(value), Value: recordedValue(value, values)})
	}
	sort.Slice(args, func(i, j int) bool { return args[i].Name < args[j].Name })
	return args
}

// recordedValue is the start of an argument's value, masked the way a
// finding's detail is, or nothing when values are not recorded.
func recordedValue(raw []byte, on bool) string {
	if !on {
		return ""
	}
	if len(raw) <= maxRecordedValue {
		return RedactDetail(string(raw))
	}
	cut := maxRecordedValue
	for cut > 0 && !utf8.RuneStart(raw[cut]) {
		cut--
	}
	return RedactDetail(string(raw[:cut])) + "..."
}

// isModelCall reports whether a request asks the model for an answer, as
// opposed to listing models or uploading a file.
func isModelCall(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	return strings.HasSuffix(path, "/chat/completions") || strings.HasSuffix(path, "/messages") || strings.HasSuffix(path, "/responses")
}

var modelKey = []byte(`"model"`)

// extractModel finds the model's name in an answer, plain or streamed, the
// way extractUsage finds the token counts: by its key, which the model's
// own text can't contain unescaped.
func extractModel(body []byte) string {
	for rest := body; ; {
		i := bytes.Index(rest, modelKey)
		if i < 0 {
			return ""
		}
		rest = rest[i+len(modelKey):]
		j := 0
		for j < len(rest) && isJSONSpace(rest[j]) {
			j++
		}
		if j == len(rest) || rest[j] != ':' {
			continue
		}
		var name string
		if json.NewDecoder(bytes.NewReader(rest[j+1:])).Decode(&name) == nil && name != "" {
			return name
		}
	}
}
