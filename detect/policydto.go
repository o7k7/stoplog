package detect

import "regexp"

// PolicyDTO is the JSON-friendly wire/storage form of Policy — slices and
// maps-of-slices instead of sets, since nothing outside this package
// benefits from set semantics and a UI form needs something it can
// round-trip through plain JSON. The control plane stores this verbatim;
// the web console edits it directly.
type PolicyDTO struct {
	AllowedTools     []string            `json:"allowed_tools"`
	AllowedDomains   []string            `json:"allowed_domains"`
	TokenBudget      int                 `json:"token_budget"`
	LoopThreshold    int                 `json:"loop_threshold"`
	MaxFanout        int                 `json:"max_fanout"`
	RoleGrants       map[string][]string `json:"role_grants"`
	FailClosedTypes  []string            `json:"fail_closed_types"`
	StripInjection   bool                `json:"strip_injection"`
	QuarantinedTools []string            `json:"quarantined_tools"`
	ArgPatterns      []ArgPatternDTO     `json:"arg_patterns,omitempty"`
	ShellTools       []string            `json:"shell_tools,omitempty"`
	ToolLabels       map[string][]string `json:"tool_labels,omitempty"`

	AllowedAfterOutside []string       `json:"allowed_after_outside,omitempty"`
	CallLimits          []CallLimitDTO `json:"call_limits,omitempty"`
	NoRepeat            []string       `json:"no_repeat,omitempty"`
}

// CallLimitDTO is the JSON form of CallLimit. Exactly one of Tool and Label
// is set; Tool may be "*" for every tool.
type CallLimitDTO struct {
	Tool  string `json:"tool,omitempty"`
	Label string `json:"label,omitempty"`
	Max   int    `json:"max"`
}

// ArgPatternDTO is the JSON-serializable form of ArgPattern. Pattern is the
// raw regex string; it is compiled when converting to Policy via ToPolicy.
// Invalid patterns are silently skipped, matching the env-var loader behavior.
type ArgPatternDTO struct {
	Type     string `json:"type"`
	Severity string `json:"severity"`
	Pattern  string `json:"pattern"`
}

func (p Policy) ToDTO() PolicyDTO {
	dto := PolicyDTO{
		AllowedTools:     setToSlice(p.AllowedTools),
		AllowedDomains:   setToSlice(p.AllowedDomains),
		TokenBudget:      p.TokenBudget,
		LoopThreshold:    p.LoopThreshold,
		MaxFanout:        p.MaxFanout,
		FailClosedTypes:  setToSlice(p.FailClosedTypes),
		StripInjection:   p.StripInjection,
		QuarantinedTools: setToSlice(p.QuarantinedTools),
		ShellTools:       setToSlice(p.ShellTools),
		RoleGrants:       setsToSlices(p.RoleGrants),
		ToolLabels:       setsToSlices(p.ToolLabels),

		AllowedAfterOutside: setToSlice(p.AllowedAfterOutside),
		NoRepeat:            setToSlice(p.NoRepeat),
	}
	for _, l := range p.CallLimits {
		dto.CallLimits = append(dto.CallLimits, CallLimitDTO(l))
	}
	if len(p.ArgPatterns) > 0 {
		dto.ArgPatterns = make([]ArgPatternDTO, len(p.ArgPatterns))
		for i, ap := range p.ArgPatterns {
			dto.ArgPatterns[i] = ArgPatternDTO{
				Type:     ap.Type,
				Severity: string(ap.Severity),
				Pattern:  ap.Re.String(),
			}
		}
	}
	return dto
}

func (dto PolicyDTO) ToPolicy() Policy {
	p := Policy{
		AllowedTools:     sliceToSet(dto.AllowedTools),
		AllowedDomains:   sliceToSet(dto.AllowedDomains),
		TokenBudget:      dto.TokenBudget,
		LoopThreshold:    dto.LoopThreshold,
		MaxFanout:        dto.MaxFanout,
		FailClosedTypes:  sliceToSet(dto.FailClosedTypes),
		StripInjection:   dto.StripInjection,
		QuarantinedTools: sliceToSet(dto.QuarantinedTools),
		ShellTools:       sliceToSet(dto.ShellTools),
		RoleGrants:       slicesToSets(dto.RoleGrants),
		ToolLabels:       slicesToSets(dto.ToolLabels),

		AllowedAfterOutside: sliceToSet(dto.AllowedAfterOutside),
		NoRepeat:            noRepeatSet(dto.NoRepeat),
	}
	// An entry that names no target, or both kinds, or allows no call, is
	// skipped, as ParseCallLimits skips it.
	for _, l := range dto.CallLimits {
		if l.Max < 1 || (l.Tool == "") == (l.Label == "") {
			continue
		}
		p.CallLimits = append(p.CallLimits, CallLimit(l))
	}
	p.CallLimits = uniqueCallLimits(p.CallLimits)
	for _, ap := range dto.ArgPatterns {
		if ap.Pattern == "" || ap.Type == "" {
			continue
		}
		re, err := regexp.Compile(ap.Pattern)
		if err != nil {
			continue
		}
		p.ArgPatterns = append(p.ArgPatterns, ArgPattern{
			Re:       re,
			Type:     ap.Type,
			Severity: parseSeverity(ap.Severity),
		})
	}
	return p
}

func setToSlice(set map[string]struct{}) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	return out
}

func sliceToSet(vals []string) map[string]struct{} {
	if len(vals) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(vals))
	for _, v := range vals {
		if v != "" {
			set[v] = struct{}{}
		}
	}
	return set
}

func setsToSlices(sets map[string]map[string]struct{}) map[string][]string {
	if len(sets) == 0 {
		return nil
	}
	out := make(map[string][]string, len(sets))
	for name, set := range sets {
		out[name] = setToSlice(set)
	}
	return out
}

func slicesToSets(lists map[string][]string) map[string]map[string]struct{} {
	if len(lists) == 0 {
		return nil
	}
	out := make(map[string]map[string]struct{}, len(lists))
	for name, list := range lists {
		out[name] = sliceToSet(list)
	}
	return out
}
