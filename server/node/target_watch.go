package node

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	wstarget "github.com/kheesu/tether/server/node/target"
)

const (
	// targetCheckInterval is how often the machines of remote workspaces
	// are checked; targetCheckTimeout bounds one check.
	targetCheckInterval = 30 * time.Second
	targetCheckTimeout  = 20 * time.Second
)

// targetWatch checks that the machines of remote workspaces answer and
// gives their workspaces the result, which clients show.
type targetWatch struct {
	w       *workspaces
	targets *wstarget.Registry
	stop    chan struct{}
	done    chan struct{}
}

func newTargetWatch(w *workspaces, targets *wstarget.Registry) *targetWatch {
	tw := &targetWatch{w: w, targets: targets, stop: make(chan struct{}), done: make(chan struct{})}
	go tw.run()
	return tw
}

func (tw *targetWatch) run() {
	defer close(tw.done)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-tw.stop; cancel() }()
	ticker := time.NewTicker(targetCheckInterval)
	defer ticker.Stop()
	nodes := time.NewTicker(3 * time.Second)
	defer nodes.Stop()
	tw.check(ctx)
	for {
		select {
		case <-tw.stop:
			return
		case <-nodes.C:
			tw.checkKind(ctx, true)
		case <-ticker.C:
			tw.checkKind(ctx, false)
		}
	}
}

func (tw *targetWatch) check(ctx context.Context) {
	tw.checkKind(ctx, true)
	tw.checkKind(ctx, false)
}

// Node targets only need a registry lookup. SSH hosts still run a probe.
func (tw *targetWatch) checkKind(ctx context.Context, node bool) {
	seen := map[string]bool{}
	var wg sync.WaitGroup
	for _, ws := range tw.w.list() {
		if strings.HasPrefix(ws.Target, "node:") != node || ws.Target == "" || seen[ws.Target] {
			continue
		}
		seen[ws.Target] = true
		id := ws.Target
		wg.Go(func() {
			status := &nodev1.TargetStatus{Reachable: true}
			t, err := tw.targets.Get(id)
			if n, ok := t.(*wstarget.Node); ok {
				err = n.Check(ctx)
			} else if err == nil {
				ctx, cancel := context.WithTimeout(ctx, targetCheckTimeout)
				var res wstarget.Result
				res, err = wstarget.Run(ctx, t, wstarget.ExecSpec{Argv: []string{"true"}})
				cancel()
				if err == nil && res.Code != 0 {
					status.Reachable, status.Error = false, cmp.Or(strings.TrimSpace(string(res.Stderr)), fmt.Sprintf("ssh exited with status %d", res.Code))
				}
			}
			if err != nil {
				status.Reachable, status.Error = false, err.Error()
			}
			if ctx.Err() != nil {
				return
			}
			status.CheckTime = timestamppb.Now()
			tw.w.setTargetStatus(id, status)
		})
	}
	wg.Wait()
}

func (tw *targetWatch) Close() {
	close(tw.stop)
	<-tw.done
}

// setTargetStatus gives the workspaces on target its status, publishing
// those whose reachability or error changed.
func (w *workspaces) setTargetStatus(target string, status *nodev1.TargetStatus) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, ws := range w.byID {
		if ws.Target != target {
			continue
		}
		old := ws.TargetStatus
		changed := old == nil || old.Reachable != status.Reachable || old.Error != status.Error
		ws = proto.Clone(ws).(*nodev1.Workspace)
		ws.TargetStatus = status
		w.byID[id] = ws
		if changed {
			w.publish(&nodev1.Event{Kind: &nodev1.Event_Workspace{Workspace: &nodev1.WorkspaceChanged{Workspace: ws}}})
		}
	}
}
