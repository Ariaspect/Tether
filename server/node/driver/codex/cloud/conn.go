package cloud

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect/v2"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/node/driver"
)

type conn struct {
	client  *client
	id      string
	ctx     context.Context
	cancel  context.CancelFunc
	events  chan driver.Event
	refresh chan struct{}
	waiting atomic.Bool
	mu      sync.Mutex
	active  string
}

func Connect(handle string) (driver.Conn, error) {
	account, id, ok := strings.Cut(handle, "/")
	if !ok || account == "" || id == "" {
		return nil, errors.New("invalid Codex Cloud thread handle")
	}
	c, err := newClient()
	if err != nil {
		return nil, err
	}
	if account != c.account {
		return nil, connect.NewError(connect.CodeFailedPrecondition, l10n.T("Sign in to the original ChatGPT workspace for this Cloud thread"))
	}
	return c.connect(id), nil
}

func (c *client) connect(id string) *conn {
	ctx, cancel := context.WithCancel(context.Background())
	cc := &conn{client: c, id: id, ctx: ctx, cancel: cancel, events: make(chan driver.Event, 16), refresh: make(chan struct{}, 1)}
	go cc.run()
	return cc
}

func (c *conn) Events() <-chan driver.Event { return c.events }
func (c *conn) Err() error                  { return nil }
func (c *conn) Close() error                { c.cancel(); return nil }

func (c *conn) Answer(*nodev1.Item, string, string) error {
	return connect.NewError(connect.CodeUnimplemented, l10n.T("Answer Codex Cloud approvals and questions in the Codex app"))
}

func (c *conn) Apply(driver.Settings) <-chan error {
	done := make(chan error, 1)
	done <- connect.NewError(connect.CodeUnimplemented, l10n.T("Change Cloud session settings in the Codex app"))
	return done
}

func (c *conn) Send(in driver.Input) error {
	_, err := c.SendCloud(in)
	return err
}

func (c *conn) SendCloud(in driver.Input) (string, error) {
	return c.submit(in, 3) // StartIfIdle
}

func (c *conn) Steer(in driver.Input) error {
	_, err := c.submit(in, 1)
	return err
}

func (c *conn) submit(in driver.Input, mode uint64) (string, error) {
	var input []byte
	if strings.TrimSpace(in.Text) != "" {
		txt := appendText(nil, 1, in.Text)
		input = appendBytes(input, 1, appendBytes(nil, 1, txt))
	}
	imageTypes := map[string]bool{"image/png": true, "image/jpeg": true, "image/webp": true, "image/gif": true}
	for _, attachment := range in.Attachments {
		mime, data, ok := driver.ReadImageBase64Limit(attachment, imageTypes, 5<<20)
		if !ok {
			return "", connect.NewError(connect.CodeInvalidArgument, l10n.T("Codex Cloud accepts text and image attachments up to 5 MiB each"))
		}
		uri := appendText(nil, 2, "data:"+mime+";base64,"+data)
		image := appendBytes(nil, 1, uri)
		input = appendBytes(input, 1, appendBytes(nil, 2, image))
	}
	if len(input) == 0 {
		return "", connect.NewError(connect.CodeInvalidArgument, l10n.T("Enter a message or attach an image"))
	}
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", err
	}
	entropy[6] = entropy[6]&0xf | 0x40
	entropy[8] = entropy[8]&0x3f | 0x80
	messageID := fmt.Sprintf("%x-%x-%x-%x-%x", entropy[:4], entropy[4:6], entropy[6:8], entropy[8:10], entropy[10:])
	data := appendText(nil, 4, messageID)
	data = appendBytes(data, 11, input)
	data = appendText(data, 23, c.id)
	data = appendText(data, 25, "user")
	data = appendNumber(data, 30, mode)
	res, err := c.client.call(c.ctx, "AddUserMessage", data)
	c.kick() // Reconcile even if admission was ambiguous.
	if err != nil {
		return "", err
	}
	turn, err := res.child(1)
	if err != nil {
		return "", err
	}
	id, outcome := turn.text(4), res.number(2)
	if res.text(3) != messageID || id == "" || (outcome != 1 && outcome != 2 && outcome != 3) {
		return "", errors.New(l10n.T("Codex Cloud did not confirm the message. Check the conversation before retrying"))
	}
	c.mu.Lock()
	c.active = id
	c.mu.Unlock()
	return id, nil
}

func (c *conn) Interrupt() error {
	c.mu.Lock()
	id := c.active
	c.mu.Unlock()
	if id == "" {
		return connect.NewError(connect.CodeFailedPrecondition, l10n.T("No conversation in progress"))
	}
	data := appendText(nil, 1, c.id)
	data = appendText(data, 2, id)
	_, err := c.client.call(c.ctx, "InterruptTurn", data)
	c.kick()
	return err
}

func (c *conn) kick() {
	select {
	case c.refresh <- struct{}{}:
	default:
	}
}

func (c *conn) emit(event driver.Event) bool {
	select {
	case c.events <- event:
		return true
	case <-c.ctx.Done():
		return false
	}
}

func (c *conn) run() {
	defer close(c.events)
	go c.watch()
	seen := make(map[string]bool)
	ticker := time.NewTicker(12 * time.Second)
	defer ticker.Stop()
	for {
		c.mu.Lock()
		before := c.active
		c.mu.Unlock()
		history, finished, err := c.client.history(c.ctx, c.id, seen)
		var status string
		if err != nil {
			status = err.Error()
		}
		if !c.emit(driver.CloudStatus{Error: status}) {
			return
		}
		if err == nil {
			for _, id := range finished {
				seen[id] = true
			}
			c.mu.Lock()
			if c.active == before && (history.ActiveTurn != "" || before == "" || seen[before]) {
				c.active = history.ActiveTurn
			}
			c.mu.Unlock()
			history.Waiting = c.waiting.Load() && history.ActiveTurn != ""
			if !c.emit(history) {
				return
			}
		}
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
		case <-c.refresh:
			// Group adjacent notifications into one authoritative history read.
			timer := time.NewTimer(750 * time.Millisecond)
			select {
			case <-c.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
}

func (c *conn) watch() {
	for c.ctx.Err() == nil {
		c.watchOnce()
		// History reads continue while the notification stream reconnects.
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (c *conn) watchOnce() {
	ctx, cancel := context.WithTimeout(c.ctx, 15*time.Minute)
	defer cancel()
	res, err := c.client.request(ctx, "Attach", appendText(nil, 1, c.id))
	if err != nil {
		return
	}
	defer res.Body.Close()
	c.kick()
	for {
		frame, err := readFrame(res.Body)
		if err != nil {
			return
		}
		c.notification(frame)
	}
}

func (c *conn) notification(frame []byte) {
	envelope, err := decode(frame)
	if err != nil {
		return
	}
	notification, err := envelope.child(1)
	if err != nil {
		return
	}
	if change, err := notification.child(3); err == nil && len(change) > 0 {
		params, _ := change.child(2)
		if params.text(2) == c.id {
			status, _ := params.child(1)
			active, _ := status.child(4)
			flags, _ := active.child(1)
			c.waiting.Store(len(flags[1]) != 0)
		}
	}
	if len(notification) != 0 {
		c.kick()
	}
}
