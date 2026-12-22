import { timestampMs } from "@bufbuild/protobuf/wkt";
import { Link, useNavigate } from "@tanstack/react-router";
import {
  ArrowUpRightIcon,
  ChevronDownIcon,
  DownloadIcon,
  FolderIcon,
  GitBranchIcon,
  MessageSquareIcon,
  PlusIcon,
  ServerIcon,
  SquareTerminalIcon,
  UsersIcon,
  XIcon,
} from "lucide-react";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";

import { NodeState } from "@tether/proto/hub/v1/node";
import { SessionState, type DiscussionMode, type DiscussionModeInfo, type Session } from "@tether/proto/node/v1/session";

import { IdeButton } from "~/components/ide/IdeButton";
import { AgentIcon } from "~/components/AgentIcon";
import { machines } from "~/lib/machines";
import { remoteHost } from "~/components/RemoteHost";
import { DiscussionSetup } from "~/components/DiscussionSetup";
import { Composer } from "~/components/session/composer/Composer";
import { ModelPicker } from "~/components/session/composer/ModelPicker";
import { ModeMenu } from "~/components/session/composer/ModeMenu";
import { PlanToggle } from "~/components/session/composer/PlanToggle";
import { ImportNativeDialog } from "~/components/session/ImportNativeDialog";
import { SplitPaneMenu, useSplitPane } from "~/components/session/SplitStage";
import { WorkspaceDialog } from "~/components/WorkspaceDialog";
import { Button } from "~/components/ui/button";
import { Hint } from "~/components/ui/hint";
import { Menu, MenuPopup, MenuRadioGroup, MenuRadioItem, MenuTrigger } from "~/components/ui/menu";
import { SidebarTrigger, useSidebar } from "~/components/ui/sidebar";
import { useSidebarSwipe } from "~/hooks/useSwipeDrawers";
import { hasCustomTitleBar, onDesktopDragMouseDown } from "~/lib/desktop";
import {
  DISCUSSION_AGENT_ID,
  defaultDiscussionForMode,
  modeHasEditableRole,
  toDiscussionConfig,
  validateDiscussionParticipants,
  type DraftDiscussion,
} from "~/lib/discussion";
import { BINDINGS, keysLabel } from "~/lib/keybindings";
import { resolvePrefs, usePrefs, writePrefs, type NewSessionPrefs } from "~/lib/prefs";
import { mergeSkillCommands, useWorkspaceSkills } from "~/lib/skills";
import type { UploadedAttachment } from "~/lib/uploads";
import { cn } from "~/lib/utils";
import { nodeApi } from "~/rpc/client";
import { sessionIdOf, useAppStore } from "~/state/store";
import { putSession } from "~/state/sync";
import { attempt } from "~/state/toast";
import { tr, trx } from "~/lib/i18n";

const paletteKeys = keysLabel(BINDINGS.find((b) => b.command === "palette.toggle")!.keys);

function greeting(): string {
  const hour = new Date().getHours();
  if (hour < 6) return tr("It's late. What do you want to build?");
  if (hour < 12) return tr("Good morning. What do you want to build?");
  if (hour < 18) return tr("Good afternoon. What do you want to build?");
  return tr("Good evening. What do you want to build?");
}

function shortAgo(ms: number): string {
  const mins = Math.floor((Date.now() - ms) / 60_000);
  if (mins < 1) return tr("just now");
  if (mins < 60) return tr("{0}m ago", mins);
  const hrs = Math.floor(mins / 60);
  if (hrs < 24) return tr("{0}h ago", hrs);
  return tr("{0}d ago", Math.floor(hrs / 24));
}

/**
 * Codex App / CodexHost inspired New Session home: unified top bar,
 * clean centered workspace selector + elevated composer, and recent sessions strip.
 */
export function NewSession({
  nodeHint,
  workspaceHint,
  worktreeHint,
  kindHint,
  modeHint,
  paneId,
  embedded = false,
  onCreated,
}: {
  nodeHint?: string;
  workspaceHint?: string;
  worktreeHint?: string;
  kindHint?: "discussion";
  modeHint?: string;
  paneId?: string;
  embedded?: boolean;
  onCreated?: (nodeId: string, sessionName: string) => void;
}) {
  const nodes = useAppStore((s) => s.nodes);
  const nodeOrder = useAppStore((s) => s.nodeOrder);
  const navigate = useNavigate();
  const pane = useSplitPane();
  const { open: sidebarOpen, isMobile } = useSidebar();
  const [page, setPage] = useState<HTMLDivElement | null>(null);
  useSidebarSwipe(embedded ? null : page);
  const onlineIds = nodeOrder.filter((id) => nodes[id]!.node.state === NodeState.ONLINE);

  const groups = machines(nodes, nodeOrder).filter((m) => m.nodeId ? onlineIds.includes(m.nodeId) : m.workspaces.some((w) => onlineIds.includes(w.runnerNodeId)));
  const [nodeChoice, setNodeChoice] = useState<string>();
  const [workspaceChoice, setWorkspaceChoice] = useState(workspaceHint && nodeHint ? nodeHint + "/" + workspaceHint : undefined);
  const machine = groups.find((m) => m.key === nodeChoice)
    ?? groups.find((m) => m.workspaces.some((w) => w.key === workspaceChoice))
    ?? groups.find((m) => m.nodeId === nodeHint) ?? groups[0];
  const workspaces = machine?.workspaces.filter((w) => onlineIds.includes(w.runnerNodeId)) ?? [];
  const selected = workspaces.find((w) => w.key === workspaceChoice) ?? workspaces[0];
  const workspace = selected?.workspace;
  const nodeId = selected?.runnerNodeId ?? machine?.nodeId;
  const node = nodeId ? nodes[nodeId] : undefined;
  const nodeTarget = workspace?.target.startsWith("node:");
  const [worktreePath, setWorktreePath] = useState(worktreeHint ?? "");

  const nodeAgents = node?.agents;
  // On another machine's workspace, agents without remote tools work over ssh as told, which the hint says.
  const host = remoteHost(workspace);
  const agents = useMemo(
    () => (nodeAgents ?? [])
      .filter((a) => !nodeTarget || a.remoteWorkspaces || a.nodeTargetMcp)
      .map((a) => {
        if (nodeTarget && a.nodeTargetMcp) {
          return { ...a, warning: tr("Experimental MCP support. Built-in tools may run on the hub.") };
        }
        if (!host || a.remoteWorkspaces || a.unavailableReason) return a;
        return {
          ...a,
          warning: tr(
            "Works on {0} over SSH by following instructions: edits go through copies or the shell, and approvals can't tell reading from writing.",
            host,
          ),
        };
      }),
    [nodeAgents, host, nodeTarget],
  );
  const choice = resolvePrefs(usePrefs(nodeId ?? ""), agents);
  const agent = agents.find((a) => a.id === choice?.agent);
  const choose = (next: Partial<NewSessionPrefs>) => writePrefs(nodeId!, { ...choice!, ...next });

  // The text outlives a change of machine; attachments were uploaded to the old one and go with the composer.
  const [text, setText] = useState("");
  const [adding, setAdding] = useState(false);
  const [importing, setImporting] = useState(false);
  const [sessionKind, setSessionKind] = useState<"single" | "discussion">(
    kindHint === "discussion" ? "discussion" : "single",
  );
  const [discussionModes, setDiscussionModes] = useState<DiscussionModeInfo[]>([]);
  const [modesVersion, setModesVersion] = useState(0);
  const [modesReloadSeq, setModesReloadSeq] = useState(0);
  const [modesLoading, setModesLoading] = useState(false);
  const [selectedModeId, setSelectedModeId] = useState(modeHint ?? "");
  const [discussionDraft, setDiscussionDraft] = useState<DraftDiscussion | null>(null);
  const modesTargetRef = useRef("");
  const enabledAgentKey = agents
    .filter((a) => a.unavailableReason === "")
    .map((a) => a.id)
    .join(",");

  const validModes = useMemo(
    () => discussionModes.filter((info): info is DiscussionModeInfo & { mode: DiscussionMode } => info.error === "" && info.mode !== undefined),
    [discussionModes],
  );
  const selectedMode = useMemo(
    () => validModes.find((m) => m.mode.id === selectedModeId)?.mode ?? validModes[0]?.mode,
    [validModes, selectedModeId],
  );

  useEffect(() => {
    if (sessionKind !== "discussion") return;
    if (!nodeId || !workspace) {
      modesTargetRef.current = "";
      setDiscussionModes([]);
      setDiscussionDraft(null);
      return;
    }
    let cancelled = false;
    const target = `${nodeId}/${workspace.name}`;
    const switchedTarget = modesTargetRef.current !== target;
    modesTargetRef.current = target;
    if (switchedTarget) {
      setDiscussionModes([]);
      setDiscussionDraft(null);
    }
    setModesLoading(true);
    void attempt(tr("Couldn't load discussion modes"), () =>
      nodeApi(nodeId).sessions.listDiscussionModes({ workspace: workspace.name }),
    ).then((res) => {
      if (cancelled) return;
      setModesLoading(false);
      if (!res) {
        if (switchedTarget) {
          setDiscussionModes([]);
          setDiscussionDraft(null);
        }
        return;
      }
      setDiscussionModes(res.modes);
      setModesVersion((v) => v + 1);
    });
    return () => {
      cancelled = true;
    };
  }, [sessionKind, nodeId, workspace?.name, modesReloadSeq]);

  useEffect(() => {
    if (sessionKind !== "discussion" || !nodeId || !workspace) return;
    const onFocus = () => setModesReloadSeq((n) => n + 1);
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, [sessionKind, nodeId, workspace?.name]);

  useEffect(() => {
    if (!selectedMode) {
      setDiscussionDraft(null);
      return;
    }
    if (selectedMode.id !== selectedModeId) setSelectedModeId(selectedMode.id);
    setDiscussionDraft((prev) => {
      const enabledIds = new Set(enabledAgentKey ? enabledAgentKey.split(",") : []);
      const validRoleIds = new Set(selectedMode.roles.map((r) => r.id));
      if (
        prev &&
        prev.preset === selectedMode.id &&
        prev.participants.length >= 2 &&
        prev.participants.every((p) => p.agent && enabledIds.has(p.agent) && validRoleIds.has(p.role))
      ) {
        return prev;
      }
      return { ...defaultDiscussionForMode(selectedMode, agents), title: prev?.title ?? "" };
    });
  }, [selectedMode, nodeId, enabledAgentKey]);
  const skills = useWorkspaceSkills(nodeId, workspace?.name);
  const mergedCommands = useMemo(() => mergeSkillCommands(agent?.commands ?? [], skills), [agent?.commands, skills]);

  const recentSessions = useMemo(() => {
    const all: { nodeId: string; nodeTitle: string; wsTitle: string; session: Session; updatedMs: number }[] = [];
    for (const id of nodeOrder) {
      const n = nodes[id];
      if (!n) continue;
      for (const s of Object.values(n.sessions)) {
        if (s.archiveTime !== undefined) continue;
        all.push({
          nodeId: id,
          nodeTitle: n.node.title,
          wsTitle: n.workspaces[s.workspace]?.title ?? "",
          session: s,
          updatedMs: s.updateTime ? timestampMs(s.updateTime) : 0,
        });
      }
    }
    all.sort((a, b) => {
      const aBusy = a.session.state === SessionState.RUNNING || a.session.attention ? 1 : 0;
      const bBusy = b.session.state === SessionState.RUNNING || b.session.attention ? 1 : 0;
      if (aBusy !== bBusy) return bBusy - aBusy;
      return b.updatedMs - a.updatedMs;
    });
    return all.slice(0, 3);
  }, [nodes, nodeOrder]);

  const start = async (text: string, attachments: UploadedAttachment[]) => {
    if (!nodeId || !workspace) return false;
    if (sessionKind === "discussion") {
      if (!discussionDraft) return false;
      const res = await attempt(tr("Couldn't create the discussion room"), () =>
        nodeApi(nodeId).sessions.createSession({
          workspace: workspace.name,
          agent: DISCUSSION_AGENT_ID,
          title: discussionDraft.title.trim(),
          text,
          attachments: attachments.map((a) => a.id),
          worktreePath,
          discussion: toDiscussionConfig(discussionDraft),
        }),
      );
      if (!res) return false;
      putSession(nodeId, res.session!);
      if (onCreated) onCreated(nodeId, res.session!.name);
      else void navigate({ to: "/s/$node/$session", params: { node: nodeId, session: sessionIdOf(res.session!.name) } });
      return true;
    }
    if (!choice) return false;
    const res = await attempt(tr("Couldn't create the session"), () =>
      nodeApi(nodeId).sessions.createSession({
        workspace: workspace.name,
        ...choice,
        text,
        attachments: attachments.map((a) => a.id),
        worktreePath,
      }),
    );
    if (!res) return false;
    // The session view finds it in the store at once, instead of after its created event comes by.
    putSession(nodeId, res.session!);
    if (onCreated) onCreated(nodeId, res.session!.name);
    else void navigate({ to: "/s/$node/$session", params: { node: nodeId, session: sessionIdOf(res.session!.name) } });
    return true;
  };

  /** Opens a plain shell terminal in the selected workspace. */
  const openTerminal = async () => {
    if (!nodeId || !workspace) return;
    const res = await attempt(tr("Couldn't open a terminal"), () => nodeApi(nodeId).terminals.createTerminal({ workspace: workspace.name }));
    if (res) void navigate({ to: "/t/$node/$terminal", params: { node: nodeId, terminal: res.terminal!.name.slice("terminals/".length) } });
  };

  /** Runs the agent's own CLI in a terminal instead of a structured session. */
  const openNative = async (agentId: string) => {
    if (!nodeId || !workspace) return;
    const res = await attempt(tr("Couldn't open a terminal"), () => nodeApi(nodeId).terminals.createTerminal({ workspace: workspace.name, agent: agentId }));
    if (res) void navigate({ to: "/t/$node/$terminal", params: { node: nodeId, terminal: res.terminal!.name.slice("terminals/".length) } });
  };

  const discussionError =
    !selectedMode || !discussionDraft
      ? modesLoading
        ? tr("Loading discussion modes…")
        : tr("No discussion modes available")
      : validateDiscussionParticipants(selectedMode, discussionDraft.participants);
  const discussionReady = Boolean(node && workspace && selectedMode && discussionDraft) && discussionError === null;
  const ready = sessionKind === "discussion" ? discussionReady : Boolean(node && workspace && agent);
  const hint = !node
    ? tr("Waiting for the machine to come online…")
    : workspaces.length === 0
      ? tr("Add a workspace to this machine first")
      : sessionKind === "discussion"
        ? discussionError ?? tr("Enter a discussion topic to start \"{0}\"…", selectedMode!.title)
        : !agent
          ? tr("No agents available on this machine")
          : tr("Describe your task to {0}… (# cross-machine delegation · @ files · / commands and Skills)", agent.title);

  const sidebarAway = pane.atTopLeft && (isMobile || !sidebarOpen);
  const titleBar = hasCustomTitleBar();
  const drag = titleBar && pane.atTop;
  return (
    <div ref={setPage} className="flex min-h-0 min-w-0 flex-1 flex-col bg-background">
      {/* Unified Codex Desktop topbar */}
      <header
        data-drag-region={drag ? "" : undefined}
        onMouseDown={drag ? onDesktopDragMouseDown : undefined}
        className={cn(
          "glass-header hairline-b @container/header flex h-(--workspace-topbar-height) shrink-0 items-center gap-2 border-divider border-b px-3 sm:px-4",
          titleBar && sidebarAway && "titlebar-inset-start",
          titleBar && pane.atTopRight && "titlebar-inset-end",
        )}
      >
        {sidebarAway && <SidebarTrigger className="size-7 text-muted-foreground hover:text-foreground" />}
        <div className="flex min-w-0 flex-1 items-center gap-1.5 text-sm">
          <FolderIcon className="size-3.5 shrink-0 text-muted-foreground" />
          <span className="truncate font-medium text-foreground">{workspace?.title ?? tr("New session")}</span>
          {node && (
            <span className={cn("hidden truncate text-muted-foreground text-xs", embedded ? "@lg/header:inline" : "sm:inline")}>
              · {node.node.title}
            </span>
          )}
        </div>
        {!embedded && !isMobile && <IdeButton nodeId={nodeId} workspace={workspace?.name} />}
        {!embedded && node && (
          <div className="flex shrink-0 items-center gap-1">
            <Hint label={tr("Find existing sessions")} side="bottom">
              <Button variant="ghost" size="chip" aria-label={tr("Find existing sessions")} className="text-muted-foreground hover:text-foreground" onClick={() => setImporting(true)}>
                <DownloadIcon />
                <span className="hidden sm:inline">{tr("Find existing sessions")}</span>
              </Button>
            </Hint>
            {workspace && (
              <Hint label={tr("Open a terminal in the current workspace")} side="bottom">
                <Button variant="ghost" size="chip" className="text-muted-foreground hover:text-foreground" onClick={() => void openTerminal()}>
                  <SquareTerminalIcon />
                  <span className="hidden sm:inline">{tr("Terminal")}</span>
                </Button>
              </Hint>
            )}
          </div>
        )}
        <SplitPaneMenu />
      </header>

      <div
        className={cn(
          "chat-lane flex min-h-0 flex-1 flex-col overflow-y-auto pb-10 before:block before:shrink-0 before:content-['']",
          embedded ? "before:basis-[max(1rem,calc(30%-5rem))]" : "before:basis-[max(2rem,calc(38%-6rem))]",
        )}
      >
        <div className="chat-content">
          {/* Clean Codex App centerpiece */}
          <div className={cn("flex flex-col items-center text-center", embedded ? "mb-5 gap-2" : "mb-7 gap-3")}>
            {!embedded && (
              <div className="flex size-10 items-center justify-center rounded-2xl border border-border/80 bg-card shadow-xs">
                <img src="/favicon.svg" alt="" className="size-6" />
              </div>
            )}
            <h1 className={cn("font-medium text-foreground tracking-tight", embedded ? "text-xl" : "text-[26px] sm:text-[30px] sm:leading-tight")}>
              {greeting()}
            </h1>
            {/* Inline subtle workspace target selector */}
            <div className="inline-flex max-w-full flex-wrap items-center justify-center gap-0.5 rounded-full border border-border/75 bg-card/70 px-1.5 py-0.5 text-xs">
              <Chip
                icon={<ServerIcon />}
                label={tr("Choose machine")}
                value={machine?.key}
                options={groups.map((m) => ({ id: m.key, title: m.label }))}
                onChange={(id) => {
                  setNodeChoice(id);
                  setWorkspaceChoice(undefined);
                  setWorktreePath("");
                }}
              />
              <span aria-hidden className="text-muted-foreground/40">/</span>
              <Chip
                icon={<FolderIcon />}
                label={tr("Choose workspace")}
                value={selected?.key}
                options={workspaces.map((w) => ({ id: w.key, title: w.workspace.title + (w.mode === "hub" ? " · " + tr("Runs on hub") : "") }))}
                onChange={(w) => {
                  setWorkspaceChoice(w);
                  setWorktreePath("");
                }}
              />
              {node && (
                <Hint label={tr("Add a new workspace directory")}>
                  <Button
                    variant="ghost"
                    size="icon-xs"
                    aria-label={tr("Add workspace")}
                    className="size-6 rounded-full text-muted-foreground hover:text-foreground"
                    onClick={() => setAdding(true)}
                  >
                    <PlusIcon className="size-3" />
                  </Button>
                </Hint>
              )}
            </div>
            {worktreePath && (
              <div
                className="inline-flex max-w-full items-center gap-1.5 rounded-full border border-primary/30 bg-primary/8 px-2.5 py-1 text-xs text-foreground"
                title={worktreePath}
              >
                <GitBranchIcon className="size-3.5 shrink-0 text-primary" />
                <span className="shrink-0 text-muted-foreground">{tr("Will create in a worktree:")}</span>
                <span className="min-w-0 max-w-[min(28rem,65vw)] truncate font-mono text-[11px]">{worktreePath}</span>
                <button
                  type="button"
                  aria-label={tr("Don't use a worktree")}
                  onClick={() => setWorktreePath("")}
                  className="-me-1 flex size-4 shrink-0 cursor-pointer items-center justify-center rounded-full text-muted-foreground hover:bg-accent hover:text-foreground"
                >
                  <XIcon className="size-3" />
                </button>
              </div>
            )}
            {/* Mode switch: Single Agent vs Discussion Room */}
            <div className="inline-flex items-center gap-1 rounded-full border border-border/80 bg-card/70 p-0.5 text-xs">
              <button
                type="button"
                onClick={() => setSessionKind("single")}
                className={cn(
                  "inline-flex cursor-pointer items-center gap-1.5 rounded-full px-3 py-1 transition-colors",
                  sessionKind === "single"
                    ? "bg-background font-medium text-foreground shadow-xs"
                    : "text-muted-foreground hover:text-foreground",
                )}
              >
                <MessageSquareIcon className="size-3.5" />
                <span>{tr("Single agent")}</span>
              </button>
              <button
                type="button"
                onClick={() => setSessionKind("discussion")}
                className={cn(
                  "inline-flex cursor-pointer items-center gap-1.5 rounded-full px-3 py-1 transition-colors",
                  sessionKind === "discussion"
                    ? "bg-clay/15 font-medium text-clay shadow-xs"
                    : "text-muted-foreground hover:text-foreground",
                )}
              >
                <UsersIcon className="size-3.5" />
                <span>{tr("Discussion room")}</span>
              </button>
            </div>
          </div>

          {sessionKind === "discussion" && (
            <DiscussionSetup
              nodeId={nodeId}
              workspace={workspace?.name}
              agents={agents}
              modes={discussionModes}
              modesVersion={modesVersion}
              loading={modesLoading}
              selectedMode={selectedMode}
              value={discussionDraft}
              onSelectMode={(m) => setSelectedModeId(m.id)}
              onChange={setDiscussionDraft}
              onModesChanged={() => setModesReloadSeq((n) => n + 1)}
            />
          )}

          <Composer
            key={`${nodeId ?? "none"}:${sessionKind}`}
            text={text}
            onTextChange={setText}
            placeholder={hint}
            running={false}
            disabled={!ready}
            uploadNodeId={ready ? nodeId : undefined}
            onSend={start}
            paneId={paneId}
            menu={nodeId && workspace && ready ? { nodeId, workspace: workspace.name, commands: sessionKind === "discussion" ? [] : mergedCommands } : undefined}
            footer={
              sessionKind === "discussion" ? (
                selectedMode &&
                discussionDraft && (
                  <span className="inline-flex items-center gap-1.5 rounded-full border border-clay/30 bg-clay/10 px-2.5 py-0.5 text-[11px] text-clay">
                    <UsersIcon className="size-3" />
                    <span>{trx("{0} · {1} {2} · at most {3} rounds", selectedMode.title, discussionDraft.participants.length, modeHasEditableRole(selectedMode) ? tr("Participants (can write)") : tr("Read-only participants"), discussionDraft.maxRounds)}</span>
                  </span>
                )
              ) : (
                nodeId &&
                choice &&
                agent && (
                  <>
                    <ModelPicker
                      nodeId={nodeId}
                      agents={agents}
                      value={choice}
                      paneId={paneId}
                      onOpenNativeCli={workspace ? (a) => void openNative(a.id) : undefined}
                      onChange={(next) => {
                        const switched = agents.find((a) => a.id === next.agent)!;
                        choose(next.agent === choice.agent ? next : { ...next, mode: switched.defaultMode, plan: false });
                      }}
                    />
                    <ModeMenu agent={agent} value={choice.mode} onChange={(mode) => choose({ mode })} paneId={paneId} />
                    <PlanToggle agent={agent} value={choice.plan} onChange={(plan) => choose({ plan })} />
                  </>
                )
              )
            }
          />

          {!embedded && (
            <p className="mt-3 text-center text-[11px] text-muted-foreground/70">
              <kbd className="rounded bg-accent px-1 py-0.5 font-mono text-[10px]">#</kbd>{" "}{tr("Cross-machine delegation ·")}{" "}<kbd className="rounded bg-accent px-1 py-0.5 font-mono text-[10px]">@</kbd>{" "}{tr("File references ·")}{" "}<kbd className="rounded bg-accent px-1 py-0.5 font-mono text-[10px]">/</kbd>{" "}{tr("Commands and Skills ·")}{" "}<kbd className="rounded bg-accent px-1 py-0.5 font-mono text-[10px]">{paletteKeys}</kbd>{" "}{tr("Command palette")}</p>
          )}

          {/* Clean recent sessions quick-resume strip */}
          {!embedded && recentSessions.length > 0 && (
            <div className="mt-9">
              <div className="mb-2 flex items-center justify-between px-1">
                <span className="font-medium text-xs text-muted-foreground">{tr("Recent sessions")}</span>
              </div>
              <div className="grid grid-cols-1 gap-2 sm:grid-cols-3">
                {recentSessions.map(({ nodeId: nid, nodeTitle, wsTitle, session: s, updatedMs }) => {
                  const busy = s.state === SessionState.RUNNING;
                  return (
                    <Link
                      key={`${nid}/${s.name}`}
                      to="/s/$node/$session"
                      params={{ node: nid, session: sessionIdOf(s.name) }}
                      className="surface-card group flex flex-col gap-1.5 rounded-card p-3 transition-all hover:border-border-strong hover:bg-card"
                    >
                      <div className="flex items-center gap-2">
                        <AgentIcon agent={s.agent} className="size-4 shrink-0" />
                        <span className="min-w-0 flex-1 truncate font-medium text-[13px] text-foreground">{s.title}</span>
                        {s.attention ? (
                          <span className="size-1.5 shrink-0 rounded-full bg-warning" />
                        ) : busy ? (
                          <span className="size-1.5 shrink-0 rounded-full bg-clay status-pulse" />
                        ) : (
                          <ArrowUpRightIcon className="size-3.5 shrink-0 text-muted-foreground/50 opacity-0 transition-opacity group-hover:opacity-100" />
                        )}
                      </div>
                      <div className="flex items-center justify-between gap-2 text-[11px] text-muted-foreground">
                        <span className="min-w-0 truncate">
                          {wsTitle || nodeTitle}
                          {wsTitle ? ` · ${nodeTitle}` : ""}
                        </span>
                        {updatedMs > 0 && <span className="shrink-0 tabular-nums opacity-75">{shortAgo(updatedMs)}</span>}
                      </div>
                    </Link>
                  );
                })}
              </div>
            </div>
          )}
        </div>
      </div>
      {node && nodeId && (
        <WorkspaceDialog
          nodeId={machine?.nodeId ?? nodeId}
          initialMachine={machine?.key}
          open={adding}
          onOpenChange={setAdding}
          onCreated={(w, runner, key) => {
            setNodeChoice(key);
            setWorkspaceChoice(runner + "/" + w);
            setWorktreePath("");
          }}
        />
      )}
      {node && nodeId && (
        <ImportNativeDialog
          open={importing}
          onOpenChange={setImporting}
          nodeId={nodeId}
          workspaceName={workspace?.name ?? ""}
          onOpened={onCreated}
        />
      )}
    </div>
  );
}

/** Subtle capsule selector for machine or workspace. */
function Chip({
  icon,
  label,
  value,
  options,
  onChange,
}: {
  icon: ReactNode;
  label: string;
  value: string | undefined;
  options: { id: string; title: string }[];
  onChange: (id: string) => void;
}) {
  const current = options.find((o) => o.id === value);
  return (
    <Menu>
      <MenuTrigger
        render={
          <Button
            variant="ghost"
            size="chip"
            className="h-6 min-w-0 rounded-full px-2 text-foreground/85 text-xs hover:text-foreground"
            disabled={options.length === 0}
            aria-label={label}
          />
        }
      >
        {icon}
        <span className="max-w-44 truncate">{current?.title ?? label}</span>
        <ChevronDownIcon className="size-3 text-muted-foreground" />
      </MenuTrigger>
      <MenuPopup align="start" className="*:max-h-[min(20rem,var(--available-height))]">
        <MenuRadioGroup value={value ?? ""} onValueChange={(id: string) => onChange(id)}>
          {options.map((o) => (
            <MenuRadioItem key={o.id} value={o.id}>
              {o.title}
            </MenuRadioItem>
          ))}
        </MenuRadioGroup>
      </MenuPopup>
    </Menu>
  );
}
