package target

import (
	"strings"
	"sync"

	"github.com/kheesu/tether/server/hub/sshx"
)

// Registry keeps one open Target per id, so their connections are shared.
type Registry struct {
	RelaySocket string
	SSH         *sshx.Client

	mu   sync.Mutex
	open map[string]Target
}

func NewRegistry(client *sshx.Client) *Registry {
	return &Registry{SSH: client, open: map[string]Target{}}
}

// Get returns the target id names, opening it the first time.
func (r *Registry) Get(id string) (Target, error) {
	if id == "" || id == "local" {
		return Local{}, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if t, ok := r.open[id]; ok {
		return t, nil
	}
	var t Target
	var err error
	if strings.HasPrefix(id, "node:") {
		t, err = OpenNode(id, r.RelaySocket)
	} else {
		t, err = Open(id, r.SSH)
	}
	if err != nil {
		return nil, err
	}
	r.open[id] = t
	return t, nil
}

// Close closes every open target.
func (r *Registry) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, t := range r.open {
		t.Close()
		delete(r.open, id)
	}
}
