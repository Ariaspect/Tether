package hub

import (
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"strings"

	rpc "github.com/kheesu/tether/server/gen/tether/node/v1/nodev1connect"
	"github.com/kheesu/tether/server/internal/sockpath"
)

// The hub and local daemon share an owner. Only the owner has access to
// this socket. No incoming node link is mounted on the relay.
func (h *Hub) startRelay(root string) error {
	path := sockpath.Relay(root)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return errors.New("target relay path is occupied")
		}
		if c, e := net.Dial("unix", path); e == nil {
			c.Close()
			return errors.New("target relay already running")
		}
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err = os.Chmod(path, 0600); err != nil {
		l.Close()
		return err
	}
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	h.relay = &http.Server{Protocols: protocols, Handler: http.HandlerFunc(h.serveTarget)}
	go h.relay.Serve(l)
	return nil
}

func (h *Hub) serveTarget(w http.ResponseWriter, r *http.Request) {
	id, method, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	procedure := "/" + method
	if id == "" || id == h.localNode {
		http.Error(w, "forbidden", 403)
		return
	}
	if !h.nodes.TargetAvailable(id) {
		http.Error(w, "target offline or incompatible", 503)
		return
	}
	if r.Method == "HEAD" && method == "status" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != "POST" {
		http.Error(w, "forbidden", 403)
		return
	}
	switch procedure {
	case rpc.TargetServiceResolveProcedure, rpc.TargetServiceMakeTempProcedure,
		rpc.TargetServiceStartProcessProcedure, rpc.TargetServiceAttachProcessProcedure, rpc.TargetServiceSignalProcessProcedure,
		rpc.TargetServiceExecProcedure, rpc.TargetServiceFilesProcedure,
		rpc.TargetServiceScanPortsProcedure, rpc.TargetServiceStopPortProcedure,
		rpc.PreviewServiceDialProcedure:
	default:
		http.Error(w, "forbidden", 403)
		return
	}
	client, err := h.nodes.HTTPClient(id)
	if err != nil {
		http.Error(w, "target unavailable", 503)
		return
	}
	proxy := httputil.ReverseProxy{Transport: client.Transport, FlushInterval: -1, Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.URL.Scheme = "http"
		p.Out.URL.Host = "node"
		p.Out.Host = "node"
		p.Out.URL.Path = procedure
		p.Out.URL.RawPath = ""
		p.Out.Header.Del("Authorization")
		p.Out.Header.Del("Cookie")
	}}
	proxy.ServeHTTP(w, r)
}
