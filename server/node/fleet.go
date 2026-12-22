package node

import (
	"cmp"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
)

const (
	fleetBlockStart = "<!-- tether:fleet-instructions:start -->"
	fleetBlockEnd   = "<!-- tether:fleet-instructions:end -->"
)

var validFleetSkillID = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// SyncFleetConfig persists hub-pushed global instructions, skills, and shared
// plugin defaults, then materializes them onto this node.
func (n *Node) SyncFleetConfig(ctx context.Context, next *nodev1.FleetConfig) error {
	cfg := proto.Clone(cmp.Or(next, new(nodev1.FleetConfig))).(*nodev1.FleetConfig)
	for _, sk := range cfg.Skills {
		sk.Id = strings.ToLower(strings.TrimSpace(sk.Id))
		if !validFleetSkillID.MatchString(sk.Id) || sk.Id == "tether-delegation" {
			return connect.Errorf(connect.CodeInvalidArgument, "invalid fleet skill id %q", sk.Id)
		}
	}

	n.settings.mu.Lock()
	defer n.settings.mu.Unlock()
	if err := n.store.PutFleetConfig(cfg); err != nil {
		return err
	}
	prev := n.settings.fleet
	n.settings.fleet = cfg

	n.applyFleetLocked(prev, cfg)
	n.applyPluginsLocked(n.settings.current, cfg)
	return nil
}

// RemoteFileWritePolicy returns the effective cross-machine file write policy,
// defaulting to PROMPT when unset.
func (n *Node) RemoteFileWritePolicy() nodev1.RemoteFileWritePolicy {
	n.settings.mu.Lock()
	defer n.settings.mu.Unlock()
	p := n.settings.fleet.GetRemoteFileWritePolicy()
	if p == nodev1.RemoteFileWritePolicy_REMOTE_FILE_WRITE_POLICY_UNSPECIFIED {
		return nodev1.RemoteFileWritePolicy_REMOTE_FILE_WRITE_POLICY_PROMPT
	}
	return p
}

func (n *Node) applyFleetLocked(prev, cur *nodev1.FleetConfig) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return
	}
	syncFleetSkills(home, prev, cur)
	var detected map[string]bool
	if n.sessions != nil {
		detected = n.sessions.KnownAgents()
	}
	syncFleetInstructions(home, detected, cur.GetGlobalInstructions())
}

func syncFleetSkills(homeDir string, prev, cur *nodev1.FleetConfig) {
	roots := []string{
		filepath.Join(homeDir, ".agents", "skills"),
		filepath.Join(homeDir, ".claude", "skills"),
	}
	active := make(map[string]bool)
	for _, sk := range cur.GetSkills() {
		id := strings.ToLower(strings.TrimSpace(sk.Id))
		if !validFleetSkillID.MatchString(id) || id == "tether-delegation" {
			continue
		}
		if !sk.Enabled || strings.TrimSpace(sk.Content) == "" {
			for _, root := range roots {
				removeManagedSkill(filepath.Join(root, id))
			}
			continue
		}
		active[id] = true
		for _, root := range roots {
			dir := filepath.Join(root, id)
			if err := installManagedSkill(dir, sk.Content); err != nil {
				slog.Warn("install fleet skill", "skill", id, "dir", dir, "err", err)
			}
		}
	}
	for _, sk := range prev.GetSkills() {
		id := strings.ToLower(strings.TrimSpace(sk.Id))
		if id == "" || active[id] || !validFleetSkillID.MatchString(id) || id == "tether-delegation" {
			continue
		}
		for _, root := range roots {
			removeManagedSkill(filepath.Join(root, id))
		}
	}
}

type globalInstructionTarget struct {
	agent string
	path  string
}

func globalInstructionTargets(home string) []globalInstructionTarget {
	return []globalInstructionTarget{
		{agent: "claude", path: filepath.Join(home, ".claude", "CLAUDE.md")},
		{agent: "codex", path: filepath.Join(home, ".codex", "AGENTS.md")},
		{agent: "antigravity", path: filepath.Join(home, ".gemini", "GEMINI.md")},
		{agent: "opencode", path: filepath.Join(home, ".config", "opencode", "AGENTS.md")},
	}
}

func syncFleetInstructions(home string, detected map[string]bool, instructions string) {
	body := strings.TrimSpace(instructions)
	for _, t := range globalInstructionTargets(home) {
		_, fileErr := os.Stat(t.path)
		_, dirErr := os.Stat(filepath.Dir(t.path))
		if body == "" {
			// Only touch files that already exist when clearing the block.
			if fileErr != nil {
				continue
			}
		} else if !detected[t.agent] && fileErr != nil && dirErr != nil {
			// Skip agents that are neither installed nor initialized on this machine.
			continue
		}
		if err := upsertManagedBlock(t.path, body); err != nil {
			slog.Warn("sync fleet global instructions", "path", t.path, "err", err)
		}
	}
}

// upsertManagedBlock inserts, updates, or removes the fenced fleet-instructions
// block in path while preserving all user-authored text outside the markers.
func upsertManagedBlock(path, body string) error {
	var existing string
	if raw, err := os.ReadFile(path); err == nil {
		existing = string(raw)
	} else if !os.IsNotExist(err) {
		return err
	}

	next, changed := spliceManagedBlock(existing, body)
	if !changed {
		return nil
	}
	if strings.TrimSpace(next) == "" {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeFileAtomic(path, []byte(next), 0o644)
}

func spliceManagedBlock(existing, body string) (string, bool) {
	startIdx := strings.Index(existing, fleetBlockStart)
	endIdx := -1
	if startIdx >= 0 {
		if rel := strings.Index(existing[startIdx+len(fleetBlockStart):], fleetBlockEnd); rel >= 0 {
			endIdx = startIdx + len(fleetBlockStart) + rel + len(fleetBlockEnd)
		}
	}

	if body == "" {
		if startIdx < 0 || endIdx < 0 {
			return existing, false
		}
		before := strings.TrimRight(existing[:startIdx], "\r\n")
		after := strings.TrimLeft(existing[endIdx:], "\r\n")
		var out string
		switch {
		case before != "" && after != "":
			out = before + "\n\n" + after
		case before != "":
			out = before + "\n"
		case after != "":
			out = after
		}
		return out, out != existing
	}

	block := fleetBlockStart + "\n" + body + "\n" + fleetBlockEnd
	var out string
	if startIdx >= 0 && endIdx >= 0 {
		out = existing[:startIdx] + block + existing[endIdx:]
		if !strings.HasSuffix(out, "\n") {
			out += "\n"
		}
	} else if strings.TrimSpace(existing) == "" {
		out = block + "\n"
	} else {
		out = strings.TrimRight(existing, "\r\n") + "\n\n" + block + "\n"
	}
	return out, out != existing
}
