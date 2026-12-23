package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/internal/version"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/driver/proc"
)

// The native TUI and Tether can share one writer on these CLI versions.
// Older versions and unknown wrappers keep their stdio transport.
func (d *Driver) NativePolicy(v string) driver.NativePolicy {
	v = strings.TrimPrefix(v, "codex-cli ")
	if runtime.GOOS != "windows" && version.IsRelease(v) && version.Compare(v, "0.177.4") >= 0 {
		return driver.NativePolicy{Mode: driver.NativeLive, StartServer: true}
	}
	return driver.NativePolicy{Mode: driver.NativeResume, ReleaseIdle: true}
}

// Each Tether session needs its own server to retain the session's environment
// (including its orchestration credentials) and working directory.
func (d *Driver) startInteractiveServer(ctx context.Context, spec driver.Spec) (driver.Conn, error) {
	dir, err := os.MkdirTemp("", "tether-codex-")
	if err != nil {
		return nil, err
	}
	socket := filepath.Join(dir, "app.sock")
	server, err := proc.StartWithEnv(spec.Cwd, spec.Env, d.Bin, "app-server", "--listen", "unix://"+socket)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	go func() {
		<-server.Exited()
		os.RemoveAll(dir)
	}()
	setup, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for {
		ws, err := dialLocalAppServer(setup, socket)
		if err == nil {
			p := &localSocketProcess{
				localSocketWriter: localSocketWriter{ctx: context.Background(), ws: ws},
				exited:            make(chan struct{}),
				server:            server,
			}
			c := newConn(p, spec)
			c.endpoint = "unix://" + socket
			c.start()
			return c, nil
		}
		select {
		case <-server.Exited():
			return nil, errors.Join(errors.New(l10n.T("Codex App Server exited before listening")), server.Wait())
		case <-setup.Done():
			server.Terminate()
			return nil, fmt.Errorf(l10n.T("Connect to the shared Codex App Server: %w"), err)
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// Wait for thread/resume before allowing a second client to attach.
func (c *conn) InteractiveClient(ctx context.Context) ([]string, []string, error) {
	if c.endpoint == "" {
		return nil, nil, nil
	}
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-c.ready:
		return []string{"--remote", c.endpoint}, nil, c.readyErr
	}
}

func (c *conn) terminalInput(item threadItem) {
	// Tether omits clientId. The TUI tags its messages, including steers.
	if item.ClientID == "" || item.ID == "" {
		return
	}
	var parts []userInput
	if json.Unmarshal(item.Content, &parts) != nil {
		return
	}
	var text []string
	for _, part := range parts {
		switch part.Type {
		case "text":
			text = append(text, part.Text)
		case "localImage":
			text = append(text, part.Path)
		case "image":
			text = append(text, "[image]")
		case "skill", "mention":
			text = append(text, part.Name)
		}
	}
	c.emit(driver.ExternalUserMessage{ID: item.ID, Text: strings.Join(text, "\n")})
}
