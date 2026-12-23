package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"golang.org/x/net/http2"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	nodev1 "github.com/kheesu/tether/server/gen/tether/node/v1"
	"github.com/kheesu/tether/server/internal/orch"
	"github.com/kheesu/tether/server/node"
	"github.com/kheesu/tether/server/node/session/discussion"

	"github.com/kheesu/tether/server/internal/l10n"
)

func runOrchCLI(ctx context.Context, cmd string, args []string) error {
	switch cmd {
	case "nodes":
		var res orch.NodesListResponse
		if err := callOrch(ctx, orch.MethodNodesList, struct{}{}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "delegate":
		if len(args) == 0 || args[0] != "start" {
			return errors.New("usage: tether-node delegate start --agent <id> --task <text> [flags]")
		}
		fs := flag.NewFlagSet("delegate start", flag.ContinueOnError)
		agent := fs.String("agent", "", "target agent id (e.g. claude, codex, antigravity)")
		nodeID := fs.String("node", "", "target hub node id (default: current node)")
		ws := fs.String("workspace", "", "target workspace resource name")
		model := fs.String("model", "", "override model id")
		mode := fs.String("mode", "", "override permission mode id")
		title := fs.String("task-name", "", "short child session title")
		task := fs.String("task", "", "task instructions for the child session")
		wtBranch := fs.String("worktree", "", "optional git worktree branch name")
		wtBase := fs.String("base", "", "optional git ref for worktree base (default HEAD)")
		watch := fs.Bool("watch", false, "subscribe until the delegated turn finishes (notifies on needs_input, stall, and completion)")
		note := fs.String("note", "", "optional note attached to the watch callback")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *task == "" && fs.NArg() > 0 {
			*task = strings.Join(fs.Args(), " ")
		}
		var res orch.DelegateStartResponse
		if err := callOrch(ctx, orch.MethodDelegateStart, orch.DelegateStartRequest{
			TargetNode:      *nodeID,
			TargetWorkspace: *ws,
			Agent:           *agent,
			Model:           *model,
			Mode:            *mode,
			Title:           *title,
			Task:            *task,
			WorktreeBranch:  *wtBranch,
			WorktreeBase:    *wtBase,
			Watch:           *watch,
			Note:            *note,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "thread":
		if len(args) == 0 {
			return errors.New("usage: tether-node thread list|read|wait|send|answer|cancel|archive|watch|unwatch|watches ...")
		}
		return runThreadCLI(ctx, args[0], args[1:])

	case "discuss":
		if len(args) == 0 {
			return errors.New("usage: tether-node discuss start|post|read|stop|modes ...")
		}
		return runDiscussCLI(ctx, args[0], args[1:])

	case "file":
		if len(args) == 0 {
			return errors.New("usage: tether-node file ls|search|read|pull|push ...")
		}
		return runFileCLI(ctx, args[0], args[1:])

	default:
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func runThreadCLI(ctx context.Context, sub string, args []string) error {
	switch sub {
	case "list":
		fs := flag.NewFlagSet("thread list", flag.ContinueOnError)
		nodeID := fs.String("node", "", "target node id")
		parent := fs.String("parent", "", "filter by parent session")
		if err := fs.Parse(args); err != nil {
			return err
		}
		var res orch.ThreadListResponse
		if err := callOrch(ctx, orch.MethodThreadList, orch.ThreadListRequest{
			TargetNode:    *nodeID,
			ParentSession: *parent,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "read":
		ref, rest, err := popRef(args)
		if err != nil {
			return errors.New("usage: tether-node thread read <ref> [--messages] [--from N] [--to M]")
		}
		fs := flag.NewFlagSet("thread read", flag.ContinueOnError)
		messages := fs.Bool("messages", false, "include turn-by-turn messages")
		from := fs.Int("from", 0, "1-based start turn")
		to := fs.Int("to", 0, "1-based end turn")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		nodeID, sess := splitSessionRef(ref)
		var res orch.ThreadReadResponse
		if err := callOrch(ctx, orch.MethodThreadRead, orch.ThreadReadRequest{
			TargetNode:      nodeID,
			Session:         sess,
			IncludeMessages: *messages,
			FromTurn:        int32(*from),
			ToTurn:          int32(*to),
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "wait":
		ref, rest, err := popRef(args)
		if err != nil {
			return errors.New("usage: tether-node thread wait <ref> [--timeout 300s]")
		}
		fs := flag.NewFlagSet("thread wait", flag.ContinueOnError)
		timeout := fs.Duration("timeout", 5*time.Minute, "wait timeout")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		nodeID, sess := splitSessionRef(ref)
		deadline := time.Now().Add(*timeout)
		for {
			var res orch.ThreadReadResponse
			if err := callOrch(ctx, orch.MethodThreadRead, orch.ThreadReadRequest{
				TargetNode: nodeID,
				Session:    sess,
			}, &res); err != nil {
				return err
			}
			if res.State != "running" || len(res.PendingQuestions) > 0 {
				return printJSON(res)
			}
			if time.Now().After(deadline) {
				return printJSON(map[string]any{"timedOut": true, "session": res})
			}
			select {
			case <-time.After(250 * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}

	case "send":
		ref, rest, err := popRef(args)
		if err != nil {
			return errors.New("usage: tether-node thread send <ref> --text <msg> [--interrupt] [--watch]")
		}
		fs := flag.NewFlagSet("thread send", flag.ContinueOnError)
		text := fs.String("text", "", "message text")
		interrupt := fs.Bool("interrupt", false, "interrupt active turn before sending")
		watch := fs.Bool("watch", false, "subscribe until the sent turn finishes (stays active across needs_input and stall)")
		note := fs.String("note", "", "optional watch note")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if *text == "" && fs.NArg() > 0 {
			*text = strings.Join(fs.Args(), " ")
		}
		nodeID, sess := splitSessionRef(ref)
		var res orch.ThreadSendResponse
		if err := callOrch(ctx, orch.MethodThreadSend, orch.ThreadSendRequest{
			TargetNode: nodeID,
			Session:    sess,
			Text:       *text,
			Interrupt:  *interrupt,
			Watch:      *watch,
			Note:       *note,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "answer":
		ref, rest, err := popRef(args)
		if err != nil {
			return errors.New("usage: tether-node thread answer <ref> --item <id> [--option <id>] [--text ...] [--answers-json ...]")
		}
		fs := flag.NewFlagSet("thread answer", flag.ContinueOnError)
		itemID := fs.String("item", "", "prompt item id")
		option := fs.String("option", "", "prompt option id (defaults to the primary allow/submit option)")
		text := fs.String("text", "", "free-form answer text")
		answersJSON := fs.String("answers-json", "", "JSON array of string arrays, one per question")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		var answers [][]string
		if *answersJSON != "" {
			if err := json.Unmarshal([]byte(*answersJSON), &answers); err != nil {
				return fmt.Errorf("invalid --answers-json: %w", err)
			}
		}
		nodeID, sess := splitSessionRef(ref)
		var res orch.ThreadAnswerResponse
		if err := callOrch(ctx, orch.MethodThreadAnswer, orch.ThreadAnswerRequest{
			TargetNode: nodeID,
			Session:    sess,
			ItemID:     *itemID,
			Option:     *option,
			Text:       *text,
			Answers:    answers,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "cancel":
		ref, _, err := popRef(args)
		if err != nil {
			return errors.New("usage: tether-node thread cancel <ref>")
		}
		nodeID, sess := splitSessionRef(ref)
		var res orch.ThreadCancelResponse
		if err := callOrch(ctx, orch.MethodThreadCancel, orch.ThreadCancelRequest{
			TargetNode: nodeID,
			Session:    sess,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "archive":
		ref, _, err := popRef(args)
		if err != nil {
			return errors.New("usage: tether-node thread archive <ref>")
		}
		nodeID, sess := splitSessionRef(ref)
		var res orch.ThreadArchiveResponse
		if err := callOrch(ctx, orch.MethodThreadArchive, orch.ThreadArchiveRequest{
			TargetNode: nodeID,
			Session:    sess,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "watch":
		ref, rest, err := popRef(args)
		if err != nil {
			return errors.New("usage: tether-node thread watch <ref> [--note ...]")
		}
		fs := flag.NewFlagSet("thread watch", flag.ContinueOnError)
		note := fs.String("note", "", "optional note")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		nodeID, sess := splitSessionRef(ref)
		var res orch.ThreadWatchResponse
		if err := callOrch(ctx, orch.MethodThreadWatch, orch.ThreadWatchRequest{
			TargetNode: nodeID,
			Session:    sess,
			Note:       *note,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "unwatch":
		var ref string
		rest := args
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			ref, rest = args[0], args[1:]
		}
		fs := flag.NewFlagSet("thread unwatch", flag.ContinueOnError)
		watchID := fs.String("id", "", "optional watch id to cancel directly")
		nodeFlag := fs.String("node", "", "target node id when cancelling by --id on a remote node")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if ref == "" && *watchID == "" {
			return errors.New("usage: tether-node thread unwatch <ref> | --id <watch-id> [--node <node-id>]")
		}
		nodeID, sess := "", ""
		if ref != "" {
			nodeID, sess = splitSessionRef(ref)
		}
		if *nodeFlag != "" {
			nodeID = *nodeFlag
		}
		var res orch.ThreadUnwatchResponse
		if err := callOrch(ctx, orch.MethodThreadUnwatch, orch.ThreadUnwatchRequest{
			TargetNode: nodeID,
			Session:    sess,
			WatchID:    *watchID,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "watches":
		var res orch.ThreadWatchesResponse
		if err := callOrch(ctx, orch.MethodThreadWatches, struct{}{}, &res); err != nil {
			return err
		}
		return printJSON(res)

	default:
		return fmt.Errorf("unknown thread subcommand %q", sub)
	}
}

type stringListFlag []string

func (f *stringListFlag) String() string { return strings.Join(*f, ",") }
func (f *stringListFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

// parseParticipantFlag parses "agent[:model[:role[:name]]]".
func parseParticipantFlag(raw string) orch.DiscussParticipantSpec {
	parts := strings.SplitN(raw, ":", 4)
	spec := orch.DiscussParticipantSpec{Agent: strings.TrimSpace(parts[0])}
	if len(parts) > 1 {
		spec.Model = strings.TrimSpace(parts[1])
	}
	if len(parts) > 2 {
		spec.Role = strings.TrimSpace(parts[2])
	}
	if len(parts) > 3 {
		spec.Name = strings.TrimSpace(parts[3])
	}
	return spec
}

func runDiscussCLI(ctx context.Context, sub string, args []string) error {
	switch sub {
	case "start":
		fs := flag.NewFlagSet("discuss start", flag.ContinueOnError)
		preset := fs.String("preset", "committee", "discussion mode id (see `discuss modes`)")
		title := fs.String("title", "", "discussion room title")
		topic := fs.String("topic", "", "initial topic/question for the discussion")
		ws := fs.String("workspace", "", "target workspace resource name")
		participantsJSON := fs.String("participants-json", "", "JSON array of participant objects ({agent, model, mode, role, name, customInstruction})")
		var participantFlags stringListFlag
		fs.Var(&participantFlags, "participant", "repeatable participant spec: agent[:model[:role[:name]]]")
		maxRounds := fs.Int("max-rounds", 0, "override max discussion rounds (excluding chair synthesis)")
		maxWall := fs.Int("max-wall-seconds", 0, "override wall-clock budget in seconds")
		maxCost := fs.Float64("max-cost-usd", 0, "optional USD cost cap")
		chair := fs.String("chair", "", "optional chair participant id (e.g. p1)")
		watch := fs.Bool("watch", false, "subscribe until the discussion finishes (notifies on needs_input, stall, and completion)")
		note := fs.String("note", "", "optional note attached to the watch callback")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if *topic == "" && fs.NArg() > 0 {
			*topic = strings.Join(fs.Args(), " ")
		}
		var participants []orch.DiscussParticipantSpec
		if *participantsJSON != "" {
			if err := json.Unmarshal([]byte(*participantsJSON), &participants); err != nil {
				return fmt.Errorf("invalid --participants-json: %w", err)
			}
		}
		for _, pf := range participantFlags {
			participants = append(participants, parseParticipantFlag(pf))
		}
		var res orch.DiscussStartResponse
		if err := callOrch(ctx, orch.MethodDiscussStart, orch.DiscussStartRequest{
			TargetWorkspace:    *ws,
			Title:              *title,
			Preset:             *preset,
			Topic:              *topic,
			Participants:       participants,
			MaxRounds:          int32(*maxRounds),
			MaxWallSeconds:     int32(*maxWall),
			MaxCostUSD:         *maxCost,
			ChairParticipantID: *chair,
			Watch:              *watch,
			Note:               *note,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "post":
		ref, rest, err := popRef(args)
		if err != nil {
			return errors.New("usage: tether-node discuss post <ref> --text <msg> [--steer] [--summarize] [--watch]")
		}
		fs := flag.NewFlagSet("discuss post", flag.ContinueOnError)
		text := fs.String("text", "", "message text (supports @participant mentions)")
		steer := fs.Bool("steer", false, "inject into next round while running instead of queueing")
		summarize := fs.Bool("summarize", false, "trigger immediate chair synthesis")
		watch := fs.Bool("watch", false, "subscribe until the discussion turn finishes")
		note := fs.String("note", "", "optional watch note")
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if *text == "" && fs.NArg() > 0 {
			*text = strings.Join(fs.Args(), " ")
		}
		_, sess := splitSessionRef(ref)
		var res orch.DiscussPostResponse
		if err := callOrch(ctx, orch.MethodDiscussPost, orch.DiscussPostRequest{
			Session:   sess,
			Text:      *text,
			Steer:     *steer,
			Summarize: *summarize,
			Watch:     *watch,
			Note:      *note,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "read":
		ref, _, err := popRef(args)
		if err != nil {
			return errors.New("usage: tether-node discuss read <ref>")
		}
		_, sess := splitSessionRef(ref)
		var res orch.DiscussReadResponse
		if err := callOrch(ctx, orch.MethodDiscussRead, orch.DiscussReadRequest{
			Session: sess,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "stop":
		ref, _, err := popRef(args)
		if err != nil {
			return errors.New("usage: tether-node discuss stop <ref>")
		}
		_, sess := splitSessionRef(ref)
		var res orch.DiscussStopResponse
		if err := callOrch(ctx, orch.MethodDiscussStop, orch.DiscussStopRequest{
			Session: sess,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "modes":
		return runDiscussModesCLI(args)

	default:
		return fmt.Errorf("unknown discuss subcommand %q", sub)
	}
}

func runDiscussModesCLI(args []string) error {
	fs := flag.NewFlagSet("discuss modes", flag.ContinueOnError)
	root := fs.String("root", "", "node state directory (default: parent of $TETHER_CLI's directory or ~/.tether/node)")
	check := fs.Bool("check", false, "check user and workspace manifests/scripts and exit non-zero on error")
	dump := fs.String("dump", "", "print manifest entry and script source for a mode id")
	dryRun := fs.String("dry-run", "", "dry-run a mode locally with fake participants and print the trajectory")
	participants := fs.String("participants", "", "comma-separated agent list for --dry-run")
	seed := fs.Int64("seed", 1, "random seed for --dry-run")
	guide := fs.Bool("guide", false, "print the custom discussion mode authoring guide")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *guide {
		fmt.Print(discussion.Guide())
		return nil
	}

	nodeRoot := *root
	if nodeRoot == "" {
		// The CLI copy sits in <root>/orch; the socket may not (sockpath.Dir).
		if cli := os.Getenv("TETHER_CLI"); cli != "" {
			nodeRoot = filepath.Dir(filepath.Dir(cli))
		} else if layout, err := node.DefaultLayout(); err == nil {
			nodeRoot = layout.Root
		}
	}
	wsDir, err := os.Getwd()
	if err != nil {
		return err
	}

	infos := discussion.LoadModes(nodeRoot, wsDir)

	if *dump != "" {
		mode, err := discussion.ResolveMode(infos, *dump)
		if err != nil {
			return err
		}
		script := mode.ScriptSource
		manifestMode := proto.Clone(mode).(*nodev1.DiscussionMode)
		manifestMode.ScriptSource = ""
		manifestJSON, err := (protojson.MarshalOptions{Multiline: true, Indent: "  "}).Marshal(manifestMode)
		if err != nil {
			return err
		}
		fmt.Printf("# Manifest entry (%s)\n%s\n\n# Script (%s)\n%s", mode.Id, manifestJSON, mode.Script, script)
		if !strings.HasSuffix(script, "\n") {
			fmt.Println()
		}
		return nil
	}

	if *dryRun != "" {
		mode, err := discussion.ResolveMode(infos, *dryRun)
		if err != nil {
			return err
		}
		var agents []string
		if strings.TrimSpace(*participants) != "" {
			for _, part := range strings.Split(*participants, ",") {
				agents = append(agents, strings.TrimSpace(part))
			}
		}
		res, err := discussion.DryRun(mode, discussion.DryRunOptions{
			Participants: agents,
			Seed:         *seed,
		})
		if err != nil {
			return err
		}
		fmt.Print(res.Format())
		if res.Err != nil {
			return errors.New("dry-run failed")
		}
		return nil
	}

	if *check {
		var broken int
		for _, info := range infos {
			if info.Error == "" {
				continue
			}
			broken++
			id := info.GetMode().GetId()
			if id == "" {
				id = "<file>"
			}
			fmt.Fprintf(os.Stderr, "%s\t%s\t%s\t%s\n", id, info.Source, info.Path, info.Error)
		}
		if broken > 0 {
			return fmt.Errorf("%d discussion mode error(s) found", broken)
		}
		return nil
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	for _, info := range infos {
		id := info.GetMode().GetId()
		if id == "" {
			id = "<file>"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", id, info.GetMode().GetTitle(), info.Source, info.Error)
	}
	return tw.Flush()
}

func popRef(args []string) (string, []string, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", nil, errors.New("missing session ref")
	}
	return args[0], args[1:], nil
}

// splitSessionRef parses "<node>/sessions/<id>" or "sessions/<id>".
func splitSessionRef(ref string) (nodeID, session string) {
	ref = strings.TrimSpace(ref)
	ref = strings.TrimPrefix(ref, "tether-session://")
	if strings.HasPrefix(ref, "sessions/") {
		return "", ref
	}
	if n, rest, ok := strings.Cut(ref, "/sessions/"); ok {
		return n, "sessions/" + rest
	}
	return "", "sessions/" + ref
}

func callOrch(ctx context.Context, method string, payload any, out any) error {
	sock := os.Getenv("TETHER_SOCKET")
	token := os.Getenv("TETHER_SESSION_TOKEN")
	if sock == "" || token == "" {
		return errors.New(l10n.T("TETHER_SOCKET and TETHER_SESSION_TOKEN aren't set (this only works inside a Tether session)"))
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	client := &http.Client{
		Transport: &http2.Transport{
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, _, _ string, _ *tls.Config) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://node/internal/orch/"+method, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var e struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(body, &e) == nil && e.Message != "" {
			return fmt.Errorf("%s (%s)", e.Message, e.Code)
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out != nil && len(body) > 0 {
		return json.Unmarshal(body, out)
	}
	return nil
}

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func runFileCLI(ctx context.Context, sub string, args []string) error {
	switch sub {
	case "ls", "list":
		fs := flag.NewFlagSet("file ls", flag.ContinueOnError)
		nodeID := fs.String("node", "", "target node id (default: current node)")
		ws := fs.String("workspace", "", "target workspace resource name")
		p := fs.String("path", "", "directory path relative to the workspace")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if *p == "" && fs.NArg() > 0 {
			*p = fs.Arg(0)
		}
		var res orch.FileListResponse
		if err := callOrch(ctx, orch.MethodFileList, orch.FileListRequest{
			TargetNode:      *nodeID,
			TargetWorkspace: *ws,
			Path:            *p,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "search":
		fs := flag.NewFlagSet("file search", flag.ContinueOnError)
		nodeID := fs.String("node", "", "target node id (default: current node)")
		ws := fs.String("workspace", "", "target workspace resource name")
		query := fs.String("query", "", "fuzzy file path query")
		limit := fs.Int("limit", 50, "max matches to return")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if *query == "" && fs.NArg() > 0 {
			*query = strings.Join(fs.Args(), " ")
		}
		var res orch.FileSearchResponse
		if err := callOrch(ctx, orch.MethodFileSearch, orch.FileSearchRequest{
			TargetNode:      *nodeID,
			TargetWorkspace: *ws,
			Query:           *query,
			Limit:           int32(*limit),
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "read":
		fs := flag.NewFlagSet("file read", flag.ContinueOnError)
		nodeID := fs.String("node", "", "target node id (default: current node)")
		ws := fs.String("workspace", "", "target workspace resource name")
		p := fs.String("path", "", "file path relative to the workspace")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if *p == "" && fs.NArg() > 0 {
			*p = fs.Arg(0)
		}
		var res orch.FileReadResponse
		if err := callOrch(ctx, orch.MethodFileRead, orch.FileReadRequest{
			TargetNode:      *nodeID,
			TargetWorkspace: *ws,
			Path:            *p,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "pull":
		fs := flag.NewFlagSet("file pull", flag.ContinueOnError)
		nodeID := fs.String("node", "", "source node id (default: current node)")
		ws := fs.String("workspace", "", "source workspace resource name")
		src := fs.String("path", "", "source file or directory path relative to the source workspace")
		dest := fs.String("dest", "", "destination path relative to the current workspace (default: source base name)")
		force := fs.Bool("force", false, "overwrite existing destination files")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if *src == "" && fs.NArg() > 0 {
			*src = fs.Arg(0)
		}
		if *dest == "" && fs.NArg() > 1 {
			*dest = fs.Arg(1)
		}
		var res orch.FileTransferResponse
		if err := callOrch(ctx, orch.MethodFilePull, orch.FilePullRequest{
			SourceNode:      *nodeID,
			SourceWorkspace: *ws,
			SourcePath:      *src,
			DestPath:        *dest,
			Force:           *force,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	case "push":
		fs := flag.NewFlagSet("file push", flag.ContinueOnError)
		src := fs.String("path", "", "source file or directory path relative to the current workspace")
		nodeID := fs.String("node", "", "target node id (default: current node)")
		ws := fs.String("workspace", "", "target workspace resource name")
		dest := fs.String("dest", "", "destination path relative to the target workspace (default: source base name)")
		force := fs.Bool("force", false, "overwrite existing destination files")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if *src == "" && fs.NArg() > 0 {
			*src = fs.Arg(0)
		}
		if *dest == "" && fs.NArg() > 1 {
			*dest = fs.Arg(1)
		}
		var res orch.FileTransferResponse
		if err := callOrch(ctx, orch.MethodFilePush, orch.FilePushRequest{
			SourcePath:      *src,
			TargetNode:      *nodeID,
			TargetWorkspace: *ws,
			DestPath:        *dest,
			Force:           *force,
		}, &res); err != nil {
			return err
		}
		return printJSON(res)

	default:
		return fmt.Errorf("unknown file subcommand %q (expected ls|search|read|pull|push)", sub)
	}
}
