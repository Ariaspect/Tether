package codex

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

	"google.golang.org/protobuf/proto"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/driver/rpc"

	"github.com/kheesu/tether/server/internal/l10n"
)

// app-server has no slash commands. Clients send "/name args" to every
// agent; the driver turns Codex's own two into their requests and a skill's
// name into a skill input.

var builtins = []*nodev1.SlashCommand{
	{Name: "compact", Description: l10n.T("Compact the conversation context")},
	{Name: "review", Description: l10n.T("Review uncommitted changes"), ArgumentHint: l10n.T("<optional review instructions>")},
}

func listSkills(ctx context.Context, peer *rpc.Peer, cwd string) ([]skill, error) {
	var res skillsListResponse
	if err := callInto(ctx, peer, "skills/list", skillsListParams{Cwds: []string{cwd}}, &res); err != nil {
		return nil, err
	}
	var out []skill
	for _, entry := range res.Data {
		for _, s := range entry.Skills {
			if s.Enabled && !slices.ContainsFunc(builtins, func(b *nodev1.SlashCommand) bool { return b.Name == s.Name }) {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// commands lists the builtins, then the skills.
func commands(skills []skill) []*nodev1.SlashCommand {
	var list []*nodev1.SlashCommand
	for _, b := range builtins {
		list = append(list, proto.Clone(b).(*nodev1.SlashCommand))
	}
	for _, s := range skills {
		list = append(list, &nodev1.SlashCommand{Name: s.Name, Description: skillDescription(s)})
	}
	return list
}

func skillDescription(s skill) string {
	var short string
	switch {
	case s.Interface != nil && s.Interface.ShortDescription != nil:
		short = *s.Interface.ShortDescription
	case s.ShortDescription != nil:
		short = *s.ShortDescription
	}
	return cmp.Or(short, s.Description)
}

// loadSkills learns the skills of the conversation's directory and reports
// the commands. Without skills/list the client offers Agent.commands.
func (c *conn) loadSkills() {
	skills, err := listSkills(context.Background(), c.peer, c.spec.Cwd)
	if err != nil {
		return
	}
	paths := make(map[string]string, len(skills))
	for _, s := range skills {
		paths[s.Name] = s.Path
	}
	c.mu.Lock()
	c.skills = paths
	c.mu.Unlock()
	c.emit(driver.Commands{List: commands(skills)})
}

// slashCommand splits "/name args" into the name and the trimmed args.
func slashCommand(text string) (name, args string, ok bool) {
	rest, ok := strings.CutPrefix(text, "/")
	if !ok {
		return "", "", false
	}
	name, args = rest, ""
	if i := strings.IndexFunc(rest, unicode.IsSpace); i >= 0 {
		name, args = rest[:i], strings.TrimSpace(rest[i:])
	}
	return name, args, name != ""
}

var codexImageTypes = map[string]bool{
	"image/png":  true,
	"image/jpeg": true,
	"image/gif":  true,
	"image/webp": true,
	"image/bmp":  true,
}

// turnRequest is the request that starts the turn the user's input asks for.
func (c *conn) turnRequest(in driver.Input, s driver.Settings) (method string, params any) {
	name, args, ok := slashCommand(in.Text)
	if c.spec.Remote == nil && len(in.Attachments) == 0 {
		switch {
		case ok && name == "compact":
			return "thread/compact/start", threadRef{ThreadID: c.threadID}
		case ok && name == "review":
			target := reviewTarget{Type: "uncommittedChanges"}
			if args != "" {
				target = reviewTarget{Type: "custom", Instructions: args}
			}
			return "review/start", reviewStartParams{ThreadID: c.threadID, Target: target}
		}
	}
	p := turnParams(c.threadID, c.buildUserInputs(in), s, c.threadModel, c.summary)
	p.SandboxPolicy = c.sandbox(p.SandboxPolicy)
	if c.spec.Remote != nil {
		p.Environments = []string{}
	}
	return "turn/start", p
}

func (c *conn) buildUserInputs(in driver.Input) []userInput {
	name, args, ok := slashCommand(in.Text)
	c.mu.Lock()
	skillPath, isSkill := c.skills[name]
	c.mu.Unlock()

	var input []userInput
	textBody := in.Text
	if ok && isSkill {
		input = append(input, userInput{Type: "skill", Name: name, Path: skillPath})
		textBody = args
	}

	if len(in.Attachments) == 0 {
		if textBody != "" || len(input) == 0 {
			input = append(input, textInput(textBody)...)
		}
		return input
	}

	var images []userInput
	var pathOnly []driver.Attachment
	for _, a := range in.Attachments {
		if _, ok := driver.SniffImageMime(a.Path, codexImageTypes); ok {
			images = append(images, userInput{Type: "localImage", Path: a.Path})
		} else {
			pathOnly = append(pathOnly, a)
		}
	}
	if text := driver.TextWithFiles(textBody, pathOnly); text != "" {
		input = append(input, userInput{Type: "text", Text: text})
	}
	input = append(input, images...)
	return input
}

func textInput(text string) []userInput { return []userInput{{Type: "text", Text: text}} }
