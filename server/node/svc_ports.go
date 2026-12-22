package node

import (
	"context"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/node/ports"
	wstarget "github.com/kheesu/tether/server/node/target"

	"github.com/kheesu/tether/server/internal/l10n"
)

type portService struct{ n *Node }

// remoteScanTimeout bounds a scan of a remote workspace's host.
const remoteScanTimeout = 5 * time.Second

func (s portService) WatchPorts(ctx context.Context, _ *nodev1.WatchPortsRequest, stream nodev1connect.PortServiceWatchPortsServerStream) error {
	var prev []*nodev1.ListeningPort
	ticker := time.NewTicker(ports.ScanInterval)
	defer ticker.Stop()
	for first := true; ; first = false {
		if !first {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
			}
		}
		list, err := s.scan(ctx)
		if err != nil {
			return err
		}
		if !first && ports.Equal(prev, list) {
			continue
		}
		prev = list
		if err := stream.Send(&nodev1.WatchPortsResponse{Ports: list}); err != nil {
			return err
		}
	}
}

// scan lists the servers on this node and, forwarded to its loopback, those
// of remote workspaces. A host that can't be reached has no servers: it may
// be asleep, which is no reason to hide this node's.
func (s portService) scan(ctx context.Context) ([]*nodev1.ListeningPort, error) {
	var local []*nodev1.Workspace
	remote := map[string][]*nodev1.Workspace{}
	for _, ws := range s.n.workspaces.list() {
		if ws.Target == "" {
			local = append(local, ws)
		} else {
			remote[ws.Target] = append(remote[ws.Target], ws)
		}
	}
	var (
		mu  sync.Mutex
		far []*nodev1.ListeningPort
		wg  sync.WaitGroup
	)
	for id, wss := range remote {
		t, err := s.n.targets.Get(id)
		if err != nil {
			continue
		}
		wg.Go(func() {
			// A host that doesn't answer soon holds back the whole list.
			ctx, cancel := context.WithTimeout(ctx, remoteScanTimeout)
			defer cancel()
			var list []*nodev1.ListeningPort
			if relay, ok := t.(*wstarget.Node); ok {
				res, e := relay.Relay().ScanPorts(ctx, &nodev1.ScanPortsRequest{Workspaces: wss})
				err = e
				for _, p := range res.GetPorts() {
					if p.Workspace != "" {
						p.Host = id
						p.RemotePort = p.Port
						list = append(list, p)
					}
				}
			} else {
				list, err = ports.ScanTarget(ctx, t, wss)
			}
			if err != nil {
				slog.Debug("scan ports", "target", id, "err", err)
				return
			}
			for _, p := range list {
				if relay, ok := t.(*wstarget.Node); ok {
					p.Port, err = s.n.forwards.ensureNode(relay, p.RemotePort)
				} else {
					p.Port, err = s.n.forwards.ensure(p.Host, p.RemotePort)
				}
				if err != nil {
					slog.Warn("forward port", "target", id, "port", p.RemotePort, "err", err)
					continue
				}
				mu.Lock()
				far = append(far, p)
				mu.Unlock()
			}
		})
	}
	list, err := ports.Scan(ctx, local, s.n.excludedPortPIDs())
	wg.Wait()
	if err != nil {
		return nil, err
	}
	s.n.forwards.prune()
	slices.SortFunc(far, func(a, b *nodev1.ListeningPort) int { return int(a.Port) - int(b.Port) })
	return append(list, far...), nil
}

func (s portService) KillPort(ctx context.Context, req *nodev1.KillPortRequest) (*nodev1.KillPortResponse, error) {
	if req.Workspace != "" {
		t, _, err := s.n.workspaces.Place(req.Workspace)
		if err != nil {
			return nil, err
		}
		if relay, ok := t.(*wstarget.Node); ok {
			_, err := relay.Relay().StopPort(ctx, &nodev1.StopPortRequest{Pid: req.Pid})
			return &nodev1.KillPortResponse{}, err
		}
		if _, local := t.(wstarget.Local); !local {
			return &nodev1.KillPortResponse{}, ports.KillTarget(ctx, t, req.Pid)
		}
	}
	if int(req.Pid) == os.Getpid() {
		return nil, connect.NewError(connect.CodePermissionDenied, l10n.T("The node daemon can't be stopped"))
	}
	return &nodev1.KillPortResponse{}, ports.Kill(req.Pid)
}
