import { timestampDate } from "@bufbuild/protobuf/wkt";
import { useNavigate } from "@tanstack/react-router";
import { ChevronDownIcon, FolderPlusIcon, PlusIcon } from "lucide-react";
import { useMemo, useState } from "react";

import type { Machine } from "~/lib/machines";
import { NodeState } from "@tether/proto/hub/v1/node";

import { PendingUpdateBadge } from "~/components/NodeUpdate";
import { AggregateDot } from "~/components/SessionBits";
import { WorkspaceDialog } from "~/components/WorkspaceDialog";
import { Hint } from "~/components/ui/hint";
import { Button } from "~/components/ui/button";
import { Spinner } from "~/components/ui/spinner";
import { formatBytes, formatClock } from "~/lib/format";
import { formatUptime, loadNote, percentOf, useNodeHealth } from "~/lib/health";
import { isUnseenCompletion, useSeenRevision } from "~/lib/seen";
import { useSetting } from "~/lib/settings";
import { cn } from "~/lib/utils";
import { useAppStore } from "~/state/store";

import { aggregateStatus, collectSubtreePlaced, nodeFolderLists, type DelegationIndex } from "./model";
import { WorkspaceFolder } from "./WorkspaceFolder";
import { tr } from "~/lib/i18n";

/** A machine with its workspaces; with a query, only the workspaces holding matches, and nothing when none do. */
export function NodeFolder({ machine, query, delegation }: { machine: Machine; query: string; delegation: DelegationIndex }) {
  const nodes = useAppStore((s) => s.nodes);
  const nodeId = machine.nodeId ?? machine.workspaces[0]!.runnerNodeId;
  const data = nodes[nodeId]!;
  const [adding, setAdding] = useState(false);
  const [folded, setFolded] = useState(false);
  const navigate = useNavigate();
  const online = data.node.state === NodeState.ONLINE;
  const connecting = data.node.state === NodeState.CONNECTING;
  const health = useNodeHealth(nodeId, online && !!machine.nodeId);
  const memPct = health ? percentOf(health.memUsedBytes, health.memTotalBytes) : 0;
  const healthTooltip = health
    ? tr("CPU {0}% · memory {1}% ({2}/{3}) · disk {4}%{5} · up {6}", Math.round(health.cpuPercent), memPct, formatBytes(Number(health.memUsedBytes)), formatBytes(Number(health.memTotalBytes)), percentOf(health.diskUsedBytes, health.diskTotalBytes), loadNote(data.node, health), formatUptime(health.uptimeSeconds))
    : undefined;
  const sort = useSetting("sessionSort");
  const seenRev = useSeenRevision();
  const hideChildSessions = useSetting("hideChildSessions");
  const workspaces = machine.workspaces;
  const shown = useMemo(() => {
    const owners = new Map<string, ReturnType<typeof nodeFolderLists>>();
    return workspaces.flatMap(({ runnerNodeId: owner, workspace: ws, key }) => {
      if (!owners.has(owner)) owners.set(owner, nodeFolderLists(owner, nodes[owner]!, sort, query, delegation, hideChildSessions));
      const lists = owners.get(owner)!;
      if (!lists.shown.includes(ws)) return [];
      return [{ owner, ws, key, sessions: lists.sessions.get(ws.name) ?? [], terminals: lists.terminals.get(ws.name) ?? [] }];
    });
  }, [nodes, workspaces, sort, query, delegation, hideChildSessions]);

  const open = query !== "" || !folded;
  const agg = useMemo(() => {
    void seenRev;
    if (open || !online) return undefined;
    const roots = shown.flatMap(({ owner, sessions }) => sessions.map((session) => ({ nodeId: owner, session })));
    return aggregateStatus(collectSubtreePlaced(roots, delegation), isUnseenCompletion);
  }, [open, online, shown, delegation, seenRev]);
  if (query && shown.length === 0) return null;

  return (
    <section className="group/node-folder flex flex-col gap-0.5">
      <div className="relative flex h-7 items-center gap-1.5 rounded-lg px-(--sidebar-row-content-inset) text-sidebar-muted-foreground text-xs transition-colors hover:bg-sidebar-accent/60">
        <button
          type="button"
          aria-expanded={open}
          onClick={() => setFolded((f) => !f)}
          className="flex min-w-0 flex-1 cursor-pointer items-center gap-2 text-left outline-none"
          title={healthTooltip || (online ? data.node.transport : data.node.error || tr("Offline"))}
        >
          {connecting ? (
            <Spinner className="size-3 shrink-0" />
          ) : (
            <span
              className={cn(
                "size-1.5 shrink-0 rounded-full",
                !online ? "bg-muted-foreground/40" : data.node.pendingBuild ? "bg-warning" : "bg-success",
              )}
            />
          )}
          <span className="min-w-0 truncate font-medium text-[12px] text-sidebar-muted-foreground">{machine.label}</span>
          {machine.nodeId && <PendingUpdateBadge node={data.node} />}
          <span className="flex-1" />
          {agg && <AggregateDot kind={agg} />}
          <ChevronDownIcon className={cn("size-3 shrink-0 opacity-50 transition-transform", !open && "-rotate-90")} />
        </button>
        {online && health && health.memTotalBytes > 0n && (
          <span
            title={healthTooltip}
            className="shrink-0 font-mono text-[10px] text-sidebar-muted-foreground/70 tabular-nums group-focus-within/node-folder:hidden group-hover/node-folder:hidden pointer-coarse:hidden"
          >
            {Math.round(health.cpuPercent)}%·{memPct}%
          </span>
        )}
        <span className="flex items-center gap-0.5 opacity-0 focus-within:opacity-100 group-hover/node-folder:opacity-100 pointer-coarse:opacity-100">
          <Hint label={tr("Add workspace")}>
            <Button variant="ghost" size="icon-xs" onClick={() => setAdding(true)} disabled={!online} aria-label={tr("Add workspace")}>
              <FolderPlusIcon />
            </Button>
          </Hint>
        </span>
      </div>
      {open && (
        <>
          <ul className="flex flex-col gap-0.5">
            {shown.map(({ owner, ws, key, sessions, terminals }) => (
              <WorkspaceFolder
                key={key}
                nodeId={owner}
                workspace={ws}
                sessions={sessions}
                terminals={terminals}
                delegation={delegation}
                searching={query !== ""}
              />
            ))}
          </ul>
          {online && workspaces.length === 0 && (
            <button
              type="button"
              onClick={() => setAdding(true)}
              className="mx-1 flex h-7 cursor-pointer items-center gap-1.5 rounded-lg px-2 text-sidebar-muted-foreground/80 text-xs transition-colors hover:bg-sidebar-accent hover:text-sidebar-foreground"
            >
              <PlusIcon className="size-3.5 shrink-0" />
              <span>{tr("Add workspace directory")}</span>
            </button>
          )}
          {connecting && !query && <p className="px-(--sidebar-row-content-inset) py-1 text-muted-foreground text-xs">{data.node.phase}…</p>}
          {data.node.state === NodeState.OFFLINE && !query && (
            <p
              className={cn(
                "break-words px-(--sidebar-row-content-inset) py-1 text-xs",
                data.node.error ? "text-destructive-foreground" : "text-muted-foreground",
              )}
            >
              {data.node.error ||
                (data.node.lastSeenTime ? tr("Offline · last online {0}", formatClock(timestampDate(data.node.lastSeenTime))) : tr("Offline"))}
            </p>
          )}
        </>
      )}
      <WorkspaceDialog
        nodeId={nodeId}
        initialMachine={machine.key}
        open={adding}
        onOpenChange={setAdding}
        onCreated={(workspace, runner) => void navigate({ to: "/", search: { node: runner, workspace } })}
      />
    </section>
  );
}
