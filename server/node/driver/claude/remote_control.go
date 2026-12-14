package claude

import (
	"encoding/json"
	"net/url"
	"strings"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/l10n"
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
	u.RawQuery, u.Fragment = "", ""
	return u.String()
}

func (c *conn) reportRemoteControl(state *nodev1.ClaudeRemoteControl) {
	c.remoteControl = state
	c.emit(driver.ClaudeRemoteControl{State: state})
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
	c.mu.Lock()
	_, local := c.localMessages[m.UUID]
	active := c.turnActive
	c.mu.Unlock()
	if local || m.IsSynthetic || c.remoteControl == nil || !c.remoteControl.Enabled {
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
	if !active {
		c.beginTurn()
	}
	c.emit(driver.ExternalUserMessage{ID: m.UUID, Text: text})
}
