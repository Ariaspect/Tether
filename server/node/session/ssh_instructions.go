package session

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kheesu/tether/server/node/driver"
)

// An agent without remote tools (Agent.remote_workspaces false) still works
// on a workspace on another machine: it runs in the scratch directory, which
// holds an AGENTS.md telling it to reach the project over ssh and a remote
// helper that does so. Its built-in tools act on the scratch directory, so
// this is weaker than remote tools: edits go through copies or the shell,
// and approvals can't tell reading from writing.

// sshHelper is the helper's file name in the scratch directory.
const sshHelper = "remote"

// sshMaster is the ssh master connection's socket, in the scratch directory
// so that a sandbox that lets the agent write only there lets ssh make it.
const sshMaster = ".ssh-master"

// writeSSHInstructions writes AGENTS.md and the remote helper for r into
// dir, the scratch directory the agent runs in. It rewrites them at each
// start, as the workspace's directory may have changed.
func writeSSHInstructions(dir string, r *driver.Remote) error {
	if strings.HasPrefix(r.Target, "node:") {
		return driver.ErrRemoteUnsupported
	}
	host := r.Host()
	helper := filepath.Join(dir, sshHelper)
	run := fmt.Sprintf("ssh %s %s", shellQuote(host), shellQuote("cd "+shellQuote(r.Dir)+" && <command>"))
	var how string
	if runtime.GOOS == "windows" {
		how = fmt.Sprintf("Run commands on it with `%s`.", run)
	} else {
		if err := os.WriteFile(helper, []byte(sshHelperScript(dir, host, r.Dir)), 0o755); err != nil {
			return err
		}
		how = fmt.Sprintf(`Use the helper %[1]s (also ./%[2]s from here) for everything on it:
- `+"`./%[2]s '<command>'`"+` runs a shell command on %[3]q in %[4]s, e.g. `+"`./%[2]s 'git status'`, `./%[2]s 'rg -n TODO src'`, `./%[2]s 'sed -n 1,80p main.go'`"+`. It is %[5]s, over one shared connection.
- To change a file, copy it here, edit the copy with your own file tools, and copy it back: `+"`./%[2]s --pull src/app.go`"+` writes files/src/app.go, `+"`./%[2]s --push src/app.go`"+` writes it back to %[4]s/src/app.go (making its directory). A new file: write it under files/, then push it. Small changes may also be made with sed or a heredoc through the helper.`,
			helper, sshHelper, host, r.Dir, "`"+run+"`")
	}
	text := fmt.Sprintf(`# Remote workspace
The project you work on is on the machine %[1]q, in %[2]s. You yourself run on another machine, in %[3]s, a scratch directory that is not the project: never treat its files or its git status as the project's.
%[4]s
Paths are relative to %[2]s, or absolute on %[1]q.
Before starting, read the project's own instructions on %[1]q: %[2]s/AGENTS.md and %[2]s/CLAUDE.md, if they exist.
`, host, r.Dir, dir, how)
	return os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(text), 0o644)
}

// sshHelperScript is the remote helper: run a command, or pull and push a
// file between dir/files and the project.
func sshHelperScript(dir, host, project string) string {
	return fmt.Sprintf(`#!/bin/sh
# Written by Tether: works on the project %[3]s on %[2]s over ssh.
#   remote '<command>'   runs the command there, in the project
#   remote --pull PATH   copies PATH there to files/PATH here
#   remote --push PATH   copies files/PATH here to PATH there
set -e
here=%[1]s
project=%[5]s
q() { printf "'%%s'" "$(printf '%%s' "$1" | sed "s/'/'\\\\''/g")"; }
rsh() {
	ssh -T -o BatchMode=yes -o ConnectTimeout=15 -o ControlMaster=auto \
		-o ControlPath="$here/%[4]s" -o ControlPersist=10m -- %[2]s "cd $project && $1"
}
case "$1" in
--pull)
	[ -n "$2" ] || { echo "usage: remote --pull PATH" >&2; exit 2; }
	mkdir -p "$here/files/$(dirname -- "$2")"
	rsh "cat -- $(q "$2")" >"$here/files/$2"
	echo "files/$2"
	;;
--push)
	[ -n "$2" ] || { echo "usage: remote --push PATH" >&2; exit 2; }
	rsh "mkdir -p -- \"\$(dirname -- $(q "$2"))\" && cat >$(q "$2")" <"$here/files/$2"
	;;
*)
	rsh "$*"
	;;
esac
`, shellQuote(dir), shellQuote(host), project, sshMaster, shellQuote(shellQuote(project)))
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
