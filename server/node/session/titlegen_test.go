package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
	"github.com/kheesu/tether/server/node/store"
)

type stubTitleGenerator struct {
	mu      sync.Mutex
	avail   bool
	reqs    []TitleGenRequest
	handler func(ctx context.Context, req TitleGenRequest, call int) (TitleGenResult, error)
}

func (g *stubTitleGenerator) Available() bool { return g.avail }

func (g *stubTitleGenerator) GenerateTitle(ctx context.Context, req TitleGenRequest) (TitleGenResult, error) {
	g.mu.Lock()
	g.reqs = append(g.reqs, req)
	call := len(g.reqs)
	h := g.handler
	g.mu.Unlock()
	if h == nil {
		return TitleGenResult{Title: "默认生成标题"}, nil
	}
	return h(ctx, req, call)
}

func (g *stubTitleGenerator) calls() []TitleGenRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]TitleGenRequest, len(g.reqs))
	copy(out, g.reqs)
	return out
}

func newTitleTestManager(t *testing.T, gen TitleGenerator) (*Manager, *fakeDriver, *published) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	drv := &fakeDriver{catalog: testCatalog()}
	pub := &published{}
	m, err := NewManager(t.Context(), st, pub.publish, dirs(t.TempDir()), nil, map[string]driver.Driver{"fake": drv}, []string{"fake"})
	if err != nil {
		t.Fatal(err)
	}
	m.SetTitleGenerator(gen)
	t.Cleanup(m.Close)
	return m, drv, pub
}

func waitForTitle(t *testing.T, s *Session, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap := s.snapshot()
		if snap != nil && snap.Title == want && !snap.TitleGenerating {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	snap := s.snapshot()
	t.Fatalf("timed out waiting for title %q; got %q (generating=%v)", want, snap.GetTitle(), snap.GetTitleGenerating())
}

func TestSanitizeTitle(t *testing.T) {
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{raw: `{"title":"修复 WebSocket 断线重连","needsRefinement":false}`, want: "修复 WebSocket 断线重连", ok: true},
		{raw: "```json\n{\"title\":\"「排查登录 401 异常。」\"}\n```", want: "排查登录 401 异常", ok: true},
		{raw: "### Title: \"Refactor OAuth middleware.\"\nExtra details", want: "Refactor OAuth middleware", ok: true},
		{raw: "  title  ", want: "", ok: false},
		{raw: "New thread", want: "", ok: false},
		{raw: "新会话", want: "", ok: false},
		{raw: "", want: "", ok: false},
		{raw: strings.Repeat("字", 80), want: strings.Repeat("字", 60), ok: true},
	}
	for _, tc := range cases {
		got, ok := SanitizeTitle(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("SanitizeTitle(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func TestBuildTitlePrompt(t *testing.T) {
	p1 := BuildTitlePrompt(TitleGenRequest{
		ProjectTitle: "Tether",
		Message:      "帮我看下移动端暗色模式字体发黑的问题",
		Instructions: "尽量不超过 10 个中文字",
		Attachments:  []driver.Attachment{{Name: "screen.png"}},
	})
	for _, sub := range []string{"Tether", "尽量不超过 10 个中文字", "screen.png", "needsRefinement", "帮我看下移动端暗色模式字体发黑的问题"} {
		if !strings.Contains(p1, sub) {
			t.Errorf("initial prompt missing %q:\n%s", sub, p1)
		}
	}

	p2 := BuildTitlePrompt(TitleGenRequest{
		PreviousTitle: "旧标题",
		Message:       "User: 排查崩溃\nAssistant: 已定位空指针",
		Regenerate:    true,
	})
	for _, sub := range []string{"Conversation transcript:", "Current title: 旧标题", "Set \"needsRefinement\" to false"} {
		if !strings.Contains(p2, sub) {
			t.Errorf("regenerate prompt missing %q:\n%s", sub, p2)
		}
	}
}

func TestAutoTitleOnCreateAndEmptySession(t *testing.T) {
	gen := &stubTitleGenerator{
		avail: true,
		handler: func(_ context.Context, req TitleGenRequest, _ int) (TitleGenResult, error) {
			if strings.Contains(req.Message, "鉴权") {
				return TitleGenResult{Title: "重构登录鉴权中间件"}, nil
			}
			return TitleGenResult{Title: "修复断线重连死循环"}, nil
		},
	}
	m, _, _ := newTitleTestManager(t, gen)

	// 1. Created with message and no explicit title -> auto-renamed asynchronously.
	created, err := m.Create(t.Context(), &nodev1.CreateSessionRequest{
		Workspace: "workspaces/w1",
		Agent:     "fake",
		Text:      "请帮我重构登录鉴权中间件并补充单测",
	})
	if err != nil {
		t.Fatal(err)
	}
	s1, err := m.Get(created.Name)
	if err != nil {
		t.Fatal(err)
	}
	waitForTitle(t, s1, "重构登录鉴权中间件")

	// 2. Created with explicit title -> locked, never triggers auto-title.
	beforeCalls := len(gen.calls())
	explicit, err := m.Create(t.Context(), &nodev1.CreateSessionRequest{
		Workspace: "workspaces/w1",
		Agent:     "fake",
		Title:     "固定标题",
		Text:      "请帮我排查性能",
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	s2, _ := m.Get(explicit.Name)
	if got := s2.snapshot().Title; got != "固定标题" {
		t.Fatalf("explicit title overwritten: %q", got)
	}
	if len(gen.calls()) != beforeCalls {
		t.Fatalf("auto-title should not run for explicit title, calls=%d", len(gen.calls())-beforeCalls)
	}

	// 3. Created empty ("新会话") -> slash command skipped -> first real message triggers auto-title.
	empty, err := m.Create(t.Context(), &nodev1.CreateSessionRequest{
		Workspace: "workspaces/w1",
		Agent:     "fake",
	})
	if err != nil {
		t.Fatal(err)
	}
	if empty.Title != "新会话" {
		t.Fatalf("expected provisional 新会话, got %q", empty.Title)
	}
	s3, _ := m.Get(empty.Name)
	if err := s3.Send(t.Context(), "/context", nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := s3.snapshot().Title; got != "新会话" {
		t.Fatalf("slash command should not rename empty session, got %q", got)
	}
	if err := s3.Send(t.Context(), "排查 WebSocket 断线重连死循环", nil); err != nil {
		t.Fatal(err)
	}
	waitForTitle(t, s3, "修复断线重连死循环")
}

func TestAutoTitleManualRenameWins(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	gen := &stubTitleGenerator{
		avail: true,
		handler: func(ctx context.Context, _ TitleGenRequest, _ int) (TitleGenResult, error) {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return TitleGenResult{Title: "迟到的自动标题"}, nil
			case <-ctx.Done():
				return TitleGenResult{}, ctx.Err()
			}
		},
	}
	m, _, _ := newTitleTestManager(t, gen)

	created, err := m.Create(t.Context(), &nodev1.CreateSessionRequest{
		Workspace: "workspaces/w1",
		Agent:     "fake",
		Text:      "帮我优化首屏加载速度",
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started

	s, _ := m.Get(created.Name)
	manual := "用户手动标题"
	updated, err := s.Update(t.Context(), &nodev1.UpdateSessionRequest{Title: &manual})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Title != manual || updated.TitleGenerating {
		t.Fatalf("manual rename unexpected state: title=%q gen=%v", updated.Title, updated.TitleGenerating)
	}

	close(release)
	time.Sleep(60 * time.Millisecond)

	if snap := s.snapshot(); snap.Title != manual || snap.TitleGenerating {
		t.Fatalf("late auto-title clobbered manual rename: title=%q gen=%v", snap.Title, snap.TitleGenerating)
	}
}

func TestAutoTitleNeedsRefinementAfterTurn1(t *testing.T) {
	gen := &stubTitleGenerator{
		avail: true,
		handler: func(_ context.Context, req TitleGenRequest, call int) (TitleGenResult, error) {
			if call == 1 {
				return TitleGenResult{Title: "待明确请求", NeedsRefinement: true}, nil
			}
			if !req.Refinement {
				return TitleGenResult{}, errors.New("expected Refinement=true on second call")
			}
			if !strings.Contains(req.Message, "修复 OAuth 回调") {
				return TitleGenResult{}, errors.New("refinement prompt missing assistant context")
			}
			return TitleGenResult{Title: "修复 OAuth 回调失败", NeedsRefinement: false}, nil
		},
	}
	m, drv, _ := newTitleTestManager(t, gen)

	// "long" leaves Turn 1 running until we explicitly emit TurnEnded.
	created, err := m.Create(t.Context(), &nodev1.CreateSessionRequest{
		Workspace: "workspaces/w1",
		Agent:     "fake",
		Text:      "long",
	})
	if err != nil {
		t.Fatal(err)
	}
	s, _ := m.Get(created.Name)
	waitForTitle(t, s, "待明确请求")

	// Finish Turn 1 with an informative assistant answer -> triggers refinement.
	conn := drv.conn(0)
	conn.emit(
		driver.Upsert{Item: &nodev1.Item{Id: "txt-1", Body: &nodev1.Item_Text{Text: &nodev1.AssistantText{Text: "已完成排查并修复 OAuth 回调签名校验。"}}}},
		driver.TurnEnded{},
	)
	waitForTitle(t, s, "修复 OAuth 回调失败")
}

func TestDisableAutoTitleAndRegenerateRPC(t *testing.T) {
	gen := &stubTitleGenerator{
		avail: true,
		handler: func(_ context.Context, req TitleGenRequest, _ int) (TitleGenResult, error) {
			if req.Regenerate {
				return TitleGenResult{Title: "重生成：" + req.Instructions}, nil
			}
			return TitleGenResult{Title: "不应该自动触发"}, nil
		},
	}
	m, _, _ := newTitleTestManager(t, gen)
	m.ApplySettings(&nodev1.NodeSettings{
		DisableAutoTitle:  true,
		TitleInstructions: "简短中文",
	})

	created, err := m.Create(t.Context(), &nodev1.CreateSessionRequest{
		Workspace: "workspaces/w1",
		Agent:     "fake",
		Text:      "帮我写一份部署脚本",
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	s, _ := m.Get(created.Name)
	if snap := s.snapshot(); snap.Title != "帮我写一份部署脚本" {
		t.Fatalf("auto-title should be disabled, got %q", snap.Title)
	}
	if len(gen.calls()) != 0 {
		t.Fatalf("expected 0 auto-title calls when disabled, got %d", len(gen.calls()))
	}

	// Explicit RegenerateSessionTitle works even when auto-title is disabled.
	regen, err := s.RegenerateTitle(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if regen.Title != "重生成：简短中文" || regen.TitleGenerating {
		t.Fatalf("unexpected regenerated session: title=%q gen=%v", regen.Title, regen.TitleGenerating)
	}
}

func TestCLITitleGeneratorClaudeAndCodexScripts(t *testing.T) {
	tmp := t.TempDir()

	// 1. Mock Claude script: rejects --model haiku, succeeds on default retry with structured_output.
	claudeBin := filepath.Join(tmp, "mock-claude.sh")
	claudeScript := `#!/bin/sh
cat >/dev/null
for arg in "$@"; do
  if [ "$arg" = "haiku" ]; then
    echo "unknown model haiku" >&2
    exit 1
  fi
done
echo '{"type":"result","is_error":false,"structured_output":{"title":"优化移动端 Diff 查看器","needsRefinement":false}}'
`
	if err := os.WriteFile(claudeBin, []byte(claudeScript), 0o755); err != nil {
		t.Fatal(err)
	}

	// 2. Mock Codex script: parses --output-last-message <file> and writes JSON.
	codexBin := filepath.Join(tmp, "mock-codex.sh")
	codexScript := `#!/bin/sh
cat >/dev/null
out=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--output-last-message" ]; then
    out="$2"
    shift 2
    continue
  fi
  shift
done
echo '{"title":"支持 Maple Mono 默认字体","needsRefinement":true}' > "$out"
`
	if err := os.WriteFile(codexBin, []byte(codexScript), 0o755); err != nil {
		t.Fatal(err)
	}

	g := &cliTitleGenerator{
		resolveBin: func(id string) string {
			switch id {
			case "claude":
				return claudeBin
			case "codex":
				return codexBin
			default:
				return ""
			}
		},
	}

	res1, err := g.GenerateTitle(t.Context(), TitleGenRequest{
		Cwd:     tmp,
		AgentID: "claude",
		Message: "移动端加一个 Git Diff 查看器",
	})
	if err != nil {
		t.Fatalf("claude title gen failed: %v", err)
	}
	if res1.Title != "优化移动端 Diff 查看器" || res1.NeedsRefinement {
		t.Fatalf("unexpected claude result: %+v", res1)
	}

	res2, err := g.GenerateTitle(t.Context(), TitleGenRequest{
		Cwd:     tmp,
		AgentID: "codex",
		Message: "切换默认字体",
	})
	if err != nil {
		t.Fatalf("codex title gen failed: %v", err)
	}
	if res2.Title != "支持 Maple Mono 默认字体" || !res2.NeedsRefinement {
		t.Fatalf("unexpected codex result: %+v", res2)
	}

	// 3. Mock Antigravity (agy) script with leading warning line + structured_output.
	agyBin := filepath.Join(tmp, "mock-agy.sh")
	agyScript := `#!/bin/sh
echo 'warning: sample notice'
echo '{"conversation_id":"abc","status":"SUCCESS","structured_output":{"title":"仿照 T3code 自动命名会话","needsRefinement":false}}'
`
	if err := os.WriteFile(agyBin, []byte(agyScript), 0o755); err != nil {
		t.Fatal(err)
	}

	gAgy := &cliTitleGenerator{
		resolveBin: func(id string) string {
			if id == "antigravity" {
				return agyBin
			}
			return ""
		},
	}
	resAgy, err := gAgy.GenerateTitle(t.Context(), TitleGenRequest{
		Cwd:     tmp,
		AgentID: "antigravity",
		Message: "仿照T3code加上新加标题自动重命名",
	})
	if err != nil {
		t.Fatalf("antigravity title gen failed: %v", err)
	}
	if resAgy.Title != "仿照 T3code 自动命名会话" || resAgy.NeedsRefinement {
		t.Fatalf("unexpected antigravity result: %+v", resAgy)
	}

	// 4. Claude 429 rate limit seamlessly fails over to Antigravity.
	rateLimitClaude := filepath.Join(tmp, "mock-claude-429.sh")
	rateLimitScript := `#!/bin/sh
cat >/dev/null
echo '{"type":"result","is_error":true,"result":"API Error: Request rejected (429) rate_limit_error"}'
`
	if err := os.WriteFile(rateLimitClaude, []byte(rateLimitScript), 0o755); err != nil {
		t.Fatal(err)
	}
	gFailover := &cliTitleGenerator{
		resolveBin: func(id string) string {
			switch id {
			case "claude":
				return rateLimitClaude
			case "antigravity":
				return agyBin
			default:
				return ""
			}
		},
	}
	resFailover, err := gFailover.GenerateTitle(t.Context(), TitleGenRequest{
		Cwd:     tmp,
		AgentID: "claude",
		Message: "仿照T3code加上新加标题自动重命名",
	})
	if err != nil {
		t.Fatalf("429 failover to antigravity failed: %v", err)
	}
	if resFailover.Title != "仿照 T3code 自动命名会话" {
		t.Fatalf("unexpected failover result: %+v", resFailover)
	}

	// 5. Refusal (401 Unauthorized) stops immediately without retrying.
	callsFile := filepath.Join(tmp, "refusal.calls")
	refusalBin := filepath.Join(tmp, "mock-refusal.sh")
	refusalScript := "#!/bin/sh\necho x >> " + callsFile + "\necho '401 Unauthorized: invalid API key' >&2\nexit 1\n"
	if err := os.WriteFile(refusalBin, []byte(refusalScript), 0o755); err != nil {
		t.Fatal(err)
	}
	gRefusal := &cliTitleGenerator{
		resolveBin: func(id string) string {
			if id == "claude" {
				return refusalBin
			}
			return ""
		},
	}
	if _, err := gRefusal.GenerateTitle(t.Context(), TitleGenRequest{Cwd: tmp, AgentID: "claude", Message: "hi"}); err == nil {
		t.Fatal("expected refusal error")
	}
	b, _ := os.ReadFile(callsFile)
	if lines := strings.Split(strings.TrimSpace(string(b)), "\n"); len(lines) != 1 {
		t.Fatalf("refusal should not retry; ran %d times", len(lines))
	}
}

func TestAgyPlaceholderTitleRefines(t *testing.T) {
	const raw = `{"title": "New session", "needsRefinement": true}`
	for _, out := range []string{
		raw,
		"warning before JSON\n" + `{"status":"SUCCESS","structured_output":` + raw + `}`,
		`{"status":"SUCCESS","response":"{\"title\":\"New session\",\"needsRefinement\":true}"}`,
	} {
		res, err := parseAgyTitleOutput(out)
		if err != nil || res.Title != "" || !res.NeedsRefinement {
			t.Fatalf("placeholder: %+v, %v", res, err)
		}
	}
	for _, out := range []string{
		`{"title":"New session","needsRefinement":false}`,
		`{"status":"SUCCESS","structured_output":{"title":"Untitled"}}`,
		`{"status":"SUCCESS","response":""}`,
		`{"title": "broken"`,
	} {
		if res, err := parseAgyTitleOutput(out); err == nil || res.Title != "" {
			t.Errorf("accepted %q as %q", out, res.Title)
		}
	}

	gen := &stubTitleGenerator{avail: true, handler: func(_ context.Context, req TitleGenRequest, _ int) (TitleGenResult, error) {
		if req.Refinement {
			return parseAgyTitleOutput(`{"status":"SUCCESS","structured_output":{"title":"General greeting","needsRefinement":false}}`)
		}
		return parseAgyTitleOutput(raw)
	}}
	m, drv, _ := newTitleTestManager(t, gen)
	s, _ := create(t, m, &nodev1.CreateSessionRequest{Text: "long"})
	waitForTitle(t, s, "long")
	drv.conn(0).emit(driver.TurnEnded{})
	waitForTitle(t, s, "General greeting")
	if calls := gen.calls(); len(calls) != 2 || !calls[1].Refinement {
		t.Fatalf("unexpected calls: %v", calls)
	}
}

// A short greeting can finish before the title CLI returns its placeholder.
func TestAgyPlaceholderAfterFirstTurn(t *testing.T) {
	release := make(chan struct{})
	gen := &stubTitleGenerator{avail: true, handler: func(ctx context.Context, req TitleGenRequest, _ int) (TitleGenResult, error) {
		if req.Refinement {
			if !strings.Contains(req.Message, "done: hi") {
				return TitleGenResult{}, errors.New("missing first reply")
			}
			return parseAgyTitleOutput(`{"status":"SUCCESS","response":"General greeting"}`)
		}
		select {
		case <-ctx.Done():
			return TitleGenResult{}, ctx.Err()
		case <-release:
			return parseAgyTitleOutput(`{"status":"SUCCESS","structured_output":{"title":"New session","needsRefinement":true}}`)
		}
	}}
	m, _, _ := newTitleTestManager(t, gen)
	s, _ := create(t, m, &nodev1.CreateSessionRequest{Text: "hi"})
	waitState(t, s, nodev1.SessionState_SESSION_STATE_IDLE)
	close(release)
	waitForTitle(t, s, "General greeting")
	if len(gen.calls()) != 2 {
		t.Fatal("expected a single refinement after the greeting")
	}
}
