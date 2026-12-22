// Package detect implements the synchronous, rule-based detections that run
// in the sidecar's request path. Everything here must stay cheap — pure
// parsing and map lookups — to fit inside the proxy's detection budget.
package detect

import (
	"fmt"
	"strings"
)

type Severity string

const (
	SeverityLow      Severity = "low"
	SeverityMedium   Severity = "medium"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

// Finding is a single detection result attached to a specific tool call.
type Finding struct {
	Type      string
	Severity  Severity
	Tool      string
	SessionID string
	Detail    string
	// Replayed marks a finding about something the sidecar already
	// handled in an earlier request of the same session. An agent sends
	// the whole conversation again on every turn, so an old tool call is
	// seen again each time: its findings still count toward blocking (a
	// retry must not get past a block), but they are not reported again.
	Replayed bool
}

// FindingsError bundles findings from one detection pass so the proxy's
// Detector interface (which returns a single error) can carry all of them.
type FindingsError struct {
	Findings []Finding
}

func (e *FindingsError) Error() string {
	parts := make([]string, len(e.Findings))
	for i, f := range e.Findings {
		parts[i] = fmt.Sprintf("[%s/%s] tool=%s session=%s detail=%q", f.Severity, f.Type, f.Tool, f.SessionID, f.Detail)
	}
	return strings.Join(parts, "; ")
}

// Notice says the findings in words for the person using the agent, for
// the message Stoplog can put in place of a blocked answer (see
// proxy.Explainer): the kind of finding, the tool, and the detail, without
// the session id and the severity that the log line carries.
func (e *FindingsError) Notice() string {
	parts := make([]string, 0, len(e.Findings))
	for _, f := range e.Findings {
		part := strings.ReplaceAll(f.Type, "_", " ")
		if f.Tool != "" {
			part += " on " + f.Tool
		}
		if f.Detail != "" {
			part += " (" + f.Detail + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, "; ")
}

// asError returns nil for an empty slice so callers can return it directly
// without an extra "if len(findings) == 0" check at every call site.
func asError(findings []Finding) error {
	if len(findings) == 0 {
		return nil
	}
	return &FindingsError{Findings: findings}
}
