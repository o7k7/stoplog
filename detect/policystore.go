package detect

import (
	"reflect"
	"sync"
	"sync/atomic"
)

// PolicyStore holds the policy ProxyDetector and CostSink consult,
// live-updatable so a control-plane poller can swap it without restarting
// the sidecar. Reads never block a writer and vice versa.
type PolicyStore struct {
	v atomic.Pointer[storedPolicy]
	// set serializes writers, which read the stored policy to number the
	// next one.
	set sync.Mutex
}

// storedPolicy is a policy with the number of times the store's policy
// has changed up to it.
type storedPolicy struct {
	policy  Policy
	version uint64
}

func NewPolicyStore(initial Policy) *PolicyStore {
	s := &PolicyStore{}
	s.Set(initial)
	return s
}

func (s *PolicyStore) Get() Policy {
	return s.v.Load().policy
}

// versioned returns the policy and a number that changes whenever the
// policy does. What was worked out under one policy (see trail.go) is
// kept only while the number stays the same.
func (s *PolicyStore) versioned() (Policy, uint64) {
	sp := s.v.Load()
	return sp.policy, sp.version
}

// Set replaces the policy. Setting the policy that is already there, as a
// poller does on every round in which nothing changed, changes nothing.
// A policy handed to Set must not be changed afterwards: build a new one
// and set that.
func (s *PolicyStore) Set(p Policy) {
	s.set.Lock()
	defer s.set.Unlock()
	old := s.v.Load()
	if old == nil {
		s.v.Store(&storedPolicy{policy: p, version: 1})
		return
	}
	if samePolicy(old.policy, p) {
		return
	}
	s.v.Store(&storedPolicy{policy: p, version: old.version + 1})
}

// samePolicy reports whether two policies say the same. Argument patterns
// are compared by what they are written as: two compilations of one
// expression are not the same value, but they match the same text.
func samePolicy(a, b Policy) bool {
	if len(a.ArgPatterns) != len(b.ArgPatterns) {
		return false
	}
	for i := range a.ArgPatterns {
		x, y := a.ArgPatterns[i], b.ArgPatterns[i]
		if x.Type != y.Type || x.Severity != y.Severity || (x.Re == nil) != (y.Re == nil) {
			return false
		}
		if x.Re != nil && x.Re.String() != y.Re.String() {
			return false
		}
	}
	a.ArgPatterns, b.ArgPatterns = nil, nil
	return reflect.DeepEqual(a, b)
}
