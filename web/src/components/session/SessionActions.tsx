// The one list of what can be done to a session: the title menu, the
// sidebar row's context menu and the command palette all show it. The list
// follows t3code (MIT License, see web/LICENSE-t3code):
// apps/web/src/components/threadActionMenu.logic.ts.

import { useLocation, useNavigate } from "@tanstack/react-router";
import {
  ArchiveIcon,
  ArchiveRestoreIcon,
  ArrowRightLeftIcon,
  CodeXmlIcon,
  Columns2Icon,
  CopyIcon,
  FolderIcon,
  PencilIcon,
  PinIcon,
  PinOffIcon,
  SparklesIcon,
  SquareTerminalIcon,
  Trash2Icon,
  type LucideIcon,
} from "lucide-react";
import { Fragment } from "react";

import type { Session } from "@tether/proto/node/v1/session";

import { archiveUndo } from "~/components/sidebar/archiveUndo";
import { confirmWithOption } from "~/components/ui/confirm";
import { MenuItem, MenuSeparator } from "~/components/ui/menu";
import { editorOf, openIn, useCanOpenIn } from "~/lib/openIn";
import { isDiscussionSession } from "~/lib/discussion";
import { getSetting, useSetting } from "~/lib/settings";
import { nodeApi } from "~/rpc/client";
import { MAX_PANES, countLeaves, findSessionLeaf, splitSession, useSplitSession } from "~/state/split";
import { sessionIdOf, useNode } from "~/state/store";
import { putSession } from "~/state/sync";
import { attempt, toast } from "~/state/toast";
import { tr } from "~/lib/i18n";

export interface SessionAction {
  id: string;
  label: string;
  icon: LucideIcon;
  destructive?: boolean;
  disabled?: boolean;
  run(): void;
}

async function update(nodeId: string, title: string, req: { name: string; title?: string; pinned?: boolean; archived?: boolean }) {
  const res = await attempt(title, () => nodeApi(nodeId).sessions.updateSession(req));
  if (res) putSession(nodeId, res.session!);
  return res !== undefined;
}

export function renameSession(nodeId: string, session: Session, title: string) {
  if (!title || title === session.title) return;
  void update(nodeId, tr("Couldn't rename"), { name: session.name, title });
}

export async function regenerateSessionTitle(nodeId: string, session: Session) {
  const res = await attempt(tr("Couldn't generate a title"), () =>
    nodeApi(nodeId).sessions.regenerateSessionTitle({ name: session.name }),
  );
  if (res?.session) {
    putSession(nodeId, res.session);
    toast(tr("Session title updated"), res.session.title, { tone: "success", duration: 2500 });
  }
}

export function setPinned(nodeId: string, session: Session, pinned: boolean) {
  void update(nodeId, pinned ? tr("Couldn't pin") : tr("Couldn't unpin"), { name: session.name, pinned });
}

/**
 * Archives the session or brings it back. Archiving offers to undo: in the
 * sidebar's footer when it is on screen, else in a toast; Mod+Z either way.
 */
export async function setArchived(nodeId: string, session: Session, archived: boolean) {
  const done = await update(nodeId, archived ? tr("Couldn't archive") : tr("Couldn't unarchive"), { name: session.name, archived });
  if (!done || !archived || archiveUndo.offer(nodeId, session)) return;
  toast(tr("Archived \"{0}\"", session.title), undefined, {
    tone: "success",
    actions: [{ label: tr("Undo"), run: () => void setArchived(nodeId, session, false) }],
  });
}

/** Brings back the session archived last, while its undo is on offer. */
export function undoArchive() {
  const undo = archiveUndo.take();
  if (undo) void setArchived(undo.nodeId, undo.session, false);
}

/** Deletes the session once the person confirmed, when the settings ask to; true when it is gone. */
export async function removeSession(nodeId: string, session: Session): Promise<boolean> {
  const hasWorktree = session.worktreePath !== "";
  let removeWorktree = false;
  if (getSetting("confirmDelete") || hasWorktree) {
    const res = await confirmWithOption({
      title: tr("Delete {0} \"{1}\"?", isDiscussionSession(session) ? tr("Discussion room") : tr("Sessions"), session.title),
      description: isDiscussionSession(session)
        ? tr("The discussion room's record will be deleted; participants' child sessions are kept and archived automatically.")
        : tr("The conversation record is deleted too and can't be recovered."),
      action: tr("Delete"),
      destructive: true,
      ...(hasWorktree
        ? {
            option: {
              label: tr("Also clean up the Git worktree directory"),
              description: tr("Only removes it safely when there are no uncommitted changes ({0})", session.worktreeBranch || session.worktreePath),
              defaultChecked: false,
            },
          }
        : {}),
    });
    if (!res.confirmed) return false;
    removeWorktree = res.checked;
  }
  return (
    (await attempt(tr("Couldn't delete the session"), () =>
      nodeApi(nodeId).sessions.deleteSession({ name: session.name, removeWorktree }),
    )) !== undefined
  );
}

export async function copyText(text: string, done: string) {
  const copied = await attempt(tr("Couldn't copy"), async () => {
    await navigator.clipboard.writeText(text);
    return true;
  });
  if (copied) toast(done, text, { tone: "success", duration: 2500 });
}

export function useSessionActions(
  nodeId: string,
  session: Session,
  opts?: { onRename?: () => void; onHandoff?: () => void },
): SessionAction[] {
  const node = useNode(nodeId)!;
  const editor = useSetting("editor");
  const canOpenIn = useCanOpenIn();
  const navigate = useNavigate();
  const pathname = useLocation({ select: (l) => l.pathname });
  const splitRoot = useSplitSession((s) => s.root);
  const inStage = pathname === "/" || pathname.startsWith("/s/");
  const alreadyOpen = findSessionLeaf(splitRoot, nodeId, session.name) !== undefined;
  const splitFull = countLeaves(splitRoot) >= MAX_PANES && !alreadyOpen;
  // The session's own checkout; none when its workspace was removed under it.
  const root = session.worktreePath || node.workspaces[session.workspace]?.path;
  const agent = node.agents.find((a) => a.id === session.agent);
  const id = sessionIdOf(session.name);
  const archived = session.archiveTime !== undefined;

  const openNative = async () => {
    const res = await attempt(tr("Couldn't open a terminal"), () =>
      nodeApi(nodeId).terminals.createTerminal({ workspace: session.workspace, agent: session.agent, session: session.name }),
    );
    if (res) void navigate({ to: "/t/$node/$terminal", params: { node: nodeId, terminal: res.terminal!.name.slice("terminals/".length) } });
  };
  const remove = async () => {
    if (await removeSession(nodeId, session)) splitSession.forget(nodeId, session.name);
  };

  const actions: (SessionAction | false)[] = [
    opts?.onRename !== undefined && { id: "rename", label: tr("Rename"), icon: PencilIcon, run: opts.onRename },
    {
      id: "regenerate-title",
      label: session.titleGenerating ? tr("Generating a title…") : tr("Regenerate title with AI"),
      icon: SparklesIcon,
      disabled: session.titleGenerating,
      run: () => void regenerateSessionTitle(nodeId, session),
    },
    opts?.onHandoff !== undefined && { id: "handoff", label: tr("Hand off context…"), icon: ArrowRightLeftIcon, run: opts.onHandoff },
    {
      id: "split-open",
      label: tr("Open in a split on the right"),
      icon: Columns2Icon,
      disabled: splitFull,
      run: () => {
        splitSession.openBeside(nodeId, session.name);
        if (!inStage) void navigate({ to: "/s/$node/$session", params: { node: nodeId, session: id } });
      },
    },
    session.pinned
      ? { id: "unpin", label: tr("Unpin"), icon: PinOffIcon, run: () => setPinned(nodeId, session, false) }
      : { id: "pin", label: tr("Pin"), icon: PinIcon, run: () => setPinned(nodeId, session, true) },
    archived
      ? { id: "unarchive", label: tr("Unarchive"), icon: ArchiveRestoreIcon, run: () => void setArchived(nodeId, session, false) }
      : { id: "archive", label: tr("Archive"), icon: ArchiveIcon, run: () => void setArchived(nodeId, session, true) },
    { id: "copy-id", label: tr("Copy session ID"), icon: CopyIcon, run: () => void copyText(id, tr("Session ID copied")) },
    !session.codexCloudThreadId && root !== undefined && { id: "copy-path", label: tr("Copy working directory"), icon: FolderIcon, run: () => void copyText(root, tr("Working directory copied")) },
    !session.codexCloudThreadId && canOpenIn &&
      root !== undefined && {
        id: "open-in",
        label: tr("Open in {0}", editorOf(editor).title),
        icon: CodeXmlIcon,
        run: () => openIn(editor, node.node, root, { directory: true }),
      },
    !session.codexCloudThreadId && !isDiscussionSession(session) && {
      id: "native",
      label: session.claudeRemoteControl?.enabled && !node.workspaces[session.workspace]?.target
        ? tr("Attach Claude CLI via Remote Control (experimental)")
        : tr("Open the original CLI in a terminal"),
      icon: SquareTerminalIcon,
      disabled: !agent || agent.unavailableReason !== "" || !!session.claudeRemoteControl?.pending,
      run: () => void openNative(),
    },
    { id: "delete", label: tr("Delete session"), icon: Trash2Icon, destructive: true, run: () => void remove() },
  ];
  return actions.filter((a) => a !== false);
}

/** The actions as menu items, the destructive ones set apart; for a Menu or a ContextMenu popup. */
export function SessionActionItems({ actions }: { actions: SessionAction[] }) {
  return actions.map((a) => (
    <Fragment key={a.id}>
      {a.destructive && <MenuSeparator />}
      <MenuItem variant={a.destructive ? "destructive" : "default"} disabled={a.disabled} onClick={a.run}>
        <a.icon />
        {a.label}
      </MenuItem>
    </Fragment>
  ));
}
