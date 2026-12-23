import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { PencilIcon, PictureInPicture2Icon, SquareTerminalIcon, XIcon } from "lucide-react";
import { useState } from "react";

import { TerminalState, type Terminal } from "@tether/proto/node/v1/terminal";

import { AgentIcon } from "~/components/AgentIcon";
import { Button } from "~/components/ui/button";
import { confirm } from "~/components/ui/confirm";
import {
  ContextMenu,
  ContextMenuItem,
  ContextMenuPopup,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "~/components/ui/context-menu";
import { Hint } from "~/components/ui/hint";
import { getSetting } from "~/lib/settings";
import { cn, isComposing } from "~/lib/utils";
import { nodeApi } from "~/rpc/client";
import { attempt } from "~/state/toast";
import { tr } from "~/lib/i18n";

function nativeBadge(mode: string, agent: string) {
  switch (mode) {
    case "live":
      if (agent === "claude") {
        return { label: tr("Live"), title: tr("Experimental Claude Remote Control link. Check the terminal for connection errors.") };
      }
      return { label: tr("Live"), title: tr("Submitted messages and activity sync live") };
    case "history":
      return { label: tr("History"), title: tr("Completed turns sync from conversation history") };
    case "resume":
      return { label: tr("Resume"), title: tr("Conversation resumed without live sync") };
    case "standalone":
      return { label: tr("Standalone"), title: tr("Terminal runs independently of the session") };
  }
}

/** A live shell or agent CLI terminal under a workspace in the sidebar. */
export function TerminalRow({ nodeId, terminal, linkedInset }: { nodeId: string; terminal: Terminal; linkedInset?: number }) {
  const linked = linkedInset !== undefined;
  const inset = linked ? { paddingInlineStart: linkedInset } : undefined;
  const params = useParams({ strict: false });
  const navigate = useNavigate();
  const [renaming, setRenaming] = useState(false);
  const id = terminal.name.slice("terminals/".length);
  const active = params.node === nodeId && params.terminal === id;
  const exited = terminal.state === TerminalState.EXITED;

  const badge = linked && !exited ? nativeBadge(terminal.nativeMode, terminal.agent) : undefined;

  const rename = (title: string) => {
    setRenaming(false);
    if (!title || title === terminal.title) return;
    void attempt(tr("Couldn't rename the terminal"), () => nodeApi(nodeId).terminals.updateTerminal({ name: terminal.name, title }));
  };

  const close = async () => {
    if (getSetting("confirmTerminalClose") && terminal.state === TerminalState.RUNNING) {
      const ok = await confirm({
        title: tr("Close terminal \"{0}\"?", terminal.title),
        description: tr("Processes running in it will be ended."),
        action: tr("Close"),
        destructive: true,
      });
      if (!ok) return;
    }
    const done = await attempt(tr("Couldn't close the terminal"), () => nodeApi(nodeId).terminals.killTerminal({ name: terminal.name }));
    if (done && active) void navigate({ to: "/" });
  };

  const icon = terminal.agent && !linked ? (
    <AgentIcon agent={terminal.agent} />
  ) : (
    <SquareTerminalIcon className={cn("size-4 shrink-0", terminal.persistent ? "text-clay/80" : "text-sidebar-muted-foreground")} />
  );

  if (renaming) {
    return (
      <li className="flex h-8 list-none items-center gap-2 rounded-lg ps-9 pe-2" style={inset}>
        {icon}
        <input
          autoFocus
          aria-label={tr("Terminal name")}
          defaultValue={terminal.title}
          onFocus={(e) => e.currentTarget.select()}
          onBlur={(e) => rename(e.currentTarget.value.trim())}
          onKeyDown={(e) => {
            if (isComposing(e.nativeEvent) || (e.key !== "Enter" && e.key !== "Escape")) return;
            if (e.key === "Escape") e.currentTarget.value = terminal.title;
            e.currentTarget.blur();
          }}
          className="min-w-0 flex-1 rounded-sm bg-transparent px-1 text-[13px] text-sidebar-foreground outline-none ring-1 ring-ring/50 ring-inset focus:ring-ring"
        />
      </li>
    );
  }

  return (
    <ContextMenu>
      <ContextMenuTrigger
        render={
          <li className="group/row relative list-none [contain-intrinsic-size:auto_2rem] [content-visibility:auto]" />
        }
      >
        <Link
          to="/t/$node/$terminal"
          params={{ node: nodeId, terminal: id }}
          style={inset}
          aria-label={linked ? [terminal.title, tr("Original CLI"), badge?.title].filter(Boolean).join(" · ") : undefined}
          className={cn(
            "flex h-8 items-center gap-2 rounded-lg ps-9 pe-2 text-[13px] outline-none transition-colors hover:bg-sidebar-accent focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset",
            active
              ? "bg-sidebar-selected font-medium text-sidebar-foreground not-dark:ring-1 not-dark:ring-sidebar-border/70 not-dark:ring-inset hover:bg-sidebar-selected"
              : "text-sidebar-foreground/85",
          )}
        >
          {icon}
          <span
            className={cn("min-w-0 flex-1 truncate", exited && "text-sidebar-muted-foreground line-through")}
            title={terminal.title}
            onDoubleClick={active ? () => setRenaming(true) : undefined}
          >
            {terminal.title}
          </span>
          {badge && (
            <span title={badge.title} className="shrink-0 rounded bg-sidebar-accent px-1 text-2xs text-sidebar-foreground/80">
              {badge.label}
            </span>
          )}
          <span className={cn("flex shrink-0 items-center gap-1.5 group-focus-within/row:invisible group-hover/row:invisible", badge && "min-w-4 justify-end")}>
            {exited ? (
              <span className="text-2xs text-sidebar-muted-foreground">{tr("Exited")}</span>
            ) : terminal.attention ? (
              <span
                title={terminal.attentionReason || tr("The terminal needs attention")}
                className="size-2 shrink-0 rounded-full bg-warning status-pulse"
                aria-label={tr("The terminal needs attention")}
              />
            ) : terminal.busy ? (
              <span title={tr("Command running")} className="size-1.5 shrink-0 rounded-full bg-clay status-pulse" aria-label={tr("Command running")} />
            ) : null}
            {terminal.agent && !linked && (
              <span title={terminal.persistent ? tr("Persistent tmux original CLI") : tr("Original CLI")}>
                <SquareTerminalIcon
                  className={cn("size-3.5 shrink-0", terminal.persistent ? "text-clay/80" : "text-muted-foreground")}
                  aria-label={tr("Original CLI")}
                />
              </span>
            )}
          </span>
        </Link>
        <span className="pointer-events-none absolute inset-y-0 right-1.5 flex items-center opacity-0 focus-within:pointer-events-auto focus-within:opacity-100 group-hover/row:pointer-events-auto group-hover/row:opacity-100">
          <Hint label={tr("Close terminal")}>
            <Button
              variant="ghost"
              size="icon-xs"
              className="text-sidebar-muted-foreground hover:text-sidebar-foreground"
              aria-label={tr("Close terminal {0}", terminal.title)}
              onClick={() => void close()}
            >
              <XIcon className="size-3.5" />
            </Button>
          </Hint>
        </span>
      </ContextMenuTrigger>
      <ContextMenuPopup className="w-48">
        <ContextMenuItem onClick={() => setRenaming(true)}>
          <PencilIcon />{tr("Rename")}</ContextMenuItem>
        <ContextMenuItem onClick={() => window.open(`/t/${nodeId}/${id}`, "_blank", "popup,width=960,height=640")}>
          <PictureInPicture2Icon />{tr("Open in new window")}</ContextMenuItem>
        <ContextMenuSeparator />
        <ContextMenuItem variant="destructive" onClick={() => void close()}>
          <XIcon />{tr("Close terminal")}</ContextMenuItem>
      </ContextMenuPopup>
    </ContextMenu>
  );
}
