// Folder header follows t3code (MIT License, see web/LICENSE-t3code):
// apps/web/src/components/sidebar/SidebarProjectFolderHeader.tsx.

import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { BookOpenIcon, ChevronDownIcon, CodeXmlIcon, CopyIcon, DownloadIcon, FolderIcon, ListChecksIcon, PlusIcon, SquarePenIcon, SquareTerminalIcon, Trash2Icon } from "lucide-react";
import { useMemo, useState, type ReactElement } from "react";

import { NodeState } from "@tether/proto/hub/v1/node";
import type { Session } from "@tether/proto/node/v1/session";
import type { Terminal } from "@tether/proto/node/v1/terminal";
import type { Workspace } from "@tether/proto/node/v1/workspace";

import { RemoteHostChip, remoteHost, workspaceLocation } from "~/components/RemoteHost";
import { AggregateDot } from "~/components/SessionBits";
import { KnowledgeDialog } from "~/components/panes/knowledge/KnowledgePane";
import { ImportNativeDialog } from "~/components/session/ImportNativeDialog";
import { copyText } from "~/components/session/SessionActions";
import { ScriptDialog } from "~/components/session/ScriptDialog";
import { Button } from "~/components/ui/button";
import { confirm } from "~/components/ui/confirm";
import { ContextMenu, ContextMenuItem, ContextMenuPopup, ContextMenuSeparator, ContextMenuTrigger } from "~/components/ui/context-menu";
import { Hint } from "~/components/ui/hint";
import { editorOf, openIn, useCanOpenIn } from "~/lib/openIn";
import { isUnseenCompletion, useSeenRevision } from "~/lib/seen";
import { getSetting, useSetting } from "~/lib/settings";
import { cn } from "~/lib/utils";
import { nodeApi } from "~/rpc/client";
import { panes } from "~/state/panes";
import { sessionIdOf, timelineKey, useAppStore, useNode } from "~/state/store";
import { attempt } from "~/state/toast";

import { compactSessions, aggregateStatus, collectSubtreePlaced, sessionKey, subtreeStats, type DelegationIndex, type Placed } from "./model";
import { SessionRow } from "./SessionRow";
import { TerminalRow } from "./TerminalRow";
import { folderKey, sidebarView, useSidebarView } from "./view";
import { tr, trx } from "~/lib/i18n";

/** A workspace with its sessions (nested delegation trees) and agent terminals. */
export function WorkspaceFolder(props: {
  nodeId: string;
  workspace: Workspace;
  sessions: Session[];
  terminals: Terminal[];
  delegation: DelegationIndex;
  /** Sessions are filtered by a search: show every one. */
  searching: boolean;
}) {
  const { nodeId, workspace, sessions, terminals, delegation, searching } = props;
  const navigate = useNavigate();
  const online = useNode(nodeId)!.node.state === NodeState.ONLINE;
  const seenRev = useSeenRevision();
  const key = folderKey(nodeId, workspace.name);
  const collapsed = useSidebarView((s) => s.folded[key] ?? false);
  const all = useSidebarView((s) => s.more[key] ?? false);
  const compact = compactSessions(nodeId, sessions, delegation);
  const shown = searching || all ? sessions : compact;
  const open = searching || !collapsed;
  const agg = useMemo(() => {
    void seenRev;
    if (open || !online) return undefined;
    return aggregateStatus(
      collectSubtreePlaced(sessions.map((session) => ({ nodeId, session })), delegation),
      isUnseenCompletion,
    );
  }, [open, online, nodeId, sessions, delegation, seenRev]);

  const openTerminal = async () => {
    const res = await attempt(tr("Couldn't open a terminal"), () => nodeApi(nodeId).terminals.createTerminal({ workspace: workspace.name }));
    if (res) void navigate({ to: "/t/$node/$terminal", params: { node: nodeId, terminal: res.terminal!.name.slice("terminals/".length) } });
  };

  return (
    <li className="group/workspace-folder relative list-none">
      <WorkspaceMenu nodeId={nodeId} workspace={workspace} sessions={sessions} onOpenTerminal={() => void openTerminal()}>
        <button
          type="button"
          aria-expanded={open}
          onClick={() => sidebarView.toggleFolded(key)}
          title={workspaceLocation(workspace)}
          className="flex h-8 w-full cursor-pointer items-center gap-2 rounded-lg px-(--sidebar-row-content-inset) text-left outline-none transition-colors hover:bg-sidebar-accent focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
        >
          <FolderIcon className="size-3.5 shrink-0 text-sidebar-muted-foreground" />
          <span
            className={cn(
              "min-w-0 flex-1 truncate font-medium text-[13px]",
              online ? "text-sidebar-foreground/90" : "text-sidebar-muted-foreground",
            )}
          >
            {workspace.title}
          </span>
          <RemoteHostChip workspace={workspace} className="max-w-24" />
          {agg && (
            <AggregateDot
              kind={agg}
              className="group-focus-within/workspace-folder:invisible group-hover/workspace-folder:invisible pointer-coarse:invisible"
            />
          )}
          <span className="text-sidebar-muted-foreground text-xs tabular-nums group-focus-within/workspace-folder:invisible group-hover/workspace-folder:invisible pointer-coarse:invisible">
            {sessions.length || ""}
          </span>
          <ChevronDownIcon className={cn("size-3 shrink-0 text-sidebar-muted-foreground transition-transform", !open && "-rotate-90")} />
        </button>
      </WorkspaceMenu>
      <span className="absolute top-1 right-6 flex items-center gap-0.5 opacity-0 focus-within:opacity-100 group-hover/workspace-folder:opacity-100 pointer-coarse:opacity-100">
        <Hint label={tr("Open terminal")}>
          <Button
            variant="ghost"
            size="icon-xs"
            aria-label={tr("Open a terminal in {0}", workspace.title)}
            onClick={() => void openTerminal()}
          >
            <SquareTerminalIcon />
          </Button>
        </Hint>
        <Hint label={tr("New session")}>
          <Button
            variant="ghost"
            size="icon-xs"
            render={<Link to="/" search={{ node: nodeId, workspace: workspace.name }} />}
            aria-label={tr("New session in {0}", workspace.title)}
          >
            <PlusIcon />
          </Button>
        </Hint>
      </span>
      {open && (
        <ul className="flex flex-col gap-px">
          {terminals.map((t) => (
            <TerminalRow key={t.name} nodeId={nodeId} terminal={t} />
          ))}
          {shown.map((s) => (
            <SessionTreeBranch
              key={s.name}
              placed={{ nodeId, session: s }}
              parentNodeId={nodeId}
              delegation={delegation}
              depth={0}
              isLastChild={false}
              searching={searching}
            />
          ))}
          {!searching && sessions.length > compact.length && (
            <li className="list-none">
              <button
                type="button"
                onClick={() => sidebarView.setMore(key, !all)}
                className="flex h-7 w-full items-center rounded-md ps-9 text-sidebar-muted-foreground text-xs hover:bg-sidebar-accent hover:text-sidebar-foreground"
              >
                {all ? tr("Collapse") : tr("Show more ({0})", sessions.length - shown.length)}
              </button>
            </li>
          )}
        </ul>
      )}
    </li>
  );
}

/** Renders a session and its delegated children recursively, however deep; the rows' indent stops at MAX_TREE_DEPTH. */
export function SessionTreeBranch({
  placed,
  parentNodeId,
  delegation,
  depth,
  isLastChild,
  ancestorsLast = [],
  searching,
  place = false,
}: {
  placed: Placed;
  parentNodeId: string;
  delegation: DelegationIndex;
  depth: number;
  isLastChild: boolean;
  ancestorsLast?: boolean[];
  searching: boolean;
  place?: boolean;
}) {
  const key = sessionKey(placed.nodeId, placed.session.name);
  const expanded = useSidebarView((s) => s.expandedParents[key]);
  const hideChildSessions = useSetting("hideChildSessions");
  const nodes = useAppStore((s) => s.nodes);
  const kids = searching || hideChildSessions ? [] : (delegation.childrenByParent.get(key) ?? []);
  const stats = kids.length > 0 ? subtreeStats(key, delegation) : undefined;
  const open = expanded ?? (stats !== undefined && (stats.running > 0 || stats.waiting > 0 || delegation.terminalAncestors.has(key)));
  const remoteTitle = depth > 0 && placed.nodeId !== parentNodeId ? (nodes[placed.nodeId]?.node.title ?? placed.nodeId) : undefined;
  const childAncestorsLast = depth > 0 ? [...ancestorsLast, isLastChild] : ancestorsLast;

  return (
    <>
      <SessionRow
        nodeId={placed.nodeId}
        session={placed.session}
        terminals={delegation.terminalsBySession.get(key)}
        place={place && depth === 0}
        depth={depth}
        isLastChild={isLastChild}
        ancestorsLast={ancestorsLast}
        childStats={stats}
        childrenOpen={open}
        onToggleChildren={kids.length > 0 ? () => sidebarView.setParentExpanded(key, !open) : undefined}
        remoteNodeTitle={remoteTitle}
      />
      {open &&
        kids.map((child, i) => (
          <SessionTreeBranch
            key={sessionKey(child.nodeId, child.session.name)}
            placed={child}
            parentNodeId={placed.nodeId}
            delegation={delegation}
            depth={depth + 1}
            isLastChild={i === kids.length - 1}
            ancestorsLast={childAncestorsLast}
            searching={searching}
          />
        ))}
    </>
  );
}

/** The workspace header's context menu. */
function WorkspaceMenu({
  nodeId,
  workspace,
  sessions,
  onOpenTerminal,
  children,
}: {
  nodeId: string;
  workspace: Workspace;
  sessions: Session[];
  onOpenTerminal: () => void;
  children: ReactElement;
}) {
  const node = useNode(nodeId)!;
  const editor = useSetting("editor");
  const canOpenIn = useCanOpenIn();
  const navigate = useNavigate();
  const params = useParams({ strict: false });
  const [scripts, setScripts] = useState(false);
  const [importing, setImporting] = useState(false);
  const [knowledgeOpen, setKnowledgeOpen] = useState(false);

  const openKnowledge = () => {
    const current =
      params.node === nodeId && params.session
        ? sessions.find((s) => sessionIdOf(s.name) === params.session)
        : undefined;
    const target = current ?? sessions[0];
    if (target) {
      panes.open(timelineKey(nodeId, target.name), "knowledge");
      if (!current) {
        void navigate({ to: "/s/$node/$session", params: { node: nodeId, session: sessionIdOf(target.name) } });
      }
      return;
    }
    setKnowledgeOpen(true);
  };

  const remove = async () => {
    const yes =
      !getSetting("confirmDelete") ||
      (await confirm({
        title: tr("Remove workspace \"{0}\"?", workspace.title),
        description: tr("It's only removed from the list; the directory and its files aren't affected. A workspace with sessions or terminals can't be removed."),
        action: tr("Remove"),
        destructive: true,
      }));
    if (yes) void attempt(tr("Couldn't remove the workspace"), () => nodeApi(nodeId).workspaces.deleteWorkspace({ name: workspace.name }));
  };

  return (
    <>
      <ContextMenu>
        <ContextMenuTrigger render={children} />
        <ContextMenuPopup className="w-52">
          <ContextMenuItem onClick={() => void navigate({ to: "/", search: { node: nodeId, workspace: workspace.name } })}>
            <SquarePenIcon />{tr("New session here")}</ContextMenuItem>
          <ContextMenuItem onClick={onOpenTerminal}>
            <SquareTerminalIcon />{tr("Open terminal")}</ContextMenuItem>
          <ContextMenuItem onClick={openKnowledge}>
            <BookOpenIcon />{tr("Project knowledge")}</ContextMenuItem>
          {canOpenIn && !remoteHost(workspace) && (
            <ContextMenuItem onClick={() => openIn(editor, node.node, workspace.path, { directory: true })}>
              <CodeXmlIcon />{trx("Open in {0}", editorOf(editor).title)}</ContextMenuItem>
          )}
          <ContextMenuItem onClick={() => void copyText(workspaceLocation(workspace), tr("Path copied"))}>
            <CopyIcon />{tr("Copy path")}</ContextMenuItem>
          <ContextMenuItem onClick={() => setImporting(true)}>
            <DownloadIcon />{tr("Import local CLI sessions…")}</ContextMenuItem>
          <ContextMenuItem onClick={() => setScripts(true)}>
            <ListChecksIcon />{tr("Project scripts…")}</ContextMenuItem>
          <ContextMenuSeparator />
          <ContextMenuItem variant="destructive" onClick={() => void remove()}>
            <Trash2Icon />{tr("Remove workspace")}</ContextMenuItem>
        </ContextMenuPopup>
      </ContextMenu>
      <ScriptDialog nodeId={nodeId} workspace={workspace} open={scripts} onOpenChange={setScripts} />
      <KnowledgeDialog nodeId={nodeId} workspace={workspace} open={knowledgeOpen} onOpenChange={setKnowledgeOpen} />
      <ImportNativeDialog
        open={importing}
        onOpenChange={setImporting}
        nodeId={nodeId}
        workspaceName={workspace.name}
      />
    </>
  );
}
