package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/driver/proc"
	"github.com/kheesu/tether/server/node/driver/rpc"
)

// localSocketProcess presents the shared transport to the ordinary Codex
// conversation driver. Closing it disconnects just this client.
type localSocketProcess struct {
	localSocketWriter
	exited chan struct{}
	closed atomic.Bool
	server *proc.Process // nil for the user's shared daemon
}

func (p *localSocketProcess) Exited() <-chan struct{} { return p.exited }
func (p *localSocketProcess) Wait() error {
	<-p.exited
	return nil
}

func (p *localSocketProcess) Close() error {
	p.closed.Store(true)
	return p.ws.CloseNow()
}

func (p *localSocketProcess) ReadLines(handle func([]byte) error) error {
	defer close(p.exited)
	if p.server != nil {
		defer p.server.Terminate()
	}
	for {
		_, msg, err := p.ws.Read(p.ctx)
		if err != nil {
			if p.closed.Load() {
				return nil
			}
			return err
		}
		if err := handle(msg); err != nil {
			return err
		}
	}
}

func startShared(ctx context.Context, socket string, spec driver.Spec) (driver.Conn, error) {
	setup, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ws, err := dialLocalAppServer(setup, socket)
	if err != nil {
		return nil, fmt.Errorf(l10n.T("Connect to the shared Codex App Server: %w"), err)
	}
	p := &localSocketProcess{
		localSocketWriter: localSocketWriter{ctx: context.Background(), ws: ws},
		exited:            make(chan struct{}),
	}
	c := newConn(p, spec)
	c.shared = new(sharedTurnEvents)
	c.endpoint = "unix://" + socket
	c.start()
	return c, nil
}

type sharedCodexMessage struct {
	requestID json.RawMessage
	method    string
	params    json.RawMessage
}

// Both Desktop and Tether can send turns on a shared thread. The App Server
// may deliver their events before the turn/start response, so hold them until
// the response identifies the turn owned by Tether.
type sharedTurnEvents struct {
	mu         sync.Mutex
	admitting  bool
	compacting bool
	turnID     string
	queued     []sharedCodexMessage
}

func (c *conn) sendShared(method string, params any) {
	ctx, cancel := context.WithTimeout(context.Background(), handshakeTimeout)
	defer cancel()
	var current struct {
		Thread struct {
			Status struct{ Type string }
		}
	}
	read := map[string]any{"threadId": c.threadID, "includeTurns": false}
	if err := callInto(ctx, c.peer, "thread/read", read, &current); err != nil {
		if !errors.Is(err, rpc.ErrExited) {
			c.emit(driver.TurnEnded{Err: err})
		}
		return
	}
	if current.Thread.Status.Type == "active" {
		c.emit(driver.TurnEnded{Err: errors.New(l10n.T("Codex is already running this thread. Send again after the current turn finishes"))})
		return
	}

	g := c.shared
	g.mu.Lock()
	g.admitting = true
	g.compacting = false
	g.turnID, g.queued = "", nil
	g.mu.Unlock()

	var res turnNotification
	err := callInto(ctx, c.peer, method, params, &res)
	if err == nil && res.Turn.ID == "" && method != "thread/compact/start" {
		err = errors.New(l10n.T("Codex did not return an accepted turn ID"))
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.admitting = false
	queued := g.queued
	g.queued = nil
	if err != nil {
		if !errors.Is(err, rpc.ErrExited) {
			c.emit(driver.TurnEnded{Err: err})
		}
		return
	}
	g.compacting = method == "thread/compact/start"
	if res.Turn.ID != "" {
		c.acceptSharedTurn(res.Turn.ID)
	}
	for _, msg := range queued {
		if err := c.dispatchShared(msg); err != nil {
			_ = c.p.Close()
			return
		}
	}
}

func (c *conn) acceptSharedTurn(id string) {
	c.shared.turnID = id
	c.shared.compacting = false
	c.setTurn(id)
	c.emit(driver.NativeTurnStarted{ID: id})
}

func (c *conn) sharedMessage(msg sharedCodexMessage) error {
	g := c.shared
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.admitting {
		g.queued = append(g.queued, msg)
		return nil
	}
	return c.dispatchShared(msg)
}

// dispatchShared is called with the gate locked by either the reader or the
// submitting goroutine, so buffered events cannot be overtaken.
func (c *conn) dispatchShared(msg sharedCodexMessage) error {
	if len(msg.requestID) == 0 && (msg.method == "serverRequest/resolved" || msg.method == "account/rateLimits/updated") {
		return c.notification(msg.method, msg.params)
	}
	var ref struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
		Turn     struct {
			ID string `json:"id"`
		} `json:"turn"`
		Item struct {
			Type string `json:"type"`
		} `json:"item"`
	}
	if json.Unmarshal(msg.params, &ref) != nil || ref.ThreadID == "" {
		return nil
	}
	root := ref.ThreadID == c.spec.Resume
	if ref.Turn.ID != "" {
		ref.TurnID = ref.Turn.ID
	}
	// Compact returns no turn ID. Its context-compaction item identifies the
	// operation without treating an unrelated Desktop turn/start as ours.
	if root && c.shared.compacting && ref.TurnID != "" && ref.Item.Type == "contextCompaction" {
		c.acceptSharedTurn(ref.TurnID)
	}
	if root {
		if c.shared.turnID == "" || (ref.TurnID != "" && ref.TurnID != c.shared.turnID) {
			return nil
		}
	} else if c.task(ref.ThreadID) == nil {
		return nil
	}
	if len(msg.requestID) != 0 {
		switch msg.method {
		case "item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval",
			"item/tool/requestUserInput", "mcpServer/elicitation/request":
			return c.request(msg.requestID, msg.method, msg.params)
		default:
			// A different client may provide the capability for this request.
			return nil
		}
	}
	if root && msg.method == "turn/completed" {
		c.shared.turnID = ""
	}
	return c.notification(msg.method, msg.params)
}
