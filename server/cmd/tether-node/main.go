// Command tether-node is the per-machine daemon of Tether.
//
//	tether-node serve                   run the daemon in the foreground
//	tether-node join <hub-url>          enroll this machine with a hub
//	tether-node attach                  bridge stdio to the daemon, starting it if needed
//	tether-node stop                    have the daemon stop its agents and exit, if it runs
//	tether-node admin <subcommand>      owner emergency CLI over node.sock
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/kheesu/tether/server/node"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd, args := os.Args[1], os.Args[2:]
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if cmd == "nodes" || cmd == "delegate" || cmd == "thread" || cmd == "discuss" || cmd == "file" {
		if err := runOrchCLI(ctx, cmd, args); err != nil {
			fail(err)
		}
		return
	}
	if cmd == "mcp" {
		if err := runMCPServer(ctx, os.Stdin, os.Stdout, callOrch); err != nil {
			fail(err)
		}
		return
	}
	if cmd == "mcp-target" {
		if err := runMCPTarget(ctx, args); err != nil {
			fail(err)
		}
		return
	}
	if cmd == "admin" {
		if err := node.RunAdminCLI(ctx, args, os.Stdout); err != nil {
			fail(err)
		}
		return
	}
	if cmd == "service" {
		if err := runService(args); err != nil {
			fail(err)
		}
		return
	}
	if cmd == "logs" {
		if err := runLogs(args); err != nil {
			fail(err)
		}
		return
	}
	if cmd == "setup" {
		if err := runSetup(ctx, args); err != nil {
			fail(err)
		}
		return
	}

	flags := flag.NewFlagSet(cmd, flag.ExitOnError)
	root := flags.String("root", "", "state directory (default ~/.tether/node)")
	var joinTitle *string
	var allowInsecureHTTP *bool
	switch cmd {
	case "serve":
		// Accepted so service units written for older versions still start.
		flags.Bool("connect", false, "deprecated, has no effect: reverse connections follow entries.json and the roster")
	case "join":
		joinTitle = flags.String("title", "", "display name for this node on the hub (default hostname)")
		allowInsecureHTTP = flags.Bool("allow-insecure-http", false, "allow plain http:// URLs outside loopback")
		args = reorderFlagsFirst(args, map[string]bool{"root": true, "title": true})
	}
	flags.Parse(args)

	layout, err := node.DefaultLayout()
	if err != nil {
		fail(err)
	}
	if *root != "" {
		// Absolute, since agents are given paths under it and the hub passes
		// one relative to the ssh login's home.
		if layout.Root, err = filepath.Abs(*root); err != nil {
			fail(err)
		}
	}

	switch cmd {
	case "serve":
		if newer := node.NewestBuild(layout); newer != "" {
			err = restartServe(newer, layout)
			break
		}
		err = node.Serve(ctx, layout)
		var restart node.Restart
		if errors.As(err, &restart) {
			err = restartServe(restart.Exe, layout)
		}
	case "join":
		if flags.NArg() != 1 {
			fmt.Fprintln(os.Stderr, "usage: tether-node join [--root DIR] [--title NAME] [--allow-insecure-http] <hub-url>")
			os.Exit(2)
		}
		_, err = node.Join(ctx, layout, node.JoinOptions{
			HubURL:            flags.Arg(0),
			Title:             *joinTitle,
			AllowInsecureHTTP: *allowInsecureHTTP,
		})
	case "attach":
		slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
		err = node.Attach(ctx, layout, os.Stdin, os.Stdout)
	case "stop":
		err = node.Stop(ctx, layout)
	default:
		usage()
	}
	if err != nil {
		fail(err)
	}
}

// reorderFlagsFirst lets flags appear after the positional hub URL in
// `tether-node join https://hub --allow-insecure-http --root /tmp/node`.
func reorderFlagsFirst(args []string, takesValue map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && takesValue[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: tether-node serve|join|setup|attach|stop|service|logs|admin|nodes|delegate|thread|discuss|file|mcp ...")
	os.Exit(2)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "tether-node:", err)
	os.Exit(1)
}
