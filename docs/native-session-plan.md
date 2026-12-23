# Native session integration plan

## Scope and acceptance

A linked terminal must target the selected local conversation and checkout. The node reports the connection it actually established. Only submitted messages and provider-reported activity are shared. Drafts remain local. Existing remote workspace restrictions, standalone terminals, imported Codex conversations and other providers keep their current behavior.

| Driver | Connection with no terminal | Linked terminal | On last detach |
| --- | --- | --- | --- |
| Codex | Private App Server on supported Unix versions, or an existing shared server for imports | Live on the same socket. Legacy stdio releases an idle writer for resume. | Keep the normal server until idle |
| OpenCode | ACP | Live on a session-specific authenticated v2 loopback server starting with 2.5.1 in the 2.x line. Switch only while idle. | Return to ACP on the next web turn |
| Claude Code | stream-json, with Remote Control only on request | Experimental interactive attachment via the existing Remote Control URL. With Remote Control off, reconcile completed CLI-typed turns from `projects/*/<session>.jsonl`, otherwise resume only. | Leave the user-controlled bridge running. Otherwise final reconciliation and resume on the next web turn |
| Antigravity (agy) | ACP | Reconcile completed turns from the selected local transcript when available. Otherwise expose resume only. | Final reconciliation and fresh ACP resume on the next web turn |

## Stages

1. Establish a common driver contract. Preserve the existing Driver and Conn event interfaces. Describe live, history, resume and standalone explicitly. Keep protocol flags and secrets inside drivers. Expose only a mode on the wire.
2. In parallel, implement Codex and OpenCode policies, an agy history reader, and a session-owned attach/detach lifecycle. Validate the workspace, handle and remote restrictions before touching a process. Reserve the link before starting a PTY and undo it on failure. Never stop an active turn or background task to switch protocols.
3. Integrate history reconciliation and UI. Accept only stable, complete user/assistant exchanges. Avoid duplicates on repeated reads, reattach, restart and web-originated turns. Keep the transcript read-only. Agy 1.6.1 ACP did not attach to the interactive shared server in an isolated test. Do not claim live sync or inject keystrokes to emulate it. Show the negotiated mode beside the linked terminal and document fallback behavior.
4. Exercise capability selection, startup failure, multi-client detach, cleanup, wrong-session rejection, remote restrictions, transcript rotation, malformed input, in-flight turns, duplicate suppression and driver-specific event handling. Test protocol generation, the web build, and the affected Go packages with the race detector.
5. After the parallel work completes, review each diff and the integrated path. Run independent checks in isolated fixtures. Record evidence and limitations. Keep production deployments, live account actions and pull requests separate from implementation.

## Ownership

The session actor owns lifecycle decisions, terminal references, ordering and writes to the timeline. Drivers own provider-specific transports, native IDs and parsing. Terminal services launch the prepared command and notify the actor on failure or exit. The web client displays the reported mode without inferring it from a product or version.

## Review and verification

- The session now reserves each local link before launch, releases it once on failure or exit, and rejects a changed handle or a lost live endpoint. The last linked handle remains guarded in memory so an unsuccessful ACP resume cannot silently open a new conversation.
- Codex 0.177.4 and OpenCode 2.5.1 were exercised with isolated homes, real PTYs and loopback model fixtures. Each recorded four turns in order, starting on the web, switching to CLI, returning to web, and sending again after detach. These checks did not use a paid provider.
- The agy integration test uses a fake ACP process and a local transcript. A separate read-only replay with a copy of an agy 1.6.1 transcript recovered one missing exchange, with zero extra items on a second read. History mode appends missing turns without rewriting earlier timeline items. Backfilled messages keep their timestamps but can appear at the end. A provider reusing both a step number and timestamp can make two entries indistinguishable.
- Targeted Go race tests, including the hub, driver, session, terminal and remote restriction tests, passed. Linux and Windows vet, Protobuf lint and compatibility checks, the web production build and all 616 web tests passed. One web test timed out during a parallel build and passed on the full rerun. Shell tests affected by host startup scripts ran with isolated shell profiles.
- In Chrome the linked rows showed Live, History and Resume in a narrow sidebar, and the unlinked shell had no badge. The labels describe the negotiated link. They do not assert that a provider's external UI is currently connected.

## Claude Code account validation

Claude Code 2.1.337, 2.1.353 and 2.1.355 advertise interactive attachment by existing URL in `claude --help`. Anthropic documents [Remote Control](https://code.claude.com/docs/en/remote-control) and [account restrictions on cloud attachment](https://code.claude.com/docs/en/claude-code-on-the-web). These do not guarantee that a particular account can attach an interactive CLI to a Remote Control URL. The automated test uses a simulated bridge and a real terminal. It cannot verify Anthropic's acceptance of this combination.

1. In a disposable local workspace, sign in on the node and start a writable Claude Code thread. Send a unique marker from Tether. Enable Remote Control only if you agree to share the transcript with Anthropic.
2. Select **Attach Claude CLI via Remote Control (experimental)**. Check that the first marker appears, the workspace is unchanged, and the account shows one session. Stop if the CLI starts a new task or reports an access error.
3. Send a second marker from the terminal, then a third from Tether. Confirm that both views show each prompt and streaming reply once. Check tool approval and cancellation with a harmless command.
4. Close and reopen the terminal. Confirm that the same thread returns. Turn off Remote Control and check that the linked terminal closes, the next terminal uses **Resume**, and ordinary web chat still works.
5. Report OS, CLI version, account type, the first failing step and redacted error text. Omit workspace paths, session URLs, identifiers and credentials.
