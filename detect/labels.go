package detect

import "strings"

// Labels say what a tool does, so that a check can be about "a tool that
// sends data out" instead of a fixed list of names. A tool can have several.
//
// They are only ever declared, never guessed from a tool's name: a check
// that acts on a wrong guess stops real work, and an unlabelled tool just
// isn't covered.
const (
	// LabelOutside marks a tool that reads content other people wrote: a
	// web page, an email, a ticket. That is where hidden instructions
	// come from.
	LabelOutside = "outside"
	// LabelPrivate marks a tool that reads secrets or private data.
	LabelPrivate = "private"
	// LabelChanges marks a tool that changes something: it writes,
	// deletes, runs or pays.
	LabelChanges = "changes"
	// LabelSends marks a tool that can send data out: an email, a post,
	// an HTTP request.
	LabelSends = "sends"
)

// ToolLabelNames lists every label a check knows. Any other name in
// Policy.ToolLabels has no effect.
var ToolLabelNames = []string{LabelOutside, LabelPrivate, LabelChanges, LabelSends}

// ParseToolLabels reads a TOOL_LABELS value, "tool:label,label;tool:label".
// An entry it can't read is left out; SplitToolLabels gives the entries one
// by one, for telling the user which.
func ParseToolLabels(raw string) map[string]map[string]struct{} {
	return toNamedSets(raw)
}

// SplitToolLabels returns the non-empty entries of a TOOL_LABELS value,
// readable or not.
func SplitToolLabels(raw string) []string {
	var entries []string
	for e := range strings.SplitSeq(raw, ";") {
		if e = strings.TrimSpace(e); e != "" {
			entries = append(entries, e)
		}
	}
	return entries
}

// HasLabel reports whether the policy gives tool this label.
func (p Policy) HasLabel(tool, label string) bool {
	_, ok := p.ToolLabels[tool][label]
	return ok
}
