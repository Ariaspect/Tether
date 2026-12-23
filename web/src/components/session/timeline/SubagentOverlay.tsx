// Floating overlay over the conversation timeline showing a subagent's full
// timeline (Cursor §4.2): reuses <Timeline> directly for delegated child
// sessions and with synthesized items for native Task/Agent subagents.

import { create } from "@bufbuild/protobuf";
import { durationFromMs, timestampMs } from "@bufbuild/protobuf/wkt";
import { Maximize2Icon, XIcon } from "lucide-react";
import { useEffect, useMemo, type ReactNode } from "react";

import type { Agent } from "@tether/proto/node/v1/agent";
import { ItemSchema, TurnOutcome, type Item } from "@tether/proto/node/v1/item";
import { SessionState, type Session } from "@tether/proto/node/v1/session";

import { useSessionHandlers } from "~/components/session/useSessionHandlers";
import { SubagentSpinner } from "~/components/SubagentMarks";
import { Button } from "~/components/ui/button";
import { Spinner } from "~/components/ui/spinner";
import { markSeen } from "~/lib/seen";
import type { SubagentRef } from "~/lib/subagents";
import { nativeSubagentState } from "~/lib/subagentStatus";
import { useOverlay } from "~/state/overlay";
import { paneFocused } from "~/state/split";
import { useAppStore, useNode, useSession, useTasks, useTimeline } from "~/state/store";
import { loadTimeline, openTimeline } from "~/state/sync";
import { attempt } from "~/state/toast";

import { Timeline } from "./Timeline";
import { tr } from "~/lib/i18n";

export function SubagentOverlay({
  subagent,
  parentNodeId,
  parentSession,
  parentAgent,
  parentItems,
  parentHandlers,
  scope,
  paneId,
  bottomInset,
  onOpenSubagent,
  onExpand,
  onClose,
}: {
  subagent: SubagentRef;
  parentNodeId: string;
  parentSession: Session;
  parentAgent: Agent | undefined;
  parentItems: Item[] | undefined;
  parentHandlers: ReturnType<typeof useSessionHandlers>;
  scope: string;
  paneId?: string;
  bottomInset: number;
  onOpenSubagent: (ref: SubagentRef) => void;
  onExpand: (nodeId: string, sessionName: string) => void;
  onClose: () => void;
}) {
  useOverlay("pane", true, onClose, () => paneFocused(paneId));

  return (
    <div className="@container/subagent-overlay absolute inset-0 z-[15]">
      <div aria-hidden className="absolute inset-0 bg-background/60 backdrop-blur-[1px]" onClick={onClose} />
      {/* Leave room at the top for the sticky user message and stop cleanly above the composer. */}
      <div
        className="chat-lane pointer-events-none absolute inset-x-0 top-2 flex flex-col @max-[32rem]/subagent-overlay:px-2! @[32rem]/subagent-overlay:top-14"
        style={{ bottom: Math.max(bottomInset, 0) + 8 }}
      >
        <div className="chat-content pointer-events-auto flex min-h-0 flex-1 flex-col overflow-hidden rounded-xl border border-border bg-card shadow-panel">
          {subagent.kind === "session" ? (
            <DelegatedOverlayContent
              key={`${subagent.nodeId}/${subagent.session}`}
              nodeId={subagent.nodeId}
              sessionName={subagent.session}
              scope={scope}
              onOpenSubagent={onOpenSubagent}
              onExpand={() => onExpand(subagent.nodeId, subagent.session)}
              onClose={onClose}
            />
          ) : (
            <NativeOverlayContent
              key={subagent.toolItem}
              toolItemId={subagent.toolItem}
              parentNodeId={parentNodeId}
              parentSession={parentSession}
              parentAgent={parentAgent}
              parentItems={parentItems}
              parentHandlers={parentHandlers}
              onOpenSubagent={onOpenSubagent}
              onClose={onClose}
            />
          )}
        </div>
      </div>
    </div>
  );
}

function OverlayFrame({
  title,
  running,
  onExpand,
  onClose,
  children,
}: {
  title: string;
  running: boolean;
  onExpand?: () => void;
  onClose: () => void;
  children: ReactNode;
}) {
  return (
    <>
      <header className="flex h-10 shrink-0 items-center justify-between gap-2 border-divider/60 border-b px-3.5">
        <div className="flex min-w-0 items-center gap-2">
          {running && <SubagentSpinner className="text-muted-foreground" />}
          <span className="truncate font-medium text-foreground/85 text-xs">{title}</span>
        </div>
        <div className="flex shrink-0 items-center gap-0.5">
          {onExpand && (
            <Button
              type="button"
              variant="ghost"
              size="icon-xs"
              aria-label={tr("Open in the session page")}
              title={tr("Open in the session page")}
              onClick={onExpand}
              className="text-muted-foreground hover:text-foreground"
            >
              <Maximize2Icon className="size-3.5" />
            </Button>
          )}
          <Button
            type="button"
            variant="ghost"
            size="icon-xs"
            aria-label={tr("Close subagent details")}
            title={tr("Close (Esc)")}
            onClick={onClose}
            className="text-muted-foreground hover:text-foreground"
          >
            <XIcon className="size-3.5" />
          </Button>
        </div>
      </header>
      <div className="relative flex min-h-0 flex-1 flex-col bg-background [&_.chat-lane]:px-3! @[32rem]/subagent-overlay:[&_.chat-lane]:px-4!">
        {children}
      </div>
    </>
  );
}

function DelegatedOverlayContent({
  nodeId,
  sessionName,
  scope,
  onOpenSubagent,
  onExpand,
  onClose,
}: {
  nodeId: string;
  sessionName: string;
  scope: string;
  onOpenSubagent: (ref: SubagentRef) => void;
  onExpand: () => void;
  onClose: () => void;
}) {
  const live = useAppStore((s) => s.stream === "live");
  const node = useNode(nodeId);
  const session = useSession(nodeId, sessionName);
  const timeline = useTimeline(nodeId, sessionName);
  const handlers = useSessionHandlers(nodeId, sessionName, scope);
  const agent = node?.agents.find((a) => a.id === session?.agent);

  useEffect(() => {
    if (live && node) void attempt(tr("Couldn't open the subagent session"), () => openTimeline(nodeId, sessionName));
  }, [live, nodeId, sessionName, node !== undefined]);

  const rev = session?.rev;
  useEffect(() => {
    if (rev !== undefined) markSeen(nodeId, sessionName, rev);
  }, [nodeId, sessionName, rev]);

  return (
    <OverlayFrame title={session?.title ?? ""} running={session?.state === SessionState.RUNNING} onExpand={onExpand} onClose={onClose}>
      {!session ? (
        <div className="flex flex-1 items-center justify-center text-muted-foreground text-sm">
          {live ? tr("Subagent session not found") : <Spinner />}
        </div>
      ) : (
        <Timeline
          key={`${nodeId}/${sessionName}`}
          nodeId={nodeId}
          session={session}
          agent={agent}
          items={timeline?.items}
          earlier={timeline?.earlier ?? 0}
          onLoadEarlier={() => attempt(tr("Couldn't load earlier chats"), () => loadTimeline(nodeId, sessionName, true))}
          onAnswer={handlers.onAnswer}
          onOpenFile={handlers.onOpenFile}
          onRunCommand={handlers.onRunCommand}
          resolveMediaUrl={handlers.resolveMediaUrl}
          onOpenSubagent={onOpenSubagent}
          stickyUser={false}
          bottomInset={12}
        />
      )}
    </OverlayFrame>
  );
}

function NativeOverlayContent({
  toolItemId,
  parentNodeId,
  parentSession,
  parentAgent,
  parentItems,
  parentHandlers,
  onOpenSubagent,
  onClose,
}: {
  toolItemId: string;
  parentNodeId: string;
  parentSession: Session;
  parentAgent: Agent | undefined;
  parentItems: Item[] | undefined;
  parentHandlers: ReturnType<typeof useSessionHandlers>;
  onOpenSubagent: (ref: SubagentRef) => void;
  onClose: () => void;
}) {
  const tasks = useTasks(parentNodeId, parentSession.name);
  // The overlay opens from the subagent's row, so the parent timeline holds its tool item.
  const toolItem = parentItems!.find((it) => it.id === toolItemId)!;
  const { value: call } = toolItem.body as Extract<Item["body"], { case: "tool" }>;
  const sub = call.detail.case === "subagent" ? call.detail.value : undefined;
  const task = tasks.find((t) => t.toolItem === toolItemId);
  const state = nativeSubagentState(call, task);
  const running = state === "running";
  const title = call.title;

  const syntheticSession = useMemo<Session>(
    () => ({
      ...parentSession,
      name: `${parentSession.name}/subagents/${toolItemId}`,
      title,
      state: running ? SessionState.RUNNING : SessionState.IDLE,
      attention: false,
      handoff: undefined,
      plan: false,
    }),
    [parentSession, toolItemId, title, running],
  );

  // The subagent's run as a conversation of its own: its brief, its steps, then how it ended.
  const syntheticItems = useMemo<Item[]>(() => {
    const turn = `sub-${toolItemId}`;
    const start = task?.createTime ?? toolItem.createTime!;
    const children = parentItems!.filter((it) => it.parentToolId === toolItemId);
    // Codex activity events identify the child but may omit its brief.
    const out: Item[] = [];
    if (sub?.prompt) {
      out.push(create(ItemSchema, { id: `sub-prompt-${toolItemId}`, turn, createTime: start, body: { case: "user", value: { text: sub.prompt } } }));
    }
    for (const child of children) out.push({ ...child, parentToolId: "", turn });
    if (running) return out;
    // Agents that stream no child text report the subagent's answer only as the call's output.
    const lastText = children.findLast((it) => it.body.case === "text");
    if (call.output && !(lastText?.body.case === "text" && lastText.body.value.text.trim() === call.output.trim())) {
      out.push(
        create(ItemSchema, {
          id: `sub-output-${toolItemId}`,
          turn,
          createTime: task?.endTime ?? toolItem.createTime,
          body: { case: "text", value: { text: call.output } },
        }),
      );
    }
    const end = task?.endTime ?? out.at(-1)?.createTime ?? start;
    out.push(
      create(ItemSchema, {
        id: `sub-end-${toolItemId}`,
        turn,
        createTime: end,
        body: {
          case: "turnEnd",
          value: {
            outcome: state === "stopped" ? TurnOutcome.INTERRUPTED : state === "failed" ? TurnOutcome.FAILED : TurnOutcome.COMPLETED,
            duration: durationFromMs(timestampMs(end) - timestampMs(start)),
          },
        },
      }),
    );
    return out;
  }, [toolItem, call, sub, task, toolItemId, parentItems, running, state]);

  return (
    <OverlayFrame title={title} running={running} onClose={onClose}>
      <Timeline
          key={toolItemId}
          nodeId={parentNodeId}
          session={syntheticSession}
          agent={parentAgent}
          items={syntheticItems}
          earlier={0}
          onLoadEarlier={async () => undefined}
          onAnswer={parentHandlers.onAnswer}
          onOpenFile={parentHandlers.onOpenFile}
          onRunCommand={parentHandlers.onRunCommand}
          resolveMediaUrl={parentHandlers.resolveMediaUrl}
          onOpenSubagent={onOpenSubagent}
          stickyUser={false}
          bottomInset={12}
        />
    </OverlayFrame>
  );
}
