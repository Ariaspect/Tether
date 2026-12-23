# Changelog

Notable changes to Tether. The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/).

Tether is a fork of [Trizano](https://github.com/1molchuan/Trizano) 0.11.0. For changes up to the fork, see [Trizano's changelog](https://github.com/1molchuan/Trizano/blob/main/CHANGELOG.md).

## [Unreleased]

## [0.4.0] - 2026-12-22

### Added
- Run supported versions of Codex, OpenCode and Copilot on the hub alongside Claude Code and Antigravity. See [Daily use](docs/wiki/Daily-Use.md#run-a-session-on-the-hub-with-files-on-another-machine) for compatible versions and requirements.
- Recover MCP shell output after brief node disconnects. Updated nodes keep jobs alive for two minutes without contact and retain the latest 1 MiB of output per job.
- Show connection recovery and remote agent availability in Web and Android.

### Changed
- Hub sessions require restricted remote tools. The experimental environment variable and instruction-only SSH fallback are retired. SSH-only POSIX hosts still support remote tools without process recovery.

### Fixed
- Propagate MCP cancellation to the running command. Report uncertain outcomes after connection loss and avoid replaying interrupted file mutations.

## [0.3.0] - 2026-12-22

### Added
- Run agents on the hub while files, commands, terminals and previews stay on a connected node. Reverse-connected nodes can use their existing connection without SSH. See [Daily use](docs/wiki/Daily-Use.md#run-a-session-on-the-hub-with-files-on-another-machine) for requirements and experimental agent support.
- Transfer files between workspaces and machines. The fleet policy controls approval for writes to another machine.
- Sign in to the browser with a password and a time-based one-time code.
- Connect Codex Cloud and Claude Remote Control sessions, and discover and import local Codex sessions across a node.

### Changed
- Web and Android group workspaces by the machine holding the files. The web workspace dialog lets you choose where the agent runs.

### Fixed
- Imported Codex sessions track local history changes and send turns through the shared app server.
- Mobile text selection, drawer gestures, permission previews and narrow settings layouts are easier to use.

## [0.2.0] - 2026-12-10

### Added
- Remote workspaces work beyond the agent itself: files, search, review, git and worktrees, terminals (kept alive across dropped connections), agent terminals, project scripts and dev-server ports all run on the workspace's SSH host.
- Antigravity gets the remote tools too. Other agents (Codex, OpenCode, Copilot) can work on remote workspaces through generated SSH instructions in their scratch directory.
- Picking an SSH host when adding a workspace, a host health indicator, and the remote host shown in the new-session picker on Web and Android; agents without remote support are greyed out.
- Plugins: per-node plugins with an MCP server, a skill and a supervised service that calls the node API with scoped permissions, enabled in node settings with hub-wide defaults. See [Plugins](docs/wiki/Plugins.md).
- The auto-resume plugin resumes sessions stopped by a usage limit once the limit resets; clients show when a limit resets.
- An account quota plugin UI with slot switching, and the opt-in tailnet-worker plugin.
- Hub-managed global instructions, skills and plugin defaults for the whole fleet.
- `tether-hub upgrade` installs a release over the running one and restarts the service: it checks `SHA256SUMS`, keeps the previous programs in `<dir>.prev` and leaves the data directory alone, so devices stay signed in. `--check` only reports whether a newer release exists.

### Changed
- A new logo: a woven chain-link T.

### Fixed
- Slow build installs on remote nodes no longer time out, and the build is sent compressed.
- Antigravity usage with an omitted or empty reset time no longer fails.
- `setup.ps1` runs under `irm | iex`.

## [0.1.0] - 2026-12-08

### Added
- Remote targets: a Claude Code session can run on the hub and work on a workspace on any SSH host. Commands, background jobs, file reads and edits run on the target over SSH and SFTP, and the target needs nothing installed. Add one by typing `host:path` in the workspace dialog. See [Remote Targets](docs/wiki/Remote-Targets.md).
- English interface by default on Web, Desktop and Android, with Chinese under **Settings → Language**. The hub and node follow `TETHER_LANG` (`en` by default, or `zh`).
- `tether-hub roster reset --origin URL` moves an entry to a new address, for a hub whose public URL changed.

### Changed
- Renamed to Tether: the programs are `tether-hub` and `tether-node`, data lives in `~/.tether`, environment variables start with `TETHER_`, the API packages are `tether.*.v1`, and the Android app id is `io.github.kheesu.tether`. Tether doesn't interoperate with Trizano: its clients, nodes and data directories can't connect to a Trizano hub, or the other way round.

### Fixed
- Tests no longer write the managed skill into the real home directory.

[Unreleased]: https://github.com/kheesu/Tether/compare/v0.4.0...HEAD
[0.4.0]: https://github.com/kheesu/Tether/compare/v0.3.0...v0.4.0
[0.3.0]: https://github.com/kheesu/Tether/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/kheesu/Tether/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/kheesu/Tether/releases/tag/v0.1.0
