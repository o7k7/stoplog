package detect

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

// HasLabel reports whether the policy gives tool this label.
func (p Policy) HasLabel(tool, label string) bool {
	_, ok := p.ToolLabels[tool][label]
	return ok
}
