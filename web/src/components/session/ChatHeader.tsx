// Layout follows t3code (MIT License, see web/LICENSE-t3code):
// apps/web/src/components/chat/ChatHeader.tsx. The header keeps to where the
// conversation is: its place, its title opening its menu (search, split view,
// handoff and the session's actions, as t3code's thread menu has "Find in
// thread"), its status and the editor. The panes live on the work rail.

import { Link } from "@tanstack/react-router";
import {
  ChevronDownIcon,
  Columns2Icon,
  CornerUpLeftIcon,
  RadioIcon,
  GitBranchIcon,
  GitForkIcon,
  SearchIcon,
  ServerIcon,
  SparklesIcon,
  SquarePenIcon,
  XIcon,
} from "lucide-react";
import { useMemo, useRef, useState } from "react";

import { NodeState } from "@tether/proto/hub/v1/node";
import type { Session } from "@tether/proto/node/v1/session";
import type { Workspace } from "@tether/proto/node/v1/workspace";

import { RemoteHostChip, remoteHost } from "~/components/RemoteHost";

import { useStartSession } from "~/components/AppSidebar";
import { AgentIcon } from "~/components/AgentIcon";
import { IdeButton } from "~/components/ide/IdeButton";
import { GitChangesChip, PaneAreaToggle, PaneMenu } from "~/components/panes/PaneToggle";
import { StatusPill, useSessionStatus, useTurnElapsed } from "~/components/SessionBits";
import { splitCandidates } from "~/components/sidebar/model";
import { OpenInButton } from "~/components/session/OpenInButton";
import { renameSession, SessionActionItems, useSessionActions } from "~/components/session/SessionActions";
import { SplitPaneMenu, useSplitPane } from "~/components/session/SplitStage";
import { Button } from "~/components/ui/button";
import { Hint } from "~/components/ui/hint";
import { Kbd } from "~/components/ui/kbd";
import {
  Menu,
  MenuItem,
  MenuPopup,
  MenuSeparator,
  MenuShortcut,
  MenuSub,
  MenuSubPopup,
  MenuSubTrigger,
  MenuTrigger,
} from "~/components/ui/menu";
import { SidebarTrigger, useSidebar } from "~/components/ui/sidebar";
import { hasCustomTitleBar, onDesktopDragMouseDown } from "~/lib/desktop";
import { isDiscussionSession } from "~/lib/discussion";
import { keysLabel, keysOf } from "~/lib/keybindings";
import { cn, isComposing } from "~/lib/utils";
import { useLayout, usePaneViewOf } from "~/state/panes";
import { sessionKeysInTree, splitSession, useSplitSession } from "~/state/split";
import { sessionIdOf, useAppStore, type NodeData } from "~/state/store";
import { tr, trx } from "~/lib/i18n";
import { nodeApi } from "~/rpc/client";
import { putSession } from "~/state/sync";
import { attempt } from "~/state/toast";

const crumbChip =
  "inline-flex shrink-0 items-center gap-1 rounded-full border border-border/80 bg-card/80 px-2 py-0.5 text-[11px] text-muted-foreground";

export function ChatHeader(props: {
  nodeId: string;
  node: NodeData;
  session: Session;
  workspace: Workspace;
  scope: string;
  onHandoff: () => void;
  onSearch: () => void;
}) {
  const { nodeId, node, session, workspace, scope, onHandoff, onSearch } = props;
  const cloud = !!session.codexCloudThreadId;
  const pane = useSplitPane();
  const status = useSessionStatus(nodeId, session);
  const elapsed = useTurnElapsed(session.turnStartTime, node.node.state === NodeState.ONLINE && status === "working");
  const { open: sidebarOpen, isMobile } = useSidebar();
  const layout = useLayout(scope);
  const { away, launcher, mode } = usePaneViewOf(scope);
  const areaShown = (layout.columns.length > 0 || launcher) && !away;
  // While the panel is docked beside the chat, its own rightmost column header holds the toggle button.
  const showHeaderToggle = !(areaShown && mode === "columns");
  const startSession = useStartSession();
  const parentSessionId = session.parent?.session ? sessionIdOf(session.parent.session) : "";
  const parentNodeId = session.parent?.nodeId || nodeId;
  // On desktop with a custom title bar, only headers along the top edge drag; inset only window corners.
  const titleBar = hasCustomTitleBar();
  const drag = titleBar && pane.atTop;
  // With the sidebar away its toggle and "new session" come here on the top-left pane.
  const sidebarAway = pane.atTopLeft && (isMobile || !sidebarOpen);

  return (
    <header
      data-drag-region={drag ? "" : undefined}
      onMouseDown={drag ? onDesktopDragMouseDown : undefined}
      className={cn(
        "glass-header hairline-b @container/header flex h-(--workspace-topbar-height) shrink-0 items-center gap-2 border-divider border-b px-3",
        titleBar && sidebarAway && "titlebar-inset-start",
        titleBar && pane.atTopRight && showHeaderToggle && "titlebar-inset-end",
      )}
    >
      {sidebarAway && (
        <div className="-ms-1 flex shrink-0 items-center">
          <Hint label={<HintKeys text={tr("Expand sidebar")} keys={keysOf("sidebar.toggle")} />} side="bottom">
            <SidebarTrigger className="size-7 text-muted-foreground hover:text-foreground" />
          </Hint>
          {!isMobile && (
            <Hint label={<HintKeys text={tr("New session")} keys={keysOf("session.new")} />} side="bottom">
              <Button variant="ghost" size="icon-xs" aria-label={tr("New session")} className="size-7 text-muted-foreground hover:text-foreground" onClick={startSession}>
                <SquarePenIcon className="size-4" />
              </Button>
            </Hint>
          )}
        </div>
      )}
      <ol className="flex min-w-0 flex-1 items-center gap-1.5 text-sm" aria-label={tr("Session location")}>
        <li className="hidden min-w-0 shrink items-center gap-1.5 text-muted-foreground @2xl/header:flex">
          <ServerIcon className="size-3.5 shrink-0 opacity-80" />
          <span className="truncate">{node.node.title}</span>
        </li>
        <li className="hidden text-muted-foreground/45 @2xl/header:block" aria-hidden>
          /
        </li>
        <li className="hidden min-w-0 shrink @lg/header:flex">
          <Hint label={tr("New session in this workspace")} side="bottom">
            <Link
              to="/"
              search={{ node: nodeId, workspace: session.workspace }}
              className="truncate rounded-md px-1 py-0.5 text-muted-foreground outline-none transition-colors hover:bg-accent hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring"
            >
              {workspace.title}
            </Link>
          </Hint>
          {!cloud && <RemoteHostChip workspace={workspace} className="ms-1 self-center" />}
        </li>
        <li className="hidden text-muted-foreground/45 @lg/header:block" aria-hidden>
          /
        </li>
        {parentSessionId && (
          <li className="flex shrink-0 items-center">
            <Hint label={tr("Back to parent session")} side="bottom">
              <Link
                to="/s/$node/$session"
                params={{ node: parentNodeId, session: parentSessionId }}
                className={cn(crumbChip, "text-xs transition-colors hover:bg-accent hover:text-foreground")}
              >
                <CornerUpLeftIcon className="size-3 shrink-0" />
                <span>{tr("Parent session")}</span>
              </Link>
            </Hint>
          </li>
        )}
        <li className="flex min-w-10 flex-1 items-center gap-2">
          <TitleMenu nodeId={nodeId} session={session} onHandoff={onHandoff} onSearch={onSearch} />
          {isDiscussionSession(session) && session.discussion && (
            <span className={cn(crumbChip, "hidden border-clay/30 bg-clay/10 text-clay @2xl/header:inline-flex")}>
              <span>{trx("{0} · {1} people", session.discussion.modeSnapshot!.title, session.discussion.participants.length)}</span>
            </span>
          )}
          {session.forkedFrom && (
            <Hint label={tr("View the fork's source session{0}", session.forkedAtTurn > 0 ? tr(" (turn {0})", session.forkedAtTurn) : "")} side="bottom">
              <Link
                to="/s/$node/$session"
                params={{ node: nodeId, session: sessionIdOf(session.forkedFrom) }}
                className={cn(crumbChip, "hidden transition-colors hover:bg-accent hover:text-foreground @3xl/header:inline-flex")}
              >
                <GitForkIcon className="size-3 shrink-0 text-clay" />
                <span>{session.forkedAtTurn > 0 ? tr("Forked from turn {0}", session.forkedAtTurn) : tr("Fork session")}</span>
              </Link>
            </Hint>
          )}
          {session.worktreeBranch && (
            <span
              title={session.worktreePath ? `Git Worktree: ${session.worktreePath}` : session.worktreeBranch}
              className={cn(crumbChip, "hidden max-w-44 font-mono @3xl/header:inline-flex")}
            >
              <GitBranchIcon className="size-3 shrink-0 text-clay" />
              <span className="truncate">{session.worktreeBranch}</span>
            </span>
          )}
        </li>
      </ol>
      <div className="flex shrink-0 items-center gap-1.5">
        {status && (
          <StatusPill
            status={status}
            label={status === "working" && elapsed ? tr("Working {0}", elapsed) : undefined}
            className={status === "working" && elapsed ? "tabular-nums" : undefined}
          />
        )}
        {!cloud && <div className={cn("contents", pane.isMulti && "hidden @md/header:contents")}>
          <GitChangesChip scope={scope} nodeId={nodeId} workspace={session.workspace} worktree={session.worktreePath} />
          <PaneMenu scope={scope} />
        </div>}
        {!cloud && <div className={cn("contents", pane.isMulti && "hidden @lg/header:contents")}>
          {!remoteHost(workspace) && <OpenInButton nodeId={nodeId} node={node} workspace={workspace} scope={scope} root={session.worktreePath || workspace.path} />}
          {!isMobile && <IdeButton nodeId={nodeId} workspace={session.workspace} session={session.name} />}
        </div>}
        {!cloud && showHeaderToggle && <PaneAreaToggle scope={scope} nodeId={nodeId} session={session} expanded={areaShown} />}
        <SplitPaneMenu />
      </div>
    </header>
  );
}

function HintKeys({ text, keys }: { text: string; keys: string }) {
  return (
    <span className="flex items-center gap-2">
      {text} <Kbd keys={keys} />
    </span>
  );
}

/**
 * The session's title, opening its menu: what the view can do with it first
 * (search, a split view beside another), then the session's actions; renaming
 * edits the title in place.
 */
function TitleMenu(props: {
  nodeId: string;
  session: Session;
  onHandoff: () => void;
  onSearch: () => void;
}) {
  const { nodeId, session, onHandoff, onSearch } = props;
  const pane = useSplitPane();
  const [renaming, setRenaming] = useState(false);
  // Closing the menu gives focus back to the title, unless it closed for the rename field, which takes it.
  const renamePicked = useRef(false);
  // Opening this session beside itself shows nothing: the split view picks another one here.
  const actions = useSessionActions(nodeId, session, {
    onRename: () => {
      renamePicked.current = true;
      setRenaming(true);
    },
    onHandoff,
  }).filter((a) => a.id !== "split-open");
  const remote = session.claudeRemoteControl;
  const [changingRemote, setChangingRemote] = useState(false);
  const toggleRemote = async () => {
    setChangingRemote(true);
    const result = await attempt(tr("Couldn't change Claude Remote Control"), () =>
      nodeApi(nodeId).sessions.setClaudeRemoteControl({ session: session.name, enabled: !remote?.enabled }),
    );
    setChangingRemote(false);
    if (result?.session) putSession(nodeId, result.session);
  };

  const rename = (title: string) => {
    renamePicked.current = false;
    setRenaming(false);
    renameSession(nodeId, session, title);
  };

  if (renaming) {
    return (
      <input
        autoFocus
        aria-label={tr("Session title")}
        defaultValue={session.title}
        onFocus={(e) => e.currentTarget.select()}
        onBlur={(e) => rename(e.currentTarget.value.trim())}
        onKeyDown={(e) => {
          if (isComposing(e.nativeEvent) || (e.key !== "Enter" && e.key !== "Escape")) return;
          if (e.key === "Escape") {
            // Esc ends the rename only, not the turn or a sheet around the header.
            e.stopPropagation();
            e.currentTarget.value = session.title;
          }
          e.currentTarget.blur();
        }}
        className="min-w-0 flex-1 rounded-sm bg-transparent px-1 font-medium text-foreground text-sm outline-none ring-1 ring-ring/50 ring-inset focus:ring-ring"
      />
    );
  }
  return (
    <Menu>
      <MenuTrigger
        className="group/title inline-flex min-w-0 max-w-full cursor-pointer items-center gap-1 rounded-md px-1 py-0.5 text-left outline-none transition-colors hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring data-popup-open:bg-accent"
        aria-label={tr("Actions for {0}", session.title)}
      >
        {session.titleGenerating && (
          <SparklesIcon className="size-3.5 shrink-0 animate-pulse text-primary" aria-label={tr("Generating a title")} />
        )}
        <h2 className={cn("min-w-0 truncate font-medium text-foreground", session.titleGenerating && "animate-pulse opacity-80")}>
          {session.title}
        </h2>
        <ChevronDownIcon className="size-3.5 shrink-0 text-muted-foreground/70 transition-colors group-hover/title:text-foreground group-data-popup-open/title:text-foreground" />
      </MenuTrigger>
      <MenuPopup align="start" finalFocus={() => !renamePicked.current} className="w-60">
        <MenuItem onClick={onSearch}>
          <SearchIcon />{tr("Search in session")}<MenuShortcut>{keysLabel(keysOf("session.search"))}</MenuShortcut>
        </MenuItem>
        {!pane.singleOnly && <SplitMenu />}
        {session.agent === "claude" && !session.archiveTime && !session.readOnly && (
          <MenuItem disabled={changingRemote || remote?.pending} onClick={() => void toggleRemote()}>
            <RadioIcon />{remote?.enabled ? tr("Turn off Claude Remote Control") : tr("Turn on Claude Remote Control")}
          </MenuItem>
        )}
        <MenuSeparator />
        <SessionActionItems actions={actions} />
      </MenuPopup>
    </Menu>
  );
}

/** Another session to open beside this pane, most recently active first, or close this pane. */
function SplitMenu() {
  const pane = useSplitPane();
  const splitRoot = useSplitSession((s) => s.root);
  const allNodes = useAppStore((s) => s.nodes);
  const nodeOrder = useAppStore((s) => s.nodeOrder);
  const candidates = useMemo(
    () => splitCandidates(allNodes, nodeOrder, sessionKeysInTree(splitRoot)),
    [allNodes, nodeOrder, splitRoot],
  );

  return (
    <MenuSub>
      <MenuSubTrigger>
        <Columns2Icon />
        {pane.isMulti ? tr("Compare side by side") : tr("Compare side by side with another session")}
      </MenuSubTrigger>
      <MenuSubPopup className="max-h-72 w-64">
        {pane.canClose && (
          <>
            <MenuItem onClick={pane.closePane}>
              <XIcon />{tr("Close current pane")}</MenuItem>
            <MenuSeparator />
          </>
        )}
        {candidates.length === 0 ? (
          <MenuItem disabled>{tr("No other active sessions to compare with")}</MenuItem>
        ) : (
          candidates.map(({ nodeId: cid, session: s }) => (
            <MenuItem
              key={`${cid}/${s.name}`}
              disabled={!pane.canSplitRight}
              onClick={() => splitSession.split(pane.paneId, "row", { content: { kind: "session", nodeId: cid, sessionName: s.name } })}
            >
              <AgentIcon agent={s.agent} className="size-3.5 shrink-0" />
              <span className="min-w-0 flex-1 truncate">{s.title}</span>
              <span className="shrink-0 text-[10px] text-muted-foreground">{allNodes[cid]!.node.title}</span>
            </MenuItem>
          ))
        )}
      </MenuSubPopup>
    </MenuSub>
  );
}
