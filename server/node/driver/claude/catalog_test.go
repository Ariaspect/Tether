package claude

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/node/driver"
)

func fixtureCatalog(t *testing.T) *nodev1.Agent {
	t.Helper()
	var reply struct {
		Response struct {
			Response initializeResponse `json:"response"`
		} `json:"response"`
	}
	if err := json.Unmarshal(lines(t, "testdata/initialize.jsonl")[0], &reply); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("testdata/get_settings.json")
	if err != nil {
		t.Fatal(err)
	}
	var settings settingsResponse
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	return catalog(&reply.Response.Response, &settings)
}

func optionsOf(m *nodev1.AgentModel) map[string]*nodev1.AgentOption {
	out := make(map[string]*nodev1.AgentOption)
	for _, o := range m.Options {
		out[o.Id] = o
	}
	return out
}

func TestCatalog(t *testing.T) {
	agent := fixtureCatalog(t)
	if agent.DefaultModel != "default" || agent.DefaultMode != "default" || !agent.SupportsPlan || !agent.CustomModels {
		t.Fatalf("agent %v", agent)
	}
	models := make(map[string]*nodev1.AgentModel)
	for _, m := range agent.Models {
		models[m.Id] = m
	}
	if len(agent.Models) != 10 || agent.Models[0].Id != "default" {
		t.Fatalf("%d models, first %v", len(agent.Models), agent.Models[0])
	}

	def := models["default"]
	if def.Title != "Default · Opus 5.5" || def.Resolved != "claude-opus-5-5" {
		t.Fatalf("default %v", def)
	}
	if optionsOf(def)[optEffort].DefaultValue != "xhigh" {
		t.Fatalf("default effort %v", optionsOf(def)[optEffort])
	}

	haiku := models["claude-haiku-4-5-20251001"]
	if haiku.Resolved != "" || len(haiku.Options) != 1 {
		t.Fatalf("haiku %v", haiku)
	}
	if th := haiku.Options[0]; th.Id != optThinking || th.Role != nodev1.OptionRole_OPTION_ROLE_THINKING || th.DefaultValue != "true" || !th.Restarts {
		t.Fatalf("haiku thinking %v", th)
	}

	fable := optionsOf(models["claude-fable-5-2[1m]"])
	if len(fable) != 3 {
		t.Fatalf("fable options %v", fable)
	}
	effort := fable[optEffort]
	var choices []string
	for _, c := range effort.Choices {
		choices = append(choices, c.Id+"="+c.Title)
	}
	if effort.DefaultValue != "xhigh" || effort.Role != nodev1.OptionRole_OPTION_ROLE_REASONING ||
		!reflect.DeepEqual(choices, []string{"low=Low", "medium=Medium", "high=High", "xhigh=Extra high", "max=Max"}) {
		t.Fatalf("fable effort %v", effort)
	}
	if fast := fable[optFast]; fast.Role != nodev1.OptionRole_OPTION_ROLE_SPEED || fast.DefaultValue != "false" || len(fast.Choices) != 0 {
		t.Fatalf("fable fast %v", fast)
	}
	if uc := fable[optUltracode]; uc.Title != "Ultracode" || uc.DefaultValue != "false" {
		t.Fatalf("fable ultracode %v", uc)
	}

	gemini := optionsOf(models["gemini-4-carbon"])
	if gemini[optEffort] == nil || gemini[optFast] != nil || gemini[optThinking] == nil {
		t.Fatalf("gemini options %v", gemini)
	}

	var modes []string
	for _, m := range agent.Modes {
		modes = append(modes, m.Id)
	}
	if want := []string{"default", "acceptEdits", "auto", "dontAsk", "bypassPermissions"}; !reflect.DeepEqual(modes, want) {
		t.Fatalf("modes %v", modes)
	}
	if agent.Modes[2].Level != nodev1.ModeLevel_MODE_LEVEL_AUTO || agent.Modes[4].Level != nodev1.ModeLevel_MODE_LEVEL_FULL_ACCESS {
		t.Fatalf("mode levels %v", agent.Modes)
	}
}

func TestCatalogWithoutConfiguredEffort(t *testing.T) {
	init := &initializeResponse{Models: []modelInfo{{
		Value: "claude-sonnet-5-5[1m]", ResolvedModel: "claude-sonnet-5-5", DisplayName: "Sonnet 5.5",
		SupportsEffort: true, SupportedEffortLevels: []string{"low", "high"},
	}}}
	s := &settingsResponse{}
	s.Effective.FastMode = true
	agent := catalog(init, s)
	effort := agent.Models[0].Options[0]
	if effort.DefaultValue != "default" || effort.Choices[len(effort.Choices)-1].Id != "default" {
		t.Fatalf("effort %v", effort)
	}
	if len(agent.Models[0].Options) != 1 {
		t.Fatalf("options %v", agent.Models[0].Options)
	}
	if slices.ContainsFunc(agent.Modes, func(m *nodev1.AgentMode) bool { return m.Id == "auto" }) {
		t.Fatalf("auto without a model that supports it: %v", agent.Modes)
	}
}

func TestPrettyModel(t *testing.T) {
	for id, want := range map[string]string{
		"claude-opus-5-5":           "Opus 5.5",
		"claude-opus-5-5[1m]":       "Opus 5.5",
		"claude-haiku-4-5-20251001": "Haiku 4.5",
		"claude-fable-5":            "Fable 5",
		"gemini-4-carbon":           "gemini-4-carbon",
	} {
		if got := prettyModel(id); got != want {
			t.Errorf("prettyModel(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestArgs(t *testing.T) {
	const base = "-p --output-format stream-json --verbose --input-format stream-json --permission-prompt-tool=stdio --include-partial-messages " +
		"--replay-user-messages --thinking-display summarized --allow-dangerously-skip-permissions "
	for _, tc := range []struct {
		name string
		spec driver.Spec
		want string
	}{
		{
			name: "default model, effort follows the settings",
			spec: driver.Spec{Settings: driver.Settings{Model: "default", Mode: "default", Options: map[string]string{optEffort: "default", optFast: "false"}}},
			want: `--model default --settings {"fastMode":false} --permission-mode default --session-id S`,
		},
		{
			name: "plan with effort and fast",
			spec: driver.Spec{Settings: driver.Settings{Model: "claude-opus-5-5[1m]", Mode: "acceptEdits", Plan: true, Options: map[string]string{optEffort: "high", optFast: "true", optUltracode: "false"}}},
			want: `--model claude-opus-5-5[1m] --effort high --settings {"fastMode":true} --permission-mode plan --session-id S`,
		},
		{
			name: "no fast option, thinking off, resumed",
			spec: driver.Spec{Resume: "S", Settings: driver.Settings{Model: "claude-haiku-4-5-20251001", Mode: "dontAsk", Options: map[string]string{optThinking: "false"}}},
			want: "--model claude-haiku-4-5-20251001 --permission-mode dontAsk --thinking disabled --resume S",
		},
		{
			name: "thinking on",
			spec: driver.Spec{Settings: driver.Settings{Model: "claude-opus-5[1m]", Mode: "bypassPermissions", Options: map[string]string{optThinking: "true"}}},
			want: "--model claude-opus-5[1m] --permission-mode bypassPermissions --session-id S",
		},
	} {
		if got := strings.Join(args(tc.spec, "S"), " "); got != base+tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, base+tc.want)
		}
	}
}

func TestNewUUID(t *testing.T) {
	id := newUUID()
	if len(id) != 36 || id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) || id == newUUID() {
		t.Fatalf("uuid %s", id)
	}
}

func TestRoot(t *testing.T) {
	defer func(was bool) { asRoot = was }(asRoot)
	asRoot = true
	t.Setenv("IS_SANDBOX", "")
	t.Setenv("CLAUDE_CODE_BUBBLEWRAP", "")
	spec := driver.Spec{Settings: driver.Settings{Model: "default", Mode: "default"}}
	if got := strings.Join(args(spec, "S"), " "); strings.Contains(got, "skip-permissions") {
		t.Errorf("root args %s", got)
	}
	for _, m := range modes(true) {
		if m.Id == "bypassPermissions" {
			t.Error("root offers bypassPermissions")
		}
	}

	// Root inside an explicit sandbox (IS_SANDBOX=1) unlocks bypassPermissions.
	specSandbox := driver.Spec{
		Settings: driver.Settings{Model: "default", Mode: "default"},
		Env:      []string{"IS_SANDBOX=1"},
	}
	if got := strings.Join(args(specSandbox, "S"), " "); !strings.Contains(got, "--allow-dangerously-skip-permissions") {
		t.Errorf("root IS_SANDBOX=1 spec args missing skip-permissions: %s", got)
	}
	t.Setenv("IS_SANDBOX", "1")
	if !slices.ContainsFunc(modes(true), func(m *nodev1.AgentMode) bool { return m.Id == "bypassPermissions" }) {
		t.Error("root with IS_SANDBOX=1 should offer bypassPermissions")
	}
}
