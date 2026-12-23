// Package tools serves an agent's file and shell tools over MCP, carried out
// on a target. Agents that run on the hub with their own tools turned off
// use these to work on another machine.
//
// The tools take the arguments of Claude Code's built-in tools of the same
// names, so a driver can present their calls as it presents the built-ins.
package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kheesu/tether/server/node/target"
)

// ServerName is the MCP server name agents are given: Claude names the
// tools mcp__<ServerName>__<tool>.
const ServerName = "target"

// Names are the tools served, which replace the agent's built-ins.
var Names = []string{"Bash", "BashOutput", "KillShell", "Read", "Write", "Edit", "Glob", "Grep"}

// ReadOnly are the tools that change nothing.
var ReadOnly = []string{"Read", "Glob", "Grep", "BashOutput"}

const (
	maxOutput       = 30000
	defaultTimeout  = 2 * time.Minute
	maxTimeout      = 10 * time.Minute
	defaultReadLine = 2000
	maxLineLength   = 2000
	maxReadBytes    = 10 << 20
	maxImageBytes   = 5 << 20
	maxGlobResults  = 100
)

// Tools carries out the tool calls on a target, in the workspace at Root.
type Tools struct {
	Restricted bool
	Owner      string
	T          target.Target
	Root       string

	mu     sync.Mutex
	shells map[string]*shell
	nextID int
	hasRg  *bool
}

func New(t target.Target, root string) *Tools {
	return &Tools{T: t, Root: root, shells: map[string]*shell{}}
}

// Content is one block of a tool result.
type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

// Result is a tool's answer; IsError marks a failed call.
type Result struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

func text(s string) Result { return Result{Content: []Content{{Type: "text", Text: s}}} }
func failure(s string) Result {
	return Result{Content: []Content{{Type: "text", Text: s}}, IsError: true}
}

// local tells whether paths are this machine's rather than POSIX paths.
func (t *Tools) local() bool { _, ok := t.T.(target.Local); return ok }

// abs resolves p against the workspace root.
func (t *Tools) abs(p string) string {
	if p == "" {
		return t.Root
	}
	if t.local() {
		if filepath.IsAbs(p) {
			return filepath.Clean(p)
		}
		return filepath.Join(t.Root, p)
	}
	if target.DrivePath(t.Root) {
		p = strings.ReplaceAll(p, "\\", "/")
		if target.DrivePath(p) {
			return p[:2] + path.Clean(p[2:])
		}
		if strings.HasPrefix(p, "/") {
			return t.Root[:2] + path.Clean(p)
		}
		return t.Root[:2] + path.Join(t.Root[2:], p)
	}
	if path.IsAbs(p) {
		return path.Clean(p)
	}
	return path.Join(t.Root, p)
}

// Call runs the tool name with the JSON arguments args.
func (t *Tools) Call(ctx context.Context, name string, args json.RawMessage) Result {
	if t.Restricted && !slices.Contains(ReadOnly, name) {
		return failure("read-only session")
	}
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	var err error
	var r Result
	switch name {
	case "Bash":
		var in bashInput
		if err = json.Unmarshal(args, &in); err == nil {
			r, err = t.bash(ctx, in)
		}
	case "BashOutput":
		var in struct {
			ID string `json:"bash_id"`
		}
		if err = json.Unmarshal(args, &in); err == nil {
			r, err = t.bashOutput(in.ID)
		}
	case "KillShell":
		var in struct {
			ID string `json:"shell_id"`
		}
		if err = json.Unmarshal(args, &in); err == nil {
			r, err = t.killShell(in.ID)
		}
	case "Read":
		var in readInput
		if err = json.Unmarshal(args, &in); err == nil {
			r, err = t.read(ctx, in)
		}
	case "Write":
		var in writeInput
		if err = json.Unmarshal(args, &in); err == nil {
			r, err = t.write(ctx, in)
		}
	case "Edit":
		var in editInput
		if err = json.Unmarshal(args, &in); err == nil {
			r, err = t.edit(ctx, in)
		}
	case "Glob":
		var in globInput
		if err = json.Unmarshal(args, &in); err == nil {
			r, err = t.glob(ctx, in)
		}
	case "Grep":
		var in grepInput
		if err = json.Unmarshal(args, &in); err == nil {
			r, err = t.grep(ctx, in)
		}
	default:
		return failure("unknown tool " + name)
	}
	if err != nil {
		return failure(err.Error())
	}
	return r
}

// --- Bash ---

type bashInput struct {
	Command         string  `json:"command"`
	Timeout         float64 `json:"timeout"` // milliseconds
	Description     string  `json:"description"`
	RunInBackground bool    `json:"run_in_background"`
}

// shellArgv runs command with bash where the target has it, else sh, with
// stderr joined to stdout there so their order survives the trip.
func shellArgv(command string) []string {
	return []string{"sh", "-c", `exec 2>&1; if command -v bash >/dev/null 2>&1; then exec bash -c "$1"; else exec sh -c "$1"; fi`, "sh", command}
}

// lockedBuffer is output written by a command while it is read.
type lockedBuffer struct {
	mu      sync.Mutex
	buf     bytes.Buffer
	dropped int
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Keep the newest output. Background servers can run for days.
	const limit = 1 << 20
	n := len(p)
	if n > limit {
		b.dropped += n - limit
		p = p[n-limit:]
	}
	if drop := b.buf.Len() + len(p) - limit; drop > 0 {
		b.buf.Next(drop)
		b.dropped += drop
	}
	b.buf.Write(p)
	return n, nil
}

func (b *lockedBuffer) drain() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.buf.String()
	if b.dropped != 0 {
		s = fmt.Sprintf("[output truncated by %d bytes]\n", b.dropped) + s
	}
	b.buf.Reset()
	b.dropped = 0
	return s
}

func (t *Tools) bash(ctx context.Context, in bashInput) (Result, error) {
	if strings.TrimSpace(in.Command) == "" {
		return Result{}, errors.New("command is empty")
	}
	spec := target.ExecSpec{Owner: t.Owner, Argv: shellArgv(in.Command), Dir: t.Root}
	if target.DrivePath(t.Root) {
		spec.Argv = []string{"powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", in.Command}
	}
	if in.RunInBackground {
		return t.startShell(spec, in.Command)
	}
	timeout := defaultTimeout
	if in.Timeout > 0 {
		timeout = min(time.Duration(in.Timeout)*time.Millisecond, maxTimeout)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var out lockedBuffer
	spec.Stdout, spec.Stderr = &out, &out
	p, err := t.T.Start(ctx, spec)
	if err != nil {
		return Result{}, err
	}
	err = p.Wait()
	s := truncate(out.drain())
	if ctx.Err() != nil {
		status := "Command cancelled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			status = fmt.Sprintf("Command timed out after %s", timeout)
		}
		if errors.Is(err, target.ErrOutcomeUnknown) || strings.HasPrefix(t.T.ID(), "ssh:") {
			status += " (termination unconfirmed)"
		}
		return failure(s + "\n" + status), nil
	}
	if err != nil {
		return failure(strings.TrimRight(s, "\n") + "\n" + commandError(err)), nil
	}
	return text(s), nil
}

func commandError(err error) string {
	if code := target.ExitCode(err); code >= 0 {
		return fmt.Sprintf("Exit code %d", code)
	}
	if errors.Is(err, target.ErrOutcomeUnknown) {
		return err.Error()
	}
	return "Command terminated without an exit status: " + err.Error()
}

func truncate(s string) string {
	if len(s) <= maxOutput {
		return s
	}
	cut := s[:maxOutput]
	for !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut + fmt.Sprintf("\n... [%d characters truncated]", len(s)-len(cut))
}

// shell is a command run in the background.
type shell struct {
	command string
	proc    target.Proc
	out     lockedBuffer

	done chan struct{}
	err  error
}

func (t *Tools) startShell(spec target.ExecSpec, command string) (Result, error) {
	sh := &shell{command: command, done: make(chan struct{})}
	spec.Stdout, spec.Stderr = &sh.out, &sh.out
	p, err := t.T.Start(context.Background(), spec)
	if err != nil {
		return Result{}, err
	}
	sh.proc = p
	go func() {
		sh.err = p.Wait()
		close(sh.done)
	}()
	t.mu.Lock()
	t.nextID++
	id := "bash_" + strconv.Itoa(t.nextID)
	t.shells[id] = sh
	t.mu.Unlock()
	return text(fmt.Sprintf("Command running in background with ID: %s", id)), nil
}

func (t *Tools) shell(id string) (*shell, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	sh, ok := t.shells[id]
	if !ok {
		return nil, fmt.Errorf("no background shell %q", id)
	}
	return sh, nil
}

func (t *Tools) bashOutput(id string) (Result, error) {
	sh, err := t.shell(id)
	if err != nil {
		return Result{}, err
	}
	status := "running"
	select {
	case <-sh.done:
		status = "completed (exit code 0)"
		if sh.err != nil {
			status = commandError(sh.err)
		}
	default:
	}
	fresh := sh.out.drain()
	return text(fmt.Sprintf("<status>%s</status>\n<output>\n%s</output>", status, truncate(fresh))), nil
}

func (t *Tools) killShell(id string) (Result, error) {
	sh, err := t.shell(id)
	if err != nil {
		return Result{}, err
	}
	select {
	case <-sh.done:
	default:
		if err := sh.proc.Terminate(); err != nil {
			if errors.Is(err, target.ErrOutcomeUnknown) {
				_ = sh.proc.Kill()
			}
			return Result{}, err
		}
		select {
		case <-sh.done:
		case <-time.After(5 * time.Second):
			if err := sh.proc.Kill(); err != nil {
				return Result{}, err
			}
			select {
			case <-sh.done:
			case <-time.After(5 * time.Second):
				return failure("Termination unconfirmed"), nil
			}
		}
	}
	if errors.Is(sh.err, target.ErrOutcomeUnknown) {
		return failure(sh.err.Error()), nil
	}
	t.mu.Lock()
	delete(t.shells, id)
	t.mu.Unlock()
	return text("Killed shell " + id), nil
}

// Close stops the background shells.
func (t *Tools) Close() {
	t.mu.Lock()
	shells := t.shells
	t.shells = map[string]*shell{}
	t.mu.Unlock()
	for _, sh := range shells {
		sh.proc.Kill()
	}
}

// --- Read ---

type readInput struct {
	FilePath string `json:"file_path"`
	Offset   int    `json:"offset"` // first line, from 1
	Limit    int    `json:"limit"`
}

var imageTypes = map[string]string{".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp"}

func (t *Tools) read(ctx context.Context, in readInput) (Result, error) {
	name := t.abs(in.FilePath)
	info, err := t.T.FS().Stat(ctx, name)
	if err != nil {
		return Result{}, err
	}
	if info.IsDir() {
		return Result{}, fmt.Errorf("%s is a directory; list it with Bash (ls)", name)
	}
	if mime, ok := imageTypes[strings.ToLower(path.Ext(name))]; ok {
		data, err := t.T.FS().ReadFile(ctx, name, maxImageBytes)
		if err != nil {
			return Result{}, err
		}
		return Result{Content: []Content{{Type: "image", Data: base64.StdEncoding.EncodeToString(data), MimeType: mime}}}, nil
	}
	data, err := t.T.FS().ReadFile(ctx, name, maxReadBytes)
	if errors.Is(err, target.ErrTooLarge) {
		return Result{}, fmt.Errorf("%s is %d bytes; read part of it with Bash (sed -n, head, tail)", name, info.Size())
	}
	if err != nil {
		return Result{}, err
	}
	if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
		return Result{}, fmt.Errorf("%s is a binary file (%d bytes)", name, len(data))
	}
	if len(data) == 0 {
		return text("<system-reminder>The file exists but is empty.</system-reminder>"), nil
	}
	lines := strings.SplitAfter(string(data), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	first := max(in.Offset, 1)
	limit := in.Limit
	if limit <= 0 {
		limit = defaultReadLine
	}
	if first > len(lines) {
		return text(fmt.Sprintf("<system-reminder>The file has only %d lines.</system-reminder>", len(lines))), nil
	}
	var b strings.Builder
	for i := first - 1; i < len(lines) && i < first-1+limit; i++ {
		line := strings.TrimRight(lines[i], "\r\n")
		if len(line) > maxLineLength {
			line = line[:maxLineLength]
			for !utf8.ValidString(line) {
				line = line[:len(line)-1]
			}
			line += "… [line truncated]"
		}
		fmt.Fprintf(&b, "%6d\t%s\n", i+1, line)
	}
	return text(b.String()), nil
}

// --- Write and Edit ---

type writeInput struct {
	FilePath string `json:"file_path"`
	Content  string `json:"content"`
}

func (t *Tools) write(ctx context.Context, in writeInput) (Result, error) {
	name := t.abs(in.FilePath)
	_, statErr := t.T.FS().Stat(ctx, name)
	dir := path.Dir(name)
	if t.local() {
		dir = filepath.Dir(name)
	}
	if err := t.T.FS().MkdirAll(ctx, dir, 0o755); err != nil {
		return Result{}, err
	}
	if err := t.T.FS().WriteFile(ctx, name, []byte(in.Content), 0o644); err != nil {
		return Result{}, err
	}
	if statErr == nil {
		return text("The file " + name + " has been updated successfully."), nil
	}
	return text("File created successfully at: " + name), nil
}

type editInput struct {
	FilePath   string `json:"file_path"`
	OldString  string `json:"old_string"`
	NewString  string `json:"new_string"`
	ReplaceAll bool   `json:"replace_all"`
}

func (t *Tools) edit(ctx context.Context, in editInput) (Result, error) {
	name := t.abs(in.FilePath)
	if in.OldString == in.NewString {
		return Result{}, errors.New("old_string and new_string are the same")
	}
	data, err := t.T.FS().ReadFile(ctx, name, maxReadBytes)
	if errors.Is(err, fs.ErrNotExist) && in.OldString == "" {
		return t.write(ctx, writeInput{FilePath: in.FilePath, Content: in.NewString})
	}
	if err != nil {
		return Result{}, err
	}
	s := string(data)
	if in.OldString == "" {
		return Result{}, errors.New("old_string is empty but the file exists; use Write to replace it")
	}
	n := strings.Count(s, in.OldString)
	switch {
	case n == 0:
		return Result{}, fmt.Errorf("old_string was not found in %s", name)
	case n > 1 && !in.ReplaceAll:
		return Result{}, fmt.Errorf("old_string occurs %d times in %s; give more context to make it unique, or set replace_all", n, name)
	}
	if in.ReplaceAll {
		s = strings.ReplaceAll(s, in.OldString, in.NewString)
	} else {
		s = strings.Replace(s, in.OldString, in.NewString, 1)
	}
	if err := t.T.FS().WriteFile(ctx, name, []byte(s), 0o644); err != nil {
		return Result{}, err
	}
	return text("The file " + name + " has been updated successfully."), nil
}

// --- Glob ---

type globInput struct {
	Pattern string `json:"pattern"`
	Path    string `json:"path"`
}

// globRegexp translates a glob with ** and {a,b} to a regular expression
// matching slash-separated paths relative to the search root.
func globRegexp(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	inClass, braces := false, 0
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case inClass:
			if c == ']' {
				inClass = false
			}
			if c == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		case c == '*' && strings.HasPrefix(pattern[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case c == '*' && strings.HasPrefix(pattern[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '[':
			inClass = true
			b.WriteByte('[')
			if i+1 < len(pattern) && pattern[i+1] == '!' {
				b.WriteByte('^')
				i++
			}
		case c == '{':
			braces++
			b.WriteString("(?:")
		case c == '}' && braces > 0:
			braces--
			b.WriteString(")")
		case c == ',' && braces > 0:
			b.WriteString("|")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

// listFiles lists the files under dir, relative to it, leaving out .git and,
// where rg is installed, what .gitignore ignores.
func (t *Tools) listFiles(ctx context.Context, dir string) ([]string, error) {
	argv := []string{"sh", "-c",
		`if command -v rg >/dev/null 2>&1; then rg --files --hidden -g '!.git'; else find . -name .git -prune -o -type f -print | sed 's|^\./||'; fi`}
	if target.DrivePath(dir) {
		argv = []string{"rg", "--files", "--hidden", "-g", "!.git", "--path-separator", "/"}
	}
	r, err := target.Run(ctx, t.T, target.ExecSpec{Dir: dir, Argv: argv})
	if err != nil {
		return nil, err
	}
	if r.Code > 1 {
		return nil, fmt.Errorf("listing %s: %s", dir, strings.TrimSpace(string(r.Stderr)))
	}
	var files []string
	for _, f := range strings.Split(string(r.Stdout), "\n") {
		f = strings.TrimSuffix(f, "\r")
		if f != "" {
			files = append(files, f)
		}
	}
	return files, nil
}

func (t *Tools) glob(ctx context.Context, in globInput) (Result, error) {
	dir := t.abs(in.Path)
	pattern := in.Pattern
	if path.IsAbs(pattern) {
		// An absolute pattern searches from its literal leading directories.
		dir, pattern = splitLiteral(pattern)
	}
	re, err := globRegexp(pattern)
	if err != nil {
		return Result{}, fmt.Errorf("bad pattern %q: %v", in.Pattern, err)
	}
	files, err := t.listFiles(ctx, dir)
	if err != nil {
		return Result{}, err
	}
	var matched []string
	for _, f := range files {
		if re.MatchString(f) {
			matched = append(matched, path.Join(dir, f))
		}
	}
	sort.Strings(matched)
	if len(matched) == 0 {
		return text("No files found"), nil
	}
	more := ""
	if len(matched) > maxGlobResults {
		more = fmt.Sprintf("\n(Results are truncated: %d of %d shown. Use a more specific path or pattern.)", maxGlobResults, len(matched))
		matched = matched[:maxGlobResults]
	}
	return text(strings.Join(matched, "\n") + more), nil
}

// splitLiteral splits an absolute pattern into its leading directories
// without wildcards and the rest.
func splitLiteral(pattern string) (dir, rest string) {
	parts := strings.Split(pattern, "/")
	i := 0
	for i < len(parts)-1 && !strings.ContainsAny(parts[i], "*?[{") {
		i++
	}
	return "/" + path.Join(parts[:i]...), strings.Join(parts[i:], "/")
}

// --- Grep ---

type grepInput struct {
	Pattern    string `json:"pattern"`
	Path       string `json:"path"`
	Glob       string `json:"glob"`
	Type       string `json:"type"`
	OutputMode string `json:"output_mode"`
	IgnoreCase bool   `json:"-i"`
	LineNums   *bool  `json:"-n"`
	After      int    `json:"-A"`
	Before     int    `json:"-B"`
	Context    int    `json:"-C"`
	Multiline  bool   `json:"multiline"`
	HeadLimit  int    `json:"head_limit"`
	Offset     int    `json:"offset"`
}

func (t *Tools) rg(ctx context.Context) bool {
	if target.DrivePath(t.Root) {
		return true
	}
	t.mu.Lock()
	known := t.hasRg
	t.mu.Unlock()
	if known != nil {
		return *known
	}
	r, err := target.Run(ctx, t.T, target.ExecSpec{Argv: []string{"sh", "-c", "command -v rg"}})
	has := err == nil && r.Code == 0
	t.mu.Lock()
	t.hasRg = &has
	t.mu.Unlock()
	return has
}

func (t *Tools) grep(ctx context.Context, in grepInput) (Result, error) {
	if in.Pattern == "" {
		return Result{}, errors.New("pattern is empty")
	}
	where := t.abs(in.Path)
	mode := cmpOr(in.OutputMode, "files_with_matches")
	lineNums := in.LineNums == nil || *in.LineNums
	var argv []string
	if t.rg(ctx) {
		argv = []string{"rg", "--no-heading", "--color=never", "--hidden", "-g", "!.git"}
		switch mode {
		case "files_with_matches":
			argv = append(argv, "-l")
		case "count":
			argv = append(argv, "-c")
		default:
			if lineNums {
				argv = append(argv, "-n")
			}
			argv = appendContext(argv, in)
		}
		if in.IgnoreCase {
			argv = append(argv, "-i")
		}
		if in.Multiline {
			argv = append(argv, "-U", "--multiline-dotall")
		}
		if in.Glob != "" {
			argv = append(argv, "--glob", in.Glob)
		}
		if in.Type != "" {
			argv = append(argv, "--type", in.Type)
		}
		argv = append(argv, "-e", in.Pattern, "--", where)
	} else {
		argv = []string{"grep", "-rIE", "--exclude-dir=.git"}
		switch mode {
		case "files_with_matches":
			argv = append(argv, "-l")
		case "count":
			argv = append(argv, "-c")
		default:
			if lineNums {
				argv = append(argv, "-n")
			}
			argv = appendContext(argv, in)
		}
		if in.IgnoreCase {
			argv = append(argv, "-i")
		}
		if in.Glob != "" {
			argv = append(argv, "--include="+in.Glob)
		}
		argv = append(argv, "-e", in.Pattern, "--", where)
	}
	r, err := target.Run(ctx, t.T, target.ExecSpec{Argv: argv, Dir: t.Root})
	if err != nil {
		return Result{}, err
	}
	if r.Code == 1 {
		return text("No matches found"), nil
	}
	if r.Code != 0 {
		return Result{}, fmt.Errorf("%s: %s", argv[0], strings.TrimSpace(string(r.Stderr)))
	}
	lines := strings.Split(strings.TrimRight(string(r.Stdout), "\n"), "\n")
	if mode == "count" {
		// grep -c lists files without matches too.
		kept := lines[:0]
		for _, l := range lines {
			if !strings.HasSuffix(l, ":0") {
				kept = append(kept, l)
			}
		}
		lines = kept
	}
	if mode == "files_with_matches" {
		sort.Strings(lines)
	}
	if in.Offset > 0 {
		lines = lines[min(in.Offset, len(lines)):]
	}
	if in.HeadLimit > 0 && len(lines) > in.HeadLimit {
		lines = lines[:in.HeadLimit]
	}
	out := strings.Join(lines, "\n")
	if mode == "files_with_matches" {
		out = fmt.Sprintf("Found %d files\n%s", len(lines), out)
	}
	return text(truncate(out)), nil
}

func appendContext(argv []string, in grepInput) []string {
	if in.Context > 0 {
		return append(argv, "-C", strconv.Itoa(in.Context))
	}
	if in.After > 0 {
		argv = append(argv, "-A", strconv.Itoa(in.After))
	}
	if in.Before > 0 {
		argv = append(argv, "-B", strconv.Itoa(in.Before))
	}
	return argv
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
