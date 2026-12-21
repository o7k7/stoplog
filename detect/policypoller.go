package detect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

const policyPollInterval = 30 * time.Second

var policyClient = &http.Client{Timeout: 5 * time.Second}

// ErrNoPolicy means the control plane answered, and has no policy saved for
// this tenant yet. The proxy then keeps the environment's.
var ErrNoPolicy = errors.New("no policy is saved in the control plane yet")

// FetchPolicy reads the tenant's policy from the control plane once.
func FetchPolicy(ctx context.Context, endpoint, apiKey string) (Policy, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/v1/policy", nil)
	if err != nil {
		return Policy{}, err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)

	resp, err := policyClient.Do(req)
	if err != nil {
		return Policy{}, fmt.Errorf("fetch failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		// Only the control plane's own words count: a wrong address also
		// answers 404, and that is a mistake worth reporting.
		if body, _ := io.ReadAll(io.LimitReader(resp.Body, 64)); strings.TrimSpace(string(body)) == "no policy set" {
			return Policy{}, ErrNoPolicy
		}
	}
	if resp.StatusCode != http.StatusOK {
		return Policy{}, fmt.Errorf("unexpected status %d", resp.StatusCode)
	}

	var dto PolicyDTO
	if err := json.NewDecoder(resp.Body).Decode(&dto); err != nil {
		return Policy{}, fmt.Errorf("decode failed: %w", err)
	}
	return dto.ToPolicy(), nil
}

// PollPolicy periodically fetches the tenant's policy from the control
// plane and swaps it into store. It's a fire-and-forget background
// goroutine: a failed fetch just logs and leaves the store's current
// value (last-known-good, or whatever LoadPolicy() set from env) in
// place — consistent with the rest of the sidecar's fail-open posture.
// Call with a nil/empty endpoint to no-op (e.g. local dev with no control
// plane configured).
func PollPolicy(ctx context.Context, store *PolicyStore, endpoint, apiKey string) {
	if endpoint == "" {
		return
	}
	fetch := func() {
		policy, err := FetchPolicy(ctx, endpoint, apiKey)
		if err != nil {
			log.Printf("policy poll: %v", err)
			return
		}
		store.Set(policy)
	}

	fetch()
	ticker := time.NewTicker(policyPollInterval)
	go func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				fetch()
			}
		}
	}()
}
