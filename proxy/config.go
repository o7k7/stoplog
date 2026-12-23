package proxy

import (
	"fmt"
	"net/url"
	"os"
	"time"
)

// Config holds the settings needed to stand up the reverse proxy.
type Config struct {
	// ListenAddr is the address the sidecar listens on for agent traffic.
	ListenAddr string
	// Upstream is the real provider the sidecar forwards requests to
	// (e.g. https://api.openai.com).
	Upstream *url.URL
	// DetectionTimeout bounds synchronous, in-path detection. Anything
	// that doesn't finish within this budget is skipped and the request
	// is forwarded anyway (fail-open).
	DetectionTimeout time.Duration
	// OnBlock says what the agent gets when Stoplog blocks: BlockWithError
	// (the default, and what an empty value means) or BlockWithMessage.
	// See notice.go.
	OnBlock string
	// UserIDKey, when set, makes Stoplog keep a keyed hash of the end
	// user's id (the X-Stoplog-User header) in place of the id itself, so
	// that the record says "the same person" without saying who. See
	// userID in director.go.
	UserIDKey string
}

// LoadConfig reads sidecar configuration from the environment.
func LoadConfig() (Config, error) {
	// The default is reachable from this machine only. The sidecar has no
	// login of its own, so listening on every interface (":8888", needed
	// inside a container or for agents on other hosts) is a choice to make
	// explicitly, with the network around it in mind.
	addr := os.Getenv("SIDECAR_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8888"
	}

	upstreamRaw := os.Getenv("UPSTREAM_URL")
	if upstreamRaw == "" {
		upstreamRaw = "https://api.openai.com"
	}
	upstream, err := url.Parse(upstreamRaw)
	if err != nil {
		return Config{}, err
	}

	// A block that is not what was asked for is worse than no start: a
	// misspelled value must not quietly mean the other one.
	onBlock := os.Getenv("ON_BLOCK")
	switch onBlock {
	case "":
		onBlock = BlockWithError
	case BlockWithError, BlockWithMessage:
	default:
		return Config{}, fmt.Errorf("ON_BLOCK is %q; it can be %q or %q", onBlock, BlockWithError, BlockWithMessage)
	}

	return Config{
		ListenAddr:       addr,
		Upstream:         upstream,
		DetectionTimeout: 8 * time.Millisecond,
		OnBlock:          onBlock,
		UserIDKey:        os.Getenv("USER_ID_KEY"),
	}, nil
}
