package claude

import (
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/l10n"
	"github.com/kheesu/tether/server/internal/version"
	"github.com/kheesu/tether/server/node/driver"
)

func (c *conn) SetRemoteControl(enabled bool, name string) error {
	request := map[string]any{"subtype": "remote_control", "enabled": enabled}
	if enabled {
		request["name"] = name
		request["keep_session_on_exit"] = false
	}
	return c.control(request, func(reply *controlResponse) {
		state := &nodev1.ClaudeRemoteControl{}
		if reply.Subtype == "error" {
			if c.remoteControl != nil {
				state.Enabled, state.SessionUrl = c.remoteControl.Enabled, c.remoteControl.SessionUrl
			}
			state.Error = reply.Error
		} else if enabled {
			var body struct {
				ID    string `json:"bridge_session_id"`
				URL   string `json:"session_url"`
				Epoch *int64 `json:"bridge_epoch"`
			}
			if json.Unmarshal(reply.Response, &body) != nil || body.ID == "" {
				state.Error = l10n.T("Claude did not return a Remote Control session")
			} else {
				state.Enabled, state.SessionUrl = true, claudeSessionURL(body.URL)
				c.remoteEpoch = body.Epoch
			}
		}
		if !state.Enabled {
			c.remoteEpoch = nil
		}
		c.reportRemoteControl(state)
	})
}

func claudeSessionURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "claude.ai" || u.User != nil || !strings.HasPrefix(u.Path, "/code/") {
		return ""
	}
	// The ordinary session page uses the viewer's Claude login. Never publish
	// the CLI's separate connect URL or URL credentials in a Tether snapshot.
	u.RawQuery, u.Fragment, u.ForceQuery = "", "", false
	return u.String()
}

func (c *conn) reportRemoteControl(state *nodev1.ClaudeRemoteControl) {
	c.updateBridge(state)
	c.emit(driver.ClaudeRemoteControl{State: state})
}

// The stream reader is the only writer. InteractiveBridge can also read
// the current connection from the session actor.
func (c *conn) updateBridge(state *nodev1.ClaudeRemoteControl) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bridgeDone != nil && (!state.GetEnabled() || state.GetSessionUrl() != c.remoteControl.GetSessionUrl()) {
		close(c.bridgeDone)
		c.bridgeDone = nil
	}
	c.remoteControl = state
	if state.GetEnabled() && c.bridgeDone == nil {
		c.bridgeDone = make(chan struct{})
	}
}

// --cloud also accepts free text to create a new cloud task. Only pass a
// canonical, credential-free existing-session URL from this connection.
// Interactive attachment is account-gated even on CLIs advertising it.
var attachURL = regexp.MustCompile(`^https://claude\.ai/code/(session_|cse_)[A-Za-z0-9_-]+$`)

func (c *conn) InteractiveBridge(v string) ([]string, <-chan struct{}, error) {
	v = strings.TrimSuffix(v, " (Claude Code)")
	if !version.IsRelease(v) || !strings.HasPrefix(v, "2.") || version.Compare(v, "2.1.337") < 0 {
		return nil, nil, errors.New(l10n.T("Live terminal attachment requires Claude Code 2.1.337 or later in the 2.x series"))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.remoteControl
	if c.bridgeDone == nil || state.GetError() != "" || !attachURL.MatchString(state.GetSessionUrl()) {
		return nil, nil, errors.New(l10n.T("Claude Remote Control has no active session URL for terminal attachment"))
	}
	return []string{"--cloud", state.SessionUrl}, c.bridgeDone, nil
}

func (c *conn) bridgeState(m *message) {
	if c.remoteControl == nil || !c.remoteControl.Enabled || (c.remoteEpoch != nil && m.BridgeEpoch != nil && *m.BridgeEpoch != *c.remoteEpoch) {
		return
	}
	if m.State == "connected" {
		if c.remoteControl.Error != "" {
			c.reportRemoteControl(&nodev1.ClaudeRemoteControl{Enabled: true, SessionUrl: c.remoteControl.SessionUrl})
		}
	} else if m.State == "failed" {
		if m.FailureKind == "recoverable" {
			c.reportRemoteControl(&nodev1.ClaudeRemoteControl{Enabled: true, SessionUrl: c.remoteControl.SessionUrl, Error: m.Detail})
		} else {
			c.remoteEpoch = nil
			c.reportRemoteControl(&nodev1.ClaudeRemoteControl{Error: m.Detail})
		}
	}
}

func (c *conn) remoteUser(m *message) {
	if m.UUID == "" || !m.IsReplay || m.ParentToolUseID != nil {
		return
	}
	if m.IsSynthetic || !c.remoteControl.GetEnabled() || (m.BridgeEpoch != nil && c.remoteEpoch != nil && *m.BridgeEpoch != *c.remoteEpoch) {
		return
	}
	api := m.api()
	var text string
	if json.Unmarshal(api.Content, &text) != nil {
		var parts []string
		for _, block := range api.blocks() {
			if block.Type == "text" {
				parts = append(parts, block.Text)
			}
		}
		text = strings.Join(parts, "\n")
	}
	if strings.TrimSpace(text) == "" {
		return
	}
	// A bridge reconnect can replay an already completed prompt. Suppress
	// it before beginTurn so a duplicate cannot reopen the turn.
	if !c.rememberUser(m.UUID) {
		return
	}
	c.mu.Lock()
	if !c.turnActive {
		c.beginTurnLocked()
	}
	c.mu.Unlock()
	c.emit(driver.ExternalUserMessage{ID: m.UUID, Text: text})
}
