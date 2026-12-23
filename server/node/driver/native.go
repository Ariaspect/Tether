package driver

import (
	"context"
	"os"
	"time"
)

// NativeMode selects how a terminal attaches to the agent's conversation.
type NativeMode string

const (
	NativeLive       NativeMode = "live"
	NativeHistory    NativeMode = "history"
	NativeResume     NativeMode = "resume"
	NativeStandalone NativeMode = "standalone"
)

// NativePolicy describes the integration supported by an installed CLI.
type NativePolicy struct {
	Mode        NativeMode
	StartServer bool // Prepare a shared server at managed session startup.
	ReleaseIdle bool // Release an idle managed connection before terminal takeover.
}

// NativeDriver chooses a policy without launching the CLI.
type NativeDriver interface {
	NativePolicy(version string) NativePolicy
}

// NativePolicyFor falls back to a resume command when one is available.
func NativePolicyFor(d Driver, version string) NativePolicy {
	if n, ok := d.(NativeDriver); ok {
		return n.NativePolicy(version)
	}
	if _, ok := d.(InteractiveResumer); ok {
		return NativePolicy{Mode: NativeResume}
	}
	return NativePolicy{Mode: NativeStandalone}
}

// InteractiveBridgeConn attaches a native client to a bridge the user has
// already enabled. The arguments replace resume entirely. Revoking the
// bridge closes done so the node can retire the associated PTYs.
type InteractiveBridgeConn interface {
	InteractiveBridge(version string) (args []string, done <-chan struct{}, err error)
}

// NativeHistoryReader reads a provider-owned conversation without starting a turn.
type NativeHistoryReader interface {
	ReadNativeHistory(ctx context.Context, handle string) (NativeSnapshot, error)
}

// NativeHistoryRevisions optionally lets a poller skip unchanged transcripts.
// Compare file identity with os.SameFile, then check size and modification time.
type NativeHistoryRevisions interface {
	NativeHistoryRevision(handle string) (os.FileInfo, error)
}

type NativeSnapshot struct {
	Turns []NativeTurn
	Busy  bool
}

type NativeTurn struct {
	ID, UserText, AssistantText string
	StartedAt, EndedAt          time.Time
	Failed                      bool
}
