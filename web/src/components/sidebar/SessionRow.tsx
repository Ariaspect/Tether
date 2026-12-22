// Row layout follows t3code (MIT License, see web/LICENSE-t3code):
// apps/web/src/components/sidebar/SidebarThreadRow.tsx.

import type { Timestamp } from "@bufbuild/protobuf/wkt";
import { Link, useLocation } from "@tanstack/react-router";
import { ArchiveIcon, ChevronDownIcon, GitBranchIcon, SparklesIcon } from "lucide-react";
import {
  cloneElement,
  useEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type ComponentProps,
  type MouseEvent,
  type ReactElement,
  type ReactNode,
} from "react";

import { NodeState } from "@tether/proto/hub/v1/node";
import type { Session } from "@tether/proto/node/v1/session";
import type { Terminal } from "@tether/proto/node/v1/terminal";

import { AgentIcon } from "~/components/AgentIcon";
import { StatusPill, useSessionStatus, useTurnElapsed } from "~/components/SessionBits";
import { SessionActionItems, renameSession, setArchived, useSessionActions } from "~/components/session/SessionActions";
import { Button } from "~/components/ui/button";
import { ContextMenu, ContextMenuPopup, ContextMenuTrigger } from "~/components/ui/context-menu";
import { Hint } from "~/components/ui/hint";
import { isDelegatedSession } from "~/lib/notifications";
import { useSetting } from "~/lib/settings";
import { cn, isComposing } from "~/lib/utils";
import { useFocusedContent } from "~/state/split";
import { sessionIdOf, useAppStore, useNode } from "~/state/store";

import { TerminalRow } from "./TerminalRow";
import { MAX_TREE_DEPTH, type ChildStats } from "./model";
import { tr, trx } from "~/lib/i18n";

/**
 * A session in the sidebar: right click for its actions (renaming among
 * them), double click the title of the one shown to rename it, hover for the
 * archive button. Supports nested delegation
 * tree rows with single-paint curved SVG connectors and collapsed child
 * summary rows; descendants deeper than MAX_TREE_DEPTH keep its indent.
 */
export function SessionRow({
  nodeId,
  session,
  terminals,
  place = false,
  showRole = false,
  roleChildCount = 0,
  depth = 0,
  isLastChild = false,
  ancestorsLast = [],
  childStats,
  childrenOpen = false,
  onToggleChildren,
  remoteNodeTitle,
}: {
  nodeId: string;
  session: Session;
  terminals?: Terminal[];
  place?: boolean;
  showRole?: boolean;
  roleChildCount?: number;
  depth?: number;
  isLastChild?: boolean;
  ancestorsLast?: boolean[];
  childStats?: ChildStats;
  childrenOpen?: boolean;
  onToggleChildren?: () => void;
  remoteNodeTitle?: string;
}) {
  const pathname = useLocation({ select: (l) => l.pathname });
  const inStage = pathname === "/" || pathname.startsWith("/s/");
  const focused = useFocusedContent();
  const id = sessionIdOf(session.name);
  const active = inStage && focused.kind === "session" && focused.nodeId === nodeId && focused.sessionName === session.name;
  const nodeOnline = useAppStore((s) => s.nodes[nodeId]?.node.state === NodeState.ONLINE);
  const status = useSessionStatus(nodeId, session);
  const elapsed = useTurnElapsed(session.turnStartTime, nodeOnline && status === "working");
  const [renaming, setRenaming] = useState(false);
  const actions = useSessionActions(nodeId, session, { onRename: () => setRenaming(true) });
  const hasChildren = (childStats?.total ?? 0) > 0;
  const shownDepth = Math.min(depth, MAX_TREE_DEPTH);
  const shownAncestors = ancestorsLast.slice(0, Math.max(shownDepth - 1, 0));
  const indentPx = shownDepth * 18;

  // A click opens the row at once. Double clicking renames only the row that
  // was already shown when the double click began: the first click of one on
  // another row opened it, so its second click must not rename it too.
  const shownAtClick = useRef(false);
  const noteClick = (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.detail === 1) shownAtClick.current = active;
  };
  const renameShown = () => {
    if (shownAtClick.current) setRenaming(true);
  };

  const isBold =
    nodeOnline &&
    (status === "waiting" ||
      status === "approval" ||
      status === "question" ||
      status === "plan" ||
      status === "completed");
  const isSeenIdle = nodeOnline && status === undefined;
  const icon = <AgentIcon agent={session.agent} className={cn((!nodeOnline || isSeenIdle) && "opacity-50")} />;
  const titleTone = !nodeOnline
    ? "font-normal text-muted-foreground opacity-75"
    : isBold
      ? "font-semibold text-sidebar-foreground"
      : isSeenIdle
        ? active
          ? "font-medium text-sidebar-foreground"
          : "font-normal text-muted-foreground"
        : active
          ? "font-semibold text-sidebar-foreground"
          : "font-normal text-sidebar-foreground/90";
  const meta = !nodeOnline ? (
    <span className="inline-flex shrink-0 items-center gap-1 text-muted-foreground text-xs">
      <span className="size-1.5 shrink-0 rounded-full bg-muted-foreground/40" />{tr("Went offline")}</span>
  ) : status === "working" ? (
    <StatusPill status="working" label={elapsed} className="tabular-nums" />
  ) : status ? (
    <StatusPill status={status} />
  ) : (
    <Ago time={session.updateTime} />
  );

  const metaBadges =
    showRole || remoteNodeTitle || session.worktreeBranch ? (
      <span className="mt-0.5 flex items-center gap-1.5 text-[11px] text-muted-foreground leading-none">
        {showRole && <AgentRoleBadge nodeId={nodeId} session={session} childCount={roleChildCount} />}
        {remoteNodeTitle && (
          <span className="truncate rounded bg-accent px-1 py-0.5 text-[10px] text-foreground/80">{remoteNodeTitle}</span>
        )}
        {session.worktreeBranch && (
          <span className="inline-flex min-w-0 items-center gap-0.5 truncate" title={session.worktreePath || session.worktreeBranch}>
            <GitBranchIcon className="size-2.5 shrink-0" />
            <span className="truncate">{session.worktreeBranch}</span>
          </span>
        )}
      </span>
    ) : undefined;

  const row = renaming ? (
    <li
      className={cn("flex list-none items-center pe-2", place ? "h-11 ps-2.5" : "h-9 ps-9")}
      style={indentPx ? { paddingInlineStart: `${36 + indentPx}px` } : undefined}
    >
      <RenameInput
        title={session.title}
        onDone={(title) => {
          setRenaming(false);
          renameSession(nodeId, session, title);
        }}
      />
    </li>
  ) : (
    <ContextMenu>
      <ContextMenuTrigger
        render={
          <Row
            link={<Link to="/s/$node/$session" params={{ node: nodeId, session: id }} onClick={noteClick} />}
            active={active}
            flush={place}
            draggable
            onDragStart={(e) => {
              e.dataTransfer.setData(
                "application/x-tether-session",
                JSON.stringify({ nodeId, sessionName: session.name, title: session.title }),
              );
              e.dataTransfer.setData("text/plain", session.title);
              e.dataTransfer.effectAllowed = "copy";
            }}
            depth={shownDepth}
            isLastChild={isLastChild}
            ancestorsLast={shownAncestors}
            prefix={
              hasChildren && onToggleChildren ? (
                <button
                  type="button"
                  aria-label={childrenOpen ? tr("Collapse child sessions") : tr("Expand child sessions")}
                  aria-expanded={childrenOpen}
                  onClick={(e) => {
                    e.preventDefault();
                    e.stopPropagation();
                    onToggleChildren();
                  }}
                  className="flex size-4 shrink-0 cursor-pointer items-center justify-center rounded text-sidebar-muted-foreground hover:bg-sidebar-accent hover:text-sidebar-foreground"
                >
                  <ChevronDownIcon className={cn("size-3 transition-transform", !childrenOpen && "-rotate-90")} />
                </button>
              ) : undefined
            }
            icon={icon}
            title={session.title}
            titleClass={titleTone}
            titleGenerating={nodeOnline && session.titleGenerating}
            subtitle={place ? <Place nodeId={nodeId} session={session} showRole={showRole} roleChildCount={roleChildCount} /> : metaBadges}
            onTitleDoubleClick={renameShown}
            meta={meta}
            action={<ArchiveButton onArchive={() => void setArchived(nodeId, session, true)} />}
          />
        }
      />
      {/* Focus stays where the menu leaves it, on the rename field. */}
      <ContextMenuPopup className="w-52" finalFocus={false}>
        <SessionActionItems actions={actions} />
      </ContextMenuPopup>
    </ContextMenu>
  );

  // Use the workspace gutter for a bracket. In trees and shelves that
  // space already holds guides or a chevron, so branch below the icon.
  const bracket = !place && depth === 0 && !hasChildren;
  const iconStart = (place ? 10 : 36 + indentPx) + (hasChildren ? (place ? 24 : 6) : 0);
  const terminalStart = bracket ? iconStart : iconStart + 22;
  return (
    <>
      {terminals?.length ? (
        <li className="relative list-none">
          <ul className="flex flex-col gap-px" aria-label={session.title}>
            {row}
            {terminals.map((terminal) => (
              <TerminalRow key={terminal.name} nodeId={nodeId} terminal={terminal} linkedInset={terminalStart} />
            ))}
          </ul>
          <span
            aria-hidden
            className={cn(
              "pointer-events-none absolute bottom-4 z-10 w-2.5 rounded-es-md border-s-[1.5px] border-b-[1.5px] border-sidebar-muted-foreground/65",
              bracket && "rounded-ss-md border-t-[1.5px]",
            )}
            style={{
              insetInlineStart: terminalStart - 14,
              top: (place || metaBadges ? 20 : 16) + (bracket ? 0 : 10),
            }}
          >
            {terminals.slice(1).map((t, i) => (
              <span key={t.name} className="absolute start-0 w-full border-t-[1.5px] border-inherit" style={{ bottom: `calc(${i + 1} * (2rem + 1px))` }} />
            ))}
          </span>
        </li>
      ) : row}
      {hasChildren && !childrenOpen && onToggleChildren && (
        <li
          className="relative flex list-none items-center gap-1 pe-2"
          style={{ paddingInlineStart: `${40 + indentPx}px` }}
        >
          {/* The collapsed children hang off the row as one more child, the lines of its ancestors going on past it. */}
          <TreeConnector
            depth={shownDepth + 1}
            isLast
            ancestorsLast={shownDepth > 0 ? [...shownAncestors, isLastChild] : []}
          />
          <button
            type="button"
            onClick={onToggleChildren}
            className="flex h-5 min-w-0 flex-1 cursor-pointer items-center gap-1.5 rounded px-1.5 text-[11px] text-sidebar-muted-foreground transition-colors hover:bg-sidebar-accent hover:text-sidebar-foreground"
          >
            <span>{trx("{0} child sessions", childStats!.total)}</span>
            {childStats!.waiting > 0 && <span className="text-warning-foreground">{trx("· {0} pending", childStats!.waiting)}</span>}
            {childStats!.running > 0 && <span className="text-primary">{trx("· {0} running", childStats!.running)}</span>}
          </button>
        </li>
      )}
    </>
  );
}

/**
 * Single-paint SVG curved elbow connector (no double-painted alpha joints), plus
 * ancestor continuation guides for depth >= 2. A leaf's elbow reaches on to its
 * icon, past where a parent's chevron would start.
 */
function TreeConnector({ depth, isLast, ancestorsLast, leaf = false }: { depth: number; isLast: boolean; ancestorsLast: boolean[]; leaf?: boolean }) {
  const left = 18 + (depth - 1) * 18;
  const reach = leaf ? 34 : 18;
  return (
    <>
      {ancestorsLast.map((ancestorEnded, idx) =>
        ancestorEnded ? null : (
          <svg
            key={idx}
            aria-hidden
            className="pointer-events-none absolute top-0 bottom-0 h-full w-3 text-sidebar-border"
            style={{ insetInlineStart: `${18 + idx * 18}px` }}
            viewBox="0 0 12 36"
            preserveAspectRatio="none"
          >
            <path d="M 6 0 L 6 36" fill="none" stroke="currentColor" strokeWidth="1.25" vectorEffect="non-scaling-stroke" />
          </svg>
        ),
      )}
      <svg
        aria-hidden
        className="pointer-events-none absolute top-0 bottom-0 h-full text-sidebar-border"
        style={{ insetInlineStart: `${left}px`, width: `${reach + 2}px` }}
        viewBox={`0 0 ${reach + 2} 36`}
        preserveAspectRatio="none"
      >
        <path
          d={`${isLast ? "M 6 0 L 6 12" : "M 6 0 L 6 36 M 6 12"} Q 6 18 12 18 L ${reach} 18`}
          fill="none"
          stroke="currentColor"
          strokeWidth="1.25"
          strokeLinecap="round"
          vectorEffect="non-scaling-stroke"
        />
      </svg>
    </>
  );
}

/** Distinguishes top-level main agents from delegated subagents in flat session lists. */
export function AgentRoleBadge({
  nodeId,
  session,
  childCount = 0,
}: {
  nodeId: string;
  session: Session;
  childCount?: number;
}) {
  const subagent = isDelegatedSession(session);
  const parentTitle = useAppStore((s) => {
    if (!session.parent?.session) return undefined;
    const parentNodeId = session.parent.nodeId || nodeId;
    return s.nodes[parentNodeId]?.sessions[session.parent.session]?.title;
  });
  const label = subagent ? tr("Subagent") : tr("Main agent");
  const tip = subagent
    ? parentTitle
      ? tr("Subagent · main agent: {0}", parentTitle)
      : tr("Subagent")
    : childCount > 0
      ? tr("Main agent · {0} subagents", childCount)
      : tr("Main agent");
  return (
    <span
      title={tip}
      className={cn(
        "inline-flex shrink-0 items-center rounded px-1 py-px font-medium text-[10px] leading-tight",
        subagent
          ? "border border-sidebar-border bg-sidebar-accent/70 text-sidebar-muted-foreground"
          : "border border-clay/25 bg-clay/12 text-clay-foreground",
      )}
    >
      {label}
    </span>
  );
}

function Place({
  nodeId,
  session,
  showRole = false,
  roleChildCount = 0,
}: {
  nodeId: string;
  session: Session;
  showRole?: boolean;
  roleChildCount?: number;
}) {
  const node = useNode(nodeId)!;
  const location = `${node.node.title} / ${node.workspaces[session.workspace]?.title ?? session.workspace}`;
  if (!showRole) {
    return <span className="block truncate text-muted-foreground text-xs">{location}</span>;
  }
  return (
    <span className="mt-0.5 flex min-w-0 items-center gap-1.5 text-muted-foreground text-xs">
      <AgentRoleBadge nodeId={nodeId} session={session} childCount={roleChildCount} />
      <span className="min-w-0 truncate">{location}</span>
    </span>
  );
}

function Row({
  link,
  active,
  flush = false,
  depth = 0,
  isLastChild = false,
  ancestorsLast = [],
  prefix,
  icon,
  title,
  titleClass,
  titleGenerating = false,
  subtitle,
  onTitleDoubleClick,
  meta,
  action,
  className,
  ...props
}: {
  link: ReactElement<{ className?: string; style?: React.CSSProperties; children?: ReactNode }>;
  active: boolean;
  /** Starts at the list's own inset, as rows of the shelves do, rather than under a workspace. */
  flush?: boolean;
  depth?: number;
  isLastChild?: boolean;
  ancestorsLast?: boolean[];
  prefix?: ReactNode;
  icon: ReactNode;
  title: string;
  titleClass?: string;
  titleGenerating?: boolean;
  subtitle?: ReactNode;
  onTitleDoubleClick?: () => void;
  meta: ReactNode;
  /** Shown over meta while the row is hovered. */
  action?: ReactNode;
} & Omit<ComponentProps<"li">, "prefix">) {
  const baseInset = flush ? 10 : prefix ? 18 : 36;
  const inset = depth > 0 ? 36 + depth * 18 - (prefix ? 18 : 0) : baseInset;
  const linkClass = cn(
    "flex items-center gap-2 rounded-lg pe-2 text-[13px] outline-none transition-colors hover:bg-sidebar-accent focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset",
    subtitle ? "min-h-10 py-1" : "h-8",
    active
      ? "bg-sidebar-selected text-sidebar-foreground not-dark:ring-1 not-dark:ring-sidebar-border/70 not-dark:ring-inset hover:bg-sidebar-selected"
      : "text-sidebar-foreground/85",
  );
  return (
    <li
      className={cn(
        "group/row relative list-none [content-visibility:auto]",
        subtitle ? "[contain-intrinsic-size:auto_2.5rem]" : "[contain-intrinsic-size:auto_2rem]",
        className,
      )}
      {...props}
    >
      {depth > 0 && <TreeConnector depth={depth} isLast={isLastChild} ancestorsLast={ancestorsLast} leaf={!prefix} />}
      {cloneElement(
        link,
        { className: linkClass, style: { paddingInlineStart: `${inset}px` } },
        prefix,
        icon,
        <span className="min-w-0 flex-1" onDoubleClick={onTitleDoubleClick}>
          <span
            className={cn("flex items-center gap-1 truncate", titleClass, titleGenerating && "animate-pulse opacity-80")}
            title={titleGenerating ? tr("{0} (generating a title…)", title) : title}
          >
            {titleGenerating && <SparklesIcon className="size-3 shrink-0 text-primary" aria-hidden />}
            <span className="truncate">{title}</span>
          </span>
          {subtitle}
        </span>,
        <span className={cn("flex shrink-0 items-center", action && "group-focus-within/row:invisible group-hover/row:invisible group-has-data-confirming/row:invisible")}>{meta}</span>,
      )}
      {action && (
        // Hidden, it takes no taps: on touch screens rows archive from the long-press menu.
        <span className="pointer-events-none absolute inset-y-0 right-1.5 flex items-center opacity-0 focus-within:pointer-events-auto focus-within:opacity-100 group-hover/row:pointer-events-auto group-hover/row:opacity-100 has-data-confirming:pointer-events-auto has-data-confirming:opacity-100">
          {action}
        </span>
      )}
    </li>
  );
}

const CONFIRM_MS = 3_000;

/** Archives on click; with confirmArchive on, the first click asks and a second within 3 s archives. */
function ArchiveButton({ onArchive }: { onArchive: () => void }) {
  const confirmFirst = useSetting("confirmArchive");
  const [confirming, setConfirming] = useState(false);
  useEffect(() => {
    if (!confirming) return;
    const timer = setTimeout(() => setConfirming(false), CONFIRM_MS);
    return () => clearTimeout(timer);
  }, [confirming]);

  if (confirming) {
    return (
      <Button data-confirming variant="ghost" size="xs" className="bg-sidebar text-destructive-foreground hover:bg-sidebar-accent" onClick={onArchive}>{tr("Confirm archive")}</Button>
    );
  }
  return (
    <Hint label={tr("Archive")}>
      <Button
        variant="ghost"
        size="icon-xs"
        className="text-sidebar-muted-foreground hover:text-sidebar-foreground"
        aria-label={tr("Archive")}
        onClick={() => (confirmFirst ? setConfirming(true) : onArchive())}
      >
        <ArchiveIcon className="size-3.5" />
      </Button>
    </Hint>
  );
}

function RenameInput({ title, onDone }: { title: string; onDone: (title: string) => void }) {
  return (
    <input
      autoFocus
      aria-label={tr("Session title")}
      defaultValue={title}
      onFocus={(e) => e.currentTarget.select()}
      onBlur={(e) => onDone(e.currentTarget.value.trim())}
      onKeyDown={(e) => {
        if (isComposing(e.nativeEvent) || (e.key !== "Enter" && e.key !== "Escape")) return;
        if (e.key === "Escape") {
          // Esc ends the rename only, not the phone's sidebar sheet around it.
          e.stopPropagation();
          e.currentTarget.value = title;
        }
        e.currentTarget.blur();
      }}
      className="h-7 min-w-0 flex-1 rounded-md bg-sidebar px-2 text-sidebar-foreground text-sm outline-none ring-1 ring-ring/50 ring-inset focus:ring-ring"
    />
  );
}

export function Ago({ time }: { time: Timestamp | undefined }) {
  const now = useMinute();
  if (!time) return null;
  return <span className="text-muted-foreground text-xs tabular-nums">{ago(now - Number(time.seconds) * 1000)}</span>;
}

function ago(ms: number): string {
  const minutes = Math.floor(ms / 60_000);
  if (minutes < 1) return tr("just now");
  if (minutes < 60) return tr("{0}m", minutes);
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return tr("{0}h", hours);
  return tr("{0}d", Math.floor(hours / 24));
}

// One clock for every row, ticking each minute while any row shows a time.
const clock = new Set<() => void>();
let minute = Date.now();
let timer: ReturnType<typeof setInterval> | undefined;

function subscribeMinute(listener: () => void) {
  clock.add(listener);
  if (!timer) {
    minute = Date.now();
    timer = setInterval(() => {
      minute = Date.now();
      for (const l of clock) l();
    }, 60_000);
  }
  return () => {
    clock.delete(listener);
    if (clock.size > 0) return;
    clearInterval(timer);
    timer = undefined;
  };
}

function useMinute(): number {
  return useSyncExternalStore(subscribeMinute, () => minute);
}
