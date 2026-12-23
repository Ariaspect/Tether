// How a workspace on another machine shows: a chip with the machine's name,
// grey while the node can't reach it, and one banner saying so.

import { ArrowLeftRightIcon, CloudOffIcon, CloudIcon } from "lucide-react";
import { useEffect, useState } from "react";

import type { Workspace } from "@tether/proto/node/v1/workspace";

import { Hint } from "~/components/ui/hint";
import { tr } from "~/lib/i18n";
import { cn } from "~/lib/utils";

/** The ssh host a workspace's files are on, "" for one on its node. */
export function remoteHost(workspace: Workspace | undefined): string {
  const target = workspace?.target ?? "";
  return target.startsWith("ssh:") ? target.slice("ssh:".length) : "";
}

/** Where the workspace is: host:path on another machine, else its path. */
export function workspaceLocation(workspace: Workspace): string {
  const host = remoteHost(workspace);
  return host ? `${host}:${workspace.path}` : workspace.path;
}

/** Whether the node's last check found the workspace's machine unreachable. */
export function hostUnreachable(workspace: Workspace | undefined): boolean {
  return !!workspace?.targetStatus && !workspace.targetStatus.reachable;
}

/** A chip naming the machine of a remote workspace; nothing for a local one. */
export function RemoteHostChip({ workspace, className }: { workspace: Workspace; className?: string }) {
  const host = remoteHost(workspace);
  if (workspace.target.startsWith("node:")) return <span className={cn("text-muted-foreground text-xs", className)}>{tr("Runs on hub")}</span>;
  if (!host) return null;
  const down = hostUnreachable(workspace);
  const label = down
    ? tr("{0} can't be reached: {1}", host, workspace.targetStatus!.error)
    : tr("Files on {0} ({1}); agents run on the hub", host, workspace.path);
  return (
    <Hint label={label} side="bottom">
      <span
        aria-label={label}
        className={cn(
          "inline-flex min-w-0 shrink items-center gap-1 rounded-md border px-1.5 py-px font-mono text-[10px] leading-4",
          down
            ? "border-border/60 text-muted-foreground/60"
            : "border-primary/25 bg-primary/8 text-primary",
          className,
        )}
      >
        {down ? <CloudOffIcon className="size-2.5 shrink-0" /> : <ArrowLeftRightIcon className="size-2.5 shrink-0" />}
        <span className="truncate">{host}</span>
      </span>
    </Hint>
  );
}

/** One banner for a workspace whose machine can't be reached; nothing otherwise. */
export function RemoteHostBanner({ workspace }: { workspace: Workspace }) {
  const down = hostUnreachable(workspace);
  const node = workspace.target.startsWith("node:");
  const [lost, setLost] = useState<string>();
  useEffect(() => {
    if (down && node) {
      setLost(workspace.target);
    } else if (lost) {
      const timer = setTimeout(() => setLost(undefined), 4000);
      return () => clearTimeout(timer);
    }
  }, [down, node, workspace.target, lost]);
  if (!down) {
    if (!node || lost !== workspace.target || !workspace.targetStatus?.reachable) return null;
    return (
      <div role="status" className="flex shrink-0 items-center gap-2 border-b px-3 py-2 text-muted-foreground text-xs">
        <CloudIcon className="size-3.5" />
        {tr("Reconnected. Check command results before retrying.")}
      </div>
    );
  }
  const host = remoteHost(workspace) || workspace?.target.slice(5);
  return (
    <div
      role="status"
      className="flex shrink-0 items-start gap-2 border-warning/30 border-b bg-warning/10 px-3 py-2 text-warning-foreground text-xs sm:px-4"
    >
      <CloudOffIcon className="mt-px size-3.5 shrink-0" />
      <span className="min-w-0">
        {node
          ? tr("Reconnecting to {0}. Remote commands may still be running. Check their status before retrying.", host)
          : tr("{0} can't be reached: {1}. The session is kept; its tools fail until {0} is back.", host, workspace.targetStatus!.error)}
      </span>
    </div>
  );
}
