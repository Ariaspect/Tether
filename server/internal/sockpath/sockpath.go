// Package sockpath keeps unix socket paths within what the platform accepts.
package sockpath

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"syscall"
)

// Max is the longest unix socket path the platform accepts: sun_path less
// its NUL, 103 bytes on macOS and 107 on Linux and Windows.
var Max = len(syscall.RawSockaddrUnix{}.Path) - 1

// Dir returns dir when a socket name of n bytes fits under it, and otherwise
// ~/.tether/run/<hash of dir>. A deep directory overflows: the desktop's
// ~/Library/Application Support/io.github.kheesu.tether.desktop/standalone-node
// leaves macOS room for a user name of 9 bytes. /tmp and $TMPDIR are no
// alternative, since macOS deletes files there that go unaccessed for days.
func Dir(dir string, n int) string {
	if len(dir)+1+n <= Max {
		return dir
	}
	// Whoever has a directory this deep built it from the home directory
	// (the desktop's data directory), so it resolves.
	home, _ := os.UserHomeDir()
	sum := sha256.Sum256([]byte(dir))
	return filepath.Join(home, ".tether", "run", hex.EncodeToString(sum[:6]))
}

// Relay locates the private target socket next to the owner channel.
func Relay(root string) string {
	return filepath.Join(Dir(filepath.Join(root, "run"), len("node.sock")), "t.sock")
}
