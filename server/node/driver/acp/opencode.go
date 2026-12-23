package acp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/ids"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/internal/version"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/driver/proc"
)

// OpenCode's ACP process uses a private server that a TUI cannot join.
// While linked, both clients use the v2 session API on one loopback server.
func (d *Driver) NativePolicy(v string) driver.NativePolicy {
	v = strings.TrimPrefix(v, "opencode v")
	if d.agent.ID == "opencode" && strings.HasPrefix(v, "2.") && version.IsRelease(v) && version.Compare(v, "2.5.1") >= 0 {
		return driver.NativePolicy{Mode: driver.NativeLive, ReleaseIdle: true}
	}
	if d.InteractiveResumeArgs("") == nil {
		return driver.NativePolicy{Mode: driver.NativeStandalone}
	}
	return driver.NativePolicy{Mode: driver.NativeResume}
}

type openCodeConn struct {
	ctx                        context.Context
	cancel                     context.CancelFunc
	server                     *proc.Process
	client                     http.Client
	address, password, session string
	// Reuse the ACP renderer for streaming parts and tool calls. Only the
	// event reader writes to it, including events from web-originated turns.
	render      *conn
	prefix      string
	inbox       map[string]string
	permissions map[string]*nodev1.Item
	usage       driver.Usage
	running     bool
	err         error
}

func newOpenCodeConn(ctx context.Context, session, password string) *openCodeConn {
	render := newRenderer()
	render.agentID = "opencode"
	return &openCodeConn{
		ctx:      ctx,
		session:  session,
		password: password,
		client: http.Client{
			Transport:     &http.Transport{ResponseHeaderTimeout: 10 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		prefix:      "msg_" + ids.New() + "_",
		inbox:       make(map[string]string),
		permissions: make(map[string]*nodev1.Item),
		render:      render,
	}
}

func (d *Driver) startOpenCode(ctx context.Context, spec driver.Spec) (driver.Conn, error) {
	if !strings.HasPrefix(spec.Resume, "ses_") || strings.ContainsAny(spec.Resume, "/?#") {
		return nil, errors.New(l10n.T("OpenCode did not open the selected session"))
	}
	password := rand.Text()
	env := append([]string{"OPENCODE_PASSWORD=" + password}, spec.Env...)
	p, err := proc.StartWithEnv(spec.Cwd, env, d.agent.Command, "serve", "--stdio", "--port", "0", "--hostname", "127.0.0.1")
	if err != nil {
		return nil, err
	}
	// The server leases its lifetime to stdin. Drain stdout after readiness.
	ready := make(chan string, 1)
	go func() {
		first := true
		_ = p.ReadLines(func(line []byte) error {
			if first {
				first = false
				var r struct{ URL string }
				_ = json.Unmarshal(line, &r)
				ready <- r.URL
			}
			return nil
		})
		close(ready)
	}()
	life, cancel := context.WithCancel(context.Background())
	c := newOpenCodeConn(life, spec.Resume, password)
	c.cancel, c.server = cancel, p
	started := false
	defer func() {
		if !started {
			cancel()
			p.Close()
			c.client.CloseIdleConnections()
		}
	}()
	setup, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	select {
	case c.address = <-ready:
	case <-setup.Done():
		return nil, setup.Err()
	}
	if c.address == "" {
		return nil, errors.New(l10n.T("OpenCode did not start its local server"))
	}
	u, err := url.Parse(c.address)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || u.User != nil || u.RequestURI() != "/" {
		return nil, errors.New(l10n.T("OpenCode returned an invalid local server address"))
	}
	c.address = "http://" + u.Host
	// Verify the handle before launching the TUI: --session alone creates
	// a new session when the requested ID isn't present.
	body, err := c.request(setup, "GET", c.path(), nil)
	if err != nil {
		return nil, err
	}
	var res struct{ Data struct{ ID string } }
	err = json.NewDecoder(body).Decode(&res)
	body.Close()
	if err != nil || res.Data.ID != c.session {
		return nil, errors.New(l10n.T("OpenCode did not open the selected session"))
	}
	if err := c.apply(spec.Settings); err != nil {
		return nil, err
	}
	stream, err := c.request(life, "GET", "/api/event", nil)
	if err != nil {
		return nil, err
	}
	started = true
	go c.run(stream)
	return c, nil
}

func (c *openCodeConn) InteractiveClient(context.Context) ([]string, []string, error) {
	return []string{"--server", c.address}, []string{"OPENCODE_PASSWORD=" + c.password}, nil
}

func (c *openCodeConn) Events() <-chan driver.Event { return c.render.events }

func (c *openCodeConn) Err() error { return c.err }

func (c *openCodeConn) Close() error {
	c.cancel()
	return nil
}

func (c *openCodeConn) path() string { return "/api/session/" + url.PathEscape(c.session) }

func (c *openCodeConn) request(ctx context.Context, method, path string, data any) (io.ReadCloser, error) {
	var buf bytes.Buffer
	if data != nil {
		if err := json.NewEncoder(&buf).Encode(data); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.address+path, &buf)
	if err != nil {
		return nil, err
	}
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.SetBasicAuth("opencode", c.password)
	res, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	if path == "/api/event" && res.StatusCode == http.StatusOK && !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		res.Body.Close()
		return nil, errors.New(l10n.T("The OpenCode event stream closed"))
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		res.Body.Close()
		return nil, fmt.Errorf(l10n.T("OpenCode request failed (HTTP %d)"), res.StatusCode)
	}
	return res.Body, nil
}

func (c *openCodeConn) post(action string, data any) error {
	ctx, stop := context.WithTimeout(c.ctx, 10*time.Second)
	defer stop()
	body, err := c.request(ctx, "POST", c.path()+"/"+action, data)
	if err != nil {
		return err
	}
	defer body.Close()
	_, err = io.Copy(io.Discard, body)
	return err
}

func (c *openCodeConn) Send(in driver.Input) error {
	// The server echoes the submitted id even before the POST returns.
	// A connection-specific prefix distinguishes it from native messages.
	data := map[string]any{"id": c.prefix + ids.New(), "text": in.Text}
	if len(in.Attachments) > 0 {
		files := make([]map[string]string, 0, len(in.Attachments))
		for _, a := range in.Attachments {
			files = append(files, map[string]string{"name": a.Name, "uri": (&url.URL{Scheme: "file", Path: a.Path}).String()})
		}
		data["files"] = files
	}
	return c.post("prompt", data)
}

func (c *openCodeConn) Interrupt() error { return c.post("interrupt", nil) }

func (c *openCodeConn) Answer(prompt *nodev1.Item, option, text string) error {
	id, ok := strings.CutPrefix(prompt.Id, "oc-permission-")
	if !ok || (option != "once" && option != "always" && option != "reject") {
		return driver.ErrPromptNotPending
	}
	return c.post("permission/"+url.PathEscape(id)+"/reply", map[string]string{"decision": option, "message": text})
}

func (c *openCodeConn) Apply(s driver.Settings) <-chan error {
	done := make(chan error, 1)
	go func() { done <- c.apply(s) }()
	return done
}

func (c *openCodeConn) apply(s driver.Settings) error {
	if provider, model, ok := strings.Cut(s.Model, "/"); ok {
		ref := map[string]string{"providerID": provider, "id": model}
		if effort := s.Options["effort"]; effort != "" && effort != "default" && effort != emptyChoice {
			ref["variant"] = effort
		}
		if err := c.post("model", map[string]any{"model": ref}); err != nil {
			return err
		}
	}
	if s.Mode != "" {
		return c.post("agent", map[string]string{"agent": s.Mode})
	}
	return nil
}

func (c *openCodeConn) run(stream io.ReadCloser) {
	defer close(c.render.events)
	defer c.client.CloseIdleConnections()
	defer c.server.Close()
	defer stream.Close()
	defer c.cancel()
	err := c.readEvents(stream)
	if c.ctx.Err() == nil {
		c.err = errors.Join(errors.New(l10n.T("The OpenCode event stream closed")), err)
	}
}

func (c *openCodeConn) readEvents(stream io.Reader) error {
	scan := bufio.NewScanner(stream)
	scan.Buffer(nil, 32<<20)
	for scan.Scan() {
		data, ok := bytes.CutPrefix(scan.Bytes(), []byte("data:"))
		if !ok {
			continue
		}
		var event openCodeEvent
		if json.Unmarshal(data, &event) == nil && event.Data.SessionID == c.session {
			c.event(&event)
		}
	}
	return scan.Err()
}
