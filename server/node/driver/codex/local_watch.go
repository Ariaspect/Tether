package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/kheesu/tether/server/node/driver/rpc"
)

// WatchLocalThread joins the socket used by Codex's SSH connection on this
// node. Resume subscribes the client without sending any execution overrides.
func (d *Driver) WatchLocalThread(ctx context.Context, handle string, attached, changed func()) error {
	socket, err := localAppServerSocket()
	if err != nil {
		return err
	}
	return watchThreadSocket(ctx, socket, handle, attached, changed)
}

func localAppServerSocket() (string, error) {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(userHome, ".codex")
	}
	return filepath.Join(home, "app-server-control", "app-server-control.sock"), nil
}

func dialLocalAppServer(ctx context.Context, socket string) (*websocket.Conn, error) {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	w, _, err := websocket.Dial(ctx, "ws://localhost/rpc", &websocket.DialOptions{HTTPClient: &http.Client{Transport: transport}})
	if err != nil {
		return nil, err
	}
	w.SetReadLimit(64 << 20)
	return w, nil
}

func watchThreadSocket(ctx context.Context, socket, handle string, attached, changed func()) error {
	setup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	w, err := dialLocalAppServer(setup, socket)
	if err != nil {
		return err
	}
	defer w.CloseNow()
	exited := make(chan struct{})
	done := make(chan error, 1)
	peer := rpc.New(localSocketWriter{ctx, w}, exited, "")
	go func() {
		defer close(exited)
		handler := localThreadNotifications{handle: handle, changed: changed}
		for {
			_, data, err := w.Read(ctx)
			if err == nil {
				err = peer.Dispatch(data, handler)
			}
			if err != nil {
				done <- err
				return
			}
		}
	}()
	if err := initialize(setup, peer); err != nil {
		return err
	}
	if _, err := resumeSharedThread(setup, peer, handle); err != nil {
		return err
	}
	attached()
	return <-done
}

func resumeSharedThread(ctx context.Context, peer *rpc.Peer, handle string) (*threadResponse, error) {
	var res threadResponse
	params := struct {
		ThreadID     string `json:"threadId"`
		ExcludeTurns bool   `json:"excludeTurns"`
	}{handle, true}
	if err := callInto(ctx, peer, "thread/resume", params, &res); err != nil {
		return nil, err
	}
	if res.Thread.ID != handle {
		return nil, fmt.Errorf("codex app server resumed a different thread")
	}
	return &res, nil
}

type localSocketWriter struct {
	ctx context.Context
	ws  *websocket.Conn
}

func (w localSocketWriter) WriteJSON(value any) error {
	ctx, cancel := context.WithTimeout(w.ctx, 5*time.Second)
	defer cancel()
	return wsjson.Write(ctx, w.ws, value)
}

type localThreadNotifications struct {
	handle  string
	changed func()
}

func (n localThreadNotifications) Notification(method string, params json.RawMessage) error {
	var event struct {
		ThreadID string `json:"threadId"`
		Item     struct {
			Type string `json:"type"`
		} `json:"item"`
	}
	switch method {
	case "turn/completed", "item/completed":
		if json.Unmarshal(params, &event) == nil && event.ThreadID == n.handle &&
			(method == "turn/completed" || event.Item.Type == "userMessage" || event.Item.Type == "agentMessage") {
			n.changed()
		}
	}
	return nil
}

// The interactive client owns approval and input requests for this turn.
func (localThreadNotifications) Request(json.RawMessage, string, json.RawMessage) error {
	return nil
}
