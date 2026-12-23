package node

import (
	"context"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/ports"
	wstarget "github.com/kheesu/tether/server/node/target"
)

type targetService struct {
	wstarget.Service
	n *Node
}

// Scan only this machine's processes, matching against the runner's paths.
// Calling WatchPorts here would recurse into other workspace targets.
func (s targetService) ScanPorts(ctx context.Context, req *nodev1.ScanPortsRequest) (*nodev1.ScanPortsResponse, error) {
	list, err := ports.Scan(ctx, req.Workspaces, s.n.excludedPortPIDs())
	if err != nil {
		return nil, err
	}
	out := &nodev1.ScanPortsResponse{}
	for _, p := range list {
		if p.Workspace != "" {
			out.Ports = append(out.Ports, p)
		}
	}
	return out, nil
}

func (s targetService) StopPort(ctx context.Context, req *nodev1.StopPortRequest) (*nodev1.StopPortResponse, error) {
	_, err := (portService{s.n}).KillPort(ctx, &nodev1.KillPortRequest{Pid: req.Pid})
	if err != nil {
		return nil, err
	}
	return &nodev1.StopPortResponse{}, nil
}
