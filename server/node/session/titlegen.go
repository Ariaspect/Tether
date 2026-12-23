// Session title generation prompts, sanitization, and orchestration follow
// t3code (MIT License, see web/LICENSE-t3code):
// packages/provider-core/src/server/textGenerationPrompts.ts,
// packages/provider-core/src/server/textGenerationUtils.ts,
// apps/server/src/textGeneration/ClaudeTextGeneration.ts,
// apps/server/src/textGeneration/CodexTextGeneration.ts, and
// apps/server/src/orchestration-v2/ThreadTitleRegenerationService.ts.
package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kheesu/tether/server/node/driver"

	"github.com/kheesu/tether/server/internal/l10n"
)

const (
	titleGenTimeout        = 45 * time.Second
	titleMaxRunes          = 60
	titleMaxOutputBytes    = 256 << 10
	titleInitialContextCap = 4000
	titleRegenContextCap   = 8000
	titleSchemaJSON        = `{"type":"object","additionalProperties":false,"required":["title","needsRefinement"],"properties":{"title":{"type":"string","minLength":1,"maxLength":120},"needsRefinement":{"type":"boolean"}}}`
)

var (
	// errNoTitleProvider indicates no supported read-only title-generation CLI
	// (Claude Code, Codex, or Antigravity) is installed and enabled on this node.
	errNoTitleProvider = errors.New(l10n.T("No usable AI title engine on this node (enable Claude Code, Codex or the Antigravity CLI)"))

	providerRefusalRe  = regexp.MustCompile(`(?i)\b(401|403|unauthorized|forbidden|authentication|invalid[\s_-]+api[\s_-]+key|invalid[\s_-]+token|quota|billing|credit balance|account suspended|login required|not logged in)\b`)
	providerFailoverRe = regexp.MustCompile(`(?i)\b(429|529|rate[\s_-]?limit|overloaded|cooling down|quota|unavailable|temporarily)\b`)
	whitespaceRe       = regexp.MustCompile(`\s+`)
	codeFenceRe        = regexp.MustCompile("(?s)^```(?:json)?\\s*(.*?)\\s*```$")
)

// TitleGenRequest describes one title generation or refinement request.
type TitleGenRequest struct {
	Cwd           string
	ProjectTitle  string
	AgentID       string
	Message       string
	PreviousTitle string
	Instructions  string
	Attachments   []driver.Attachment
	Regenerate    bool
	Refinement    bool
}

// TitleGenResult is the structured output of title generation.
type TitleGenResult struct {
	Title           string `json:"title"`
	NeedsRefinement bool   `json:"needsRefinement"`
}

// TitleGenerator generates concise session titles from messages or transcripts.
type TitleGenerator interface {
	Available() bool
	GenerateTitle(ctx context.Context, req TitleGenRequest) (TitleGenResult, error)
}

// BuildTitlePrompt builds a t3code-style prompt for initial naming, Turn-1
// refinement, or full-conversation regeneration.
func BuildTitlePrompt(req TitleGenRequest) string {
	var b strings.Builder

	if req.Regenerate {
		b.WriteString("You write concise, accurate titles for coding assistant sessions.\n")
		b.WriteString("Read the conversation transcript below and generate the single best title that summarizes what this session is actually about.\n")
	} else if req.Refinement {
		b.WriteString("You refine coding assistant session titles once the first exchange clarifies the real topic.\n")
		b.WriteString("Read the first exchange below and replace the provisional title with a concise, accurate title.\n")
	} else {
		b.WriteString("You write concise, descriptive titles for new coding assistant sessions.\n")
		b.WriteString("Read the user's opening message below and generate the best short title.\n")
	}

	b.WriteString("\nRules:\n")
	b.WriteString("- Return strictly valid JSON matching {\"title\": string, \"needsRefinement\": boolean}.\n")
	b.WriteString("- Match the user's language (use concise Chinese ~4-16 characters when the user writes Chinese; use concise English ~3-8 words when the user writes English).\n")
	b.WriteString("- Keep the title under 50 characters, on a single line, with no quotes, backticks, markdown, or trailing punctuation.\n")
	b.WriteString("- Focus on the concrete task, bug, feature, or question. Drop polite filler (e.g. \"帮我\", \"请\", \"Help me\", \"Can you\").\n") // i18n-ignore
	if req.ProjectTitle != "" {
		fmt.Fprintf(&b, "- Do NOT repeat the workspace/project name (%q) unless strictly necessary to disambiguate.\n", req.ProjectTitle)
	}
	if req.Regenerate || req.Refinement {
		b.WriteString("- Set \"needsRefinement\" to false.\n")
	} else {
		b.WriteString("- Set \"needsRefinement\" to true ONLY if the opening message is too vague, a bare greeting (e.g. \"hi\", \"你好\"), or attachment/link-only without enough context to know the real task; otherwise set it to false.\n") // i18n-ignore
	}

	if extra := strings.TrimSpace(req.Instructions); extra != "" {
		b.WriteString("\nAdditional user title instructions (follow unless they conflict with the JSON format):\n")
		b.WriteString(extra)
		b.WriteString("\n")
	}

	if prev := strings.TrimSpace(req.PreviousTitle); prev != "" && (req.Regenerate || req.Refinement) {
		fmt.Fprintf(&b, "\nCurrent title: %s\n", prev)
	}

	if len(req.Attachments) > 0 {
		names := make([]string, 0, len(req.Attachments))
		for _, a := range req.Attachments {
			if a.Name != "" {
				names = append(names, a.Name)
			}
		}
		if len(names) > 0 {
			fmt.Fprintf(&b, "\nAttached files: %s\n", strings.Join(names, ", "))
		}
	}

	msg := strings.TrimSpace(req.Message)
	if req.Regenerate {
		msg = preserveTextEnd(msg, titleRegenContextCap)
		b.WriteString("\nConversation transcript:\n")
	} else {
		msg = preserveTextEnd(msg, titleInitialContextCap)
		if req.Refinement {
			b.WriteString("\nFirst exchange:\n")
		} else {
			b.WriteString("\nUser message:\n")
		}
	}
	if msg == "" {
		msg = "(no text; attachment only)"
	}
	b.WriteString(msg)
	b.WriteString("\n")
	return b.String()
}

// FormatConversationForTitle formats extracted turns into a compact transcript
// for title refinement or regeneration, preserving the most recent context
// within maxRunes.
func FormatConversationForTitle(turns []TurnRecord, maxRunes int) string {
	if len(turns) == 0 {
		return ""
	}
	var sections []string
	for _, t := range turns {
		var parts []string
		if u := strings.TrimSpace(t.UserText); u != "" {
			parts = append(parts, "User: "+truncateRunes(u, 1200))
		}
		if a := strings.TrimSpace(t.AssistantText); a != "" {
			parts = append(parts, "Assistant: "+truncateRunes(a, 1200))
		} else if len(t.Activities) > 0 {
			lim := min(len(t.Activities), 5)
			parts = append(parts, "Actions: "+strings.Join(t.Activities[:lim], ", "))
		}
		if len(parts) > 0 {
			sections = append(sections, strings.Join(parts, "\n"))
		}
	}
	joined := strings.Join(sections, "\n\n")
	if maxRunes > 0 {
		return preserveTextEnd(joined, maxRunes)
	}
	return joined
}

// SanitizeTitle cleans a raw model response (JSON or plain text) into a
// single-line session title, rejecting empty or placeholder echoes.
func SanitizeTitle(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if m := codeFenceRe.FindStringSubmatch(s); len(m) == 2 {
		s = strings.TrimSpace(m[1])
	}
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		var obj struct {
			Title string `json:"title"`
		}
		if json.Unmarshal([]byte(s), &obj) != nil || strings.TrimSpace(obj.Title) == "" {
			return "", false
		}
		s = obj.Title
	}

	// Pick first non-empty line.
	firstLine := ""
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			firstLine = trimmed
			break
		}
	}
	s = firstLine

	// Strip markdown heading/list prefixes.
	s = strings.TrimLeft(s, "#*> \t")
	if strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "• ") {
		s = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(s, "- "), "• "))
	}
	// Strip optional leading "Title:" / "标题：" label.
	for _, pfx := range []string{"Title:", "title:", "标题：", "标题:"} { // i18n-ignore
		if strings.HasPrefix(s, pfx) {
			s = strings.TrimSpace(strings.TrimPrefix(s, pfx))
		}
	}

	// Strip matching wrapping quotes/brackets repeatedly.
	for {
		prev := s
		for _, pair := range [][2]string{
			{"\"", "\""},
			{"'", "'"},
			{"`", "`"},
			{"“", "”"},
			{"「", "」"}, // i18n-ignore
			{"《", "》"}, // i18n-ignore
		} {
			if strings.HasPrefix(s, pair[0]) && strings.HasSuffix(s, pair[1]) && len(s) > len(pair[0])+len(pair[1]) {
				s = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, pair[0]), pair[1]))
			}
		}
		if s == prev {
			break
		}
	}

	// Collapse whitespace and trim trailing punctuation.
	s = strings.TrimSpace(whitespaceRe.ReplaceAllString(s, " "))
	s = strings.TrimRight(s, ".。!！?？:：;；,，") // i18n-ignore
	s = strings.TrimSpace(s)

	if s == "" {
		return "", false
	}
	if isPlaceholderTitle(s) {
		return "", false
	}
	if utf8.RuneCountInString(s) > titleMaxRunes {
		s = strings.TrimSpace(string([]rune(s)[:titleMaxRunes]))
	}
	if s == "" || isPlaceholderTitle(s) {
		return "", false
	}
	return s, true
}

func isPlaceholderTitle(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "title", "untitled", "new thread", "new session", "session", "chat", "conversation",
		"新会话", "未命名会话", "未命名", "标题", "会话": // i18n-ignore
		return true
	default:
		return false
	}
}

func isProviderRefusal(msg string) bool {
	return providerRefusalRe.MatchString(msg)
}

func preserveTextEnd(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	head := maxRunes / 3
	tail := maxRunes - head - 8
	if tail < 16 {
		return string(r[len(r)-maxRunes:])
	}
	return string(r[:head]) + "\n...\n" + string(r[len(r)-tail:])
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes]) + "…"
}

func isSlashOnlyMessage(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") {
		return false
	}
	// Single-line slash command such as "/compact", "/clear", "/context".
	return !strings.Contains(trimmed, "\n") && len(strings.Fields(trimmed)) <= 2
}

// cliTitleGenerator invokes an installed read-only agent CLI (Claude Code or
// Codex) in non-persistent one-shot mode to generate structured JSON titles.
type cliTitleGenerator struct {
	resolveBin func(agentID string) string
}

func newCLITitleGenerator(m *Manager) *cliTitleGenerator {
	return &cliTitleGenerator{
		resolveBin: func(agentID string) string {
			return m.availableAgentPath(agentID)
		},
	}
}

func (g *cliTitleGenerator) Available() bool {
	return g.resolveBin("claude") != "" || g.resolveBin("codex") != "" || g.resolveBin("antigravity") != ""
}

func (g *cliTitleGenerator) providerOrder(preferred string) []string {
	switch preferred {
	case "codex":
		return []string{"codex", "antigravity", "claude"}
	case "antigravity":
		return []string{"antigravity", "claude", "codex"}
	case "claude":
		return []string{"claude", "antigravity", "codex"}
	default:
		return []string{"antigravity", "claude", "codex"}
	}
}

func (g *cliTitleGenerator) GenerateTitle(ctx context.Context, req TitleGenRequest) (TitleGenResult, error) {
	prompt := BuildTitlePrompt(req)
	var lastErr error
	attempted := 0
	for _, provider := range g.providerOrder(req.AgentID) {
		bin := g.resolveBin(provider)
		if bin == "" {
			continue
		}
		attempted++
		var (
			res TitleGenResult
			err error
		)
		switch provider {
		case "claude":
			res, err = runClaudeTitleGen(ctx, bin, req.Cwd, prompt)
		case "codex":
			res, err = runCodexTitleGen(ctx, bin, req.Cwd, prompt)
		case "antigravity":
			res, err = runAntigravityTitleGen(ctx, bin, prompt)
		}
		if err == nil && res.Title == "" && (req.Regenerate || req.Refinement) {
			err = errors.New(l10n.T("The title generator returned a placeholder"))
		}
		if err == nil {
			return res, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return TitleGenResult{}, ctx.Err()
		}
		// When the session's own supported CLI was attempted and failed for a
		// non-capacity reason (e.g. missing local auth or test stub), stop
		// instead of silently crossing providers; on rate-limit/overload/quota
		// errors, seamlessly fail over to another installed CLI on the node.
		if provider == req.AgentID && !providerFailoverRe.MatchString(err.Error()) {
			return TitleGenResult{}, lastErr
		}
	}
	if attempted == 0 {
		return TitleGenResult{}, errNoTitleProvider
	}
	return TitleGenResult{}, lastErr
}

// runClaudeTitleGen invokes `claude -p --output-format json` in strictly
// read-only, tool-free, non-persistent mode (matching t3code's ClaudeTextGeneration).
func runClaudeTitleGen(ctx context.Context, bin, cwd, prompt string) (TitleGenResult, error) {
	type attemptCfg struct {
		model         string
		noPersistence bool
		jsonSchema    bool
	}
	attempts := []attemptCfg{
		{model: "haiku", noPersistence: true, jsonSchema: true},
		{model: "", noPersistence: true, jsonSchema: true},
		{model: "", noPersistence: false, jsonSchema: false},
	}
	var lastErr error
	for _, cfg := range attempts {
		args := []string{
			"-p",
			"--output-format", "json",
			"--tools", "",
			"--disable-slash-commands",
			"--strict-mcp-config",
			"--permission-mode", "dontAsk",
			"--settings", `{"disableAllHooks":true}`,
		}
		if cfg.noPersistence {
			args = append(args, "--no-session-persistence")
		}
		if cfg.model != "" {
			args = append(args, "--model", cfg.model)
		}
		if cfg.jsonSchema {
			args = append(args, "--json-schema", titleSchemaJSON)
		}

		stdout, stderr, err := runTitleCommand(ctx, bin, args, cwd, prompt)
		if err != nil {
			msg := strings.TrimSpace(stderr)
			if msg == "" {
				msg = strings.TrimSpace(stdout)
			}
			if msg == "" {
				msg = err.Error()
			}
			lastErr = fmt.Errorf("claude title generation failed: %s", msg)
			if ctx.Err() != nil || isProviderRefusal(msg) {
				return TitleGenResult{}, lastErr
			}
			continue
		}

		res, perr := parseClaudeTitleOutput(stdout)
		if perr == nil {
			return res, nil
		}
		lastErr = perr
		if isProviderRefusal(perr.Error()) {
			return TitleGenResult{}, lastErr
		}
	}
	return TitleGenResult{}, lastErr
}

func parseClaudeTitleOutput(raw string) (TitleGenResult, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return TitleGenResult{}, errors.New("claude returned empty output")
	}

	type claudeEnvelope struct {
		Type             string          `json:"type"`
		IsError          bool            `json:"is_error"`
		Result           string          `json:"result"`
		StructuredOutput json.RawMessage `json:"structured_output"`
	}

	var env claudeEnvelope
	if strings.HasPrefix(trimmed, "[") {
		var list []claudeEnvelope
		if err := json.Unmarshal([]byte(trimmed), &list); err == nil {
			for i := len(list) - 1; i >= 0; i-- {
				if list[i].Type == "result" || len(list[i].StructuredOutput) > 0 || list[i].Result != "" {
					env = list[i]
					break
				}
			}
		}
	} else if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		// Fall back to direct JSON/text parsing.
		return parseStructuredTitleJSON(trimmed)
	}

	if env.IsError {
		msg := strings.TrimSpace(env.Result)
		if msg == "" {
			msg = "claude reported an error"
		}
		return TitleGenResult{}, errors.New(msg)
	}
	if len(env.StructuredOutput) > 0 && string(env.StructuredOutput) != "null" {
		if res, err := parseStructuredTitleJSON(string(env.StructuredOutput)); err == nil {
			return res, nil
		}
	}
	if strings.TrimSpace(env.Result) != "" {
		return parseStructuredTitleJSON(env.Result)
	}
	return TitleGenResult{}, errors.New("claude output contained no usable title")
}

// runCodexTitleGen invokes `codex exec --ephemeral -s read-only` with strict
// JSON output schema (matching t3code's CodexTextGeneration).
func runCodexTitleGen(ctx context.Context, bin, cwd, prompt string) (TitleGenResult, error) {
	tmpDir, err := os.MkdirTemp("", "tether-title-*")
	if err != nil {
		return TitleGenResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	schemaPath := filepath.Join(tmpDir, "schema.json")
	outPath := filepath.Join(tmpDir, "output.json")
	if err := os.WriteFile(schemaPath, []byte(titleSchemaJSON), 0o600); err != nil {
		return TitleGenResult{}, err
	}

	args := []string{
		"exec",
		"--ephemeral",
		"--skip-git-repo-check",
		"-s", "read-only",
		"--config", "features.connectors=false",
		"--config", "features.plugins=false",
		"--config", "features.apps=false",
		"--config", "features.codex_hooks=false",
		"--config", "features.hooks=false",
		"--config", `model_reasoning_effort="low"`,
		"--output-schema", schemaPath,
		"--output-last-message", outPath,
		"-",
	}

	stdout, stderr, err := runTitleCommand(ctx, bin, args, cwd, prompt)
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = strings.TrimSpace(stdout)
		}
		if msg == "" {
			msg = err.Error()
		}
		return TitleGenResult{}, fmt.Errorf("codex title generation failed: %s", msg)
	}

	raw := ""
	if b, rerr := os.ReadFile(outPath); rerr == nil && strings.TrimSpace(string(b)) != "" {
		raw = string(b)
	} else {
		raw = stdout
	}
	return parseStructuredTitleJSON(raw)
}

// runAntigravityTitleGen invokes `agy --output-format json --json-schema ... --print <prompt>`
// inside a clean ephemeral temp directory so no workspace files or tools are touched.
func runAntigravityTitleGen(ctx context.Context, bin, prompt string) (TitleGenResult, error) {
	tmpDir, err := os.MkdirTemp("", "tether-agy-title-*")
	if err != nil {
		return TitleGenResult{}, err
	}
	defer os.RemoveAll(tmpDir)

	args := []string{
		"--output-format", "json",
		"--disable-slash-commands",
		"--effort", "low",
		"--print-timeout", "35s",
		"--json-schema", titleSchemaJSON,
		"--print", prompt + "\nDo not call any tools; reply with the JSON object only.",
	}
	stdout, stderr, err := runTitleCommand(ctx, bin, args, tmpDir, "")
	if err != nil {
		msg := strings.TrimSpace(stderr)
		if msg == "" {
			msg = strings.TrimSpace(stdout)
		}
		if msg == "" {
			msg = err.Error()
		}
		return TitleGenResult{}, fmt.Errorf("antigravity title generation failed: %s", msg)
	}
	return parseAgyTitleOutput(stdout)
}

func parseAgyTitleOutput(raw string) (TitleGenResult, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return TitleGenResult{}, errors.New("antigravity returned empty output")
	}
	// agy may emit leading warning lines before the JSON result object.
	jsonBody := trimmed
	if idx := strings.Index(trimmed, "{"); idx >= 0 {
		if end := strings.LastIndex(trimmed, "}"); end > idx {
			jsonBody = trimmed[idx : end+1]
		}
	}

	type agyEnvelope struct {
		Status           string          `json:"status"`
		Error            string          `json:"error"`
		Response         string          `json:"response"`
		StructuredOutput json.RawMessage `json:"structured_output"`
	}
	var env agyEnvelope
	if err := json.Unmarshal([]byte(jsonBody), &env); err == nil {
		if env.Status != "" && !strings.EqualFold(env.Status, "SUCCESS") {
			msg := strings.TrimSpace(env.Error)
			if msg == "" {
				msg = strings.TrimSpace(env.Response)
			}
			if msg == "" {
				msg = "antigravity status " + env.Status
			}
			return TitleGenResult{}, errors.New(msg)
		}
		if len(env.StructuredOutput) > 0 && string(env.StructuredOutput) != "null" {
			if res, err := parseStructuredTitleJSON(string(env.StructuredOutput)); err == nil {
				return res, nil
			}
		}
		if strings.TrimSpace(env.Response) != "" {
			if res, err := parseStructuredTitleJSON(env.Response); err == nil {
				return res, nil
			}
		}
	}
	return parseStructuredTitleJSON(jsonBody)
}

func parseStructuredTitleJSON(raw string) (TitleGenResult, error) {
	s := strings.TrimSpace(raw)
	if m := codeFenceRe.FindStringSubmatch(s); len(m) == 2 {
		s = strings.TrimSpace(m[1])
	}
	// Never use a provider envelope as a plain-text title. A greeting can
	// legitimately produce a placeholder with a request to refine it later.
	if start := strings.IndexByte(s, '{'); start >= 0 && (start == 0 || strings.HasPrefix(strings.TrimSpace(s[start+1:]), `"`)) {
		var parsed TitleGenResult
		if err := json.NewDecoder(strings.NewReader(s[start:])).Decode(&parsed); err == nil {
			if clean, ok := SanitizeTitle(parsed.Title); ok {
				return TitleGenResult{Title: clean, NeedsRefinement: parsed.NeedsRefinement}, nil
			}
			if parsed.NeedsRefinement && isPlaceholderTitle(parsed.Title) {
				return TitleGenResult{NeedsRefinement: true}, nil
			}
		}
	} else if clean, ok := SanitizeTitle(s); ok {
		return TitleGenResult{Title: clean}, nil
	}
	return TitleGenResult{}, fmt.Errorf("invalid generated title: %q", truncateRunes(s, 80))
}

func runTitleCommand(ctx context.Context, bin string, args []string, cwd, stdinText string) (string, string, error) {
	runCtx, cancel := context.WithTimeout(ctx, titleGenTimeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.WaitDelay = 3 * time.Second
	if cwd != "" {
		if st, err := os.Stat(cwd); err == nil && st.IsDir() {
			cmd.Dir = cwd
		}
	}
	if cmd.Dir == "" {
		cmd.Dir = os.TempDir()
	}
	cmd.Stdin = strings.NewReader(stdinText)

	var stdout, stderr cappedBuffer
	stdout.limit = titleMaxOutputBytes
	stderr.limit = titleMaxOutputBytes
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	// The output is capped by bytes, which may split a character.
	return strings.ToValidUTF8(stdout.String(), "\uFFFD"), strings.ToValidUTF8(stderr.String(), "\uFFFD"), err
}

type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.limit > 0 && c.buf.Len() < c.limit {
		rem := c.limit - c.buf.Len()
		if len(p) > rem {
			c.buf.Write(p[:rem])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

func (c *cappedBuffer) String() string { return c.buf.String() }
