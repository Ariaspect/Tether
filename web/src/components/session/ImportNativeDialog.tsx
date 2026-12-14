import { timestampMs } from "@bufbuild/protobuf/wkt";
import { useNavigate } from "@tanstack/react-router";
import { DownloadIcon, ExternalLinkIcon, RefreshCwIcon, TerminalSquareIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";

import type { NativeSession } from "@tether/proto/node/v1/session";

import { AgentIcon } from "~/components/AgentIcon";
import { Button } from "~/components/ui/button";
import { Dialog, DialogDescription, DialogFooter, DialogHeader, DialogPanel, DialogPopup, DialogTitle } from "~/components/ui/dialog";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { formatBytes } from "~/lib/format";
import { cn } from "~/lib/utils";
import { nodeApi } from "~/rpc/client";
import { sessionIdOf, useNode } from "~/state/store";
import { loadTimeline, putSession } from "~/state/sync";
import { attempt, toast } from "~/state/toast";
import { tr, trx } from "~/lib/i18n";

function relativeTime(ms: number): string {
  const mins = Math.floor((Date.now() - ms) / 60_000);
  if (mins < 1) return tr("just now");
  if (mins < 60) return tr("{0} min ago", mins);
  const hrs = Math.floor(mins / 60);
  if (hrs < 24) return tr("{0} h ago", hrs);
  return tr("{0} d ago", Math.floor(hrs / 24));
}

export function ImportNativeDialog({
  open,
  onOpenChange,
  nodeId,
  workspaceName,
  onOpened,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  nodeId: string;
  workspaceName: string;
  onOpened?: (nodeId: string, sessionName: string) => void;
}) {
  const navigate = useNavigate();
  const openSession = (sessionName: string) => {
    if (onOpened) onOpened(nodeId, sessionName);
    else void navigate({ to: "/s/$node/$session", params: { node: nodeId, session: sessionIdOf(sessionName) } });
  };
  const agents = useNode(nodeId)?.agents;
  const [list, setList] = useState<NativeSession[]>([]);
  const [loading, setLoading] = useState(false);
  const [busyId, setBusyId] = useState<string>();
  const [codexCloud, setCodexCloud] = useState(false);
  const [query, setQuery] = useState("");
  const scanId = useRef(0);
  const showCloud = codexCloud && Boolean(workspaceName);
  const needle = query.trim().toLowerCase();
  const visible = needle
    ? list.filter((ns) => [ns.title, ns.nativeId, ns.workspacePath].some((value) => value.toLowerCase().includes(needle)))
    : list;

  const scan = useCallback(async () => {
    const id = ++scanId.current;
    setLoading(true);
    const res = await attempt(tr("Couldn't scan native sessions"), () =>
      nodeApi(nodeId).sessions.discoverNativeSessions({ workspace: workspaceName, codexCloud: showCloud, allLocalCodex: !showCloud }),
    );
    if (id !== scanId.current) return;
    setLoading(false);
    if (res) setList(res.sessions);
  }, [nodeId, workspaceName, showCloud]);

  useEffect(() => {
    if (open) {
      setList([]);
      void scan();
    }
    return () => { scanId.current += 1; };
  }, [open, scan]);

  const doImport = async (ns: NativeSession, refresh = false) => {
    const key = `${ns.agent}:${ns.nativeId}`;
    setBusyId(key);
    const res = await attempt(refresh ? tr("Couldn't refresh the sync") : tr("Couldn't import the session"), () =>
      nodeApi(nodeId).sessions.importNativeSession({
        workspace: workspaceName,
        agent: ns.agent,
        nativeId: ns.nativeId,
        codexCloud: ns.codexCloud,
        autoWorkspace: ns.agent === "codex" && !ns.codexCloud,
        refresh,
      }),
    );
    setBusyId(undefined);
    if (!res?.session) return;
    putSession(nodeId, res.session);
    if (ns.codexCloud) {
      toast(tr("Codex Cloud thread connected"), undefined, { tone: "success", duration: 2500 });
    } else if (refresh) {
      void loadTimeline(nodeId, res.session.name);
      toast(tr("Native session synced"), tr("{0} new records", res.importedItems), { tone: "success", duration: 2500 });
    } else {
      toast(tr("Native session imported"), tr("Loaded {0} records; you can continue the conversation right away", res.importedItems), { tone: "success", duration: 3000 });
    }
    onOpenChange(false);
    openSession(res.session.name);
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogPopup className="max-w-xl">
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2">
            <TerminalSquareIcon className="size-4 text-clay" />{tr("Find existing sessions")}</DialogTitle>
          <DialogDescription>{showCloud
            ? tr("Browse Cloud threads from the ChatGPT account signed in on this node. Follow-ups run in the original Cloud environment.")
            : tr("Find Codex sessions across this node. Importing one registers its original workspace if needed.")}</DialogDescription>
        </DialogHeader>
        <DialogPanel className="flex flex-col gap-3">
          {workspaceName && <div className="flex gap-2">
            {[false, true].map((cloud) => (
              <Button key={String(cloud)} size="xs" variant={codexCloud === cloud ? "default" : "outline"} aria-pressed={codexCloud === cloud} disabled={busyId !== undefined} onClick={() => {
                if (cloud === codexCloud) return;
                scanId.current += 1;
                setList([]);
                setLoading(true);
                setQuery("");
                setCodexCloud(cloud);
              }}>{cloud ? tr("Codex Cloud") : tr("Local CLI sessions")}</Button>
            ))}
          </div>}
          <Input
            aria-label={tr("Search by title, session ID, or path")}
            placeholder={tr("Search by title, session ID, or path")}
            value={query}
            onChange={(event) => setQuery(event.target.value)}
          />
          <div className="flex items-center justify-between text-xs text-muted-foreground">
            <span>{showCloud ? trx("Found {0} Cloud threads", visible.length) : trx("Found {0} native local sessions", visible.length)}</span>
            <Button variant="ghost" size="xs" disabled={loading} onClick={() => void scan()}>
              <RefreshCwIcon className={cn("size-3.5", loading && "animate-spin")} />{tr("Scan again")}</Button>
          </div>
          {loading && list.length === 0 ? (
            <div className="flex h-36 items-center justify-center">
              <Spinner />
            </div>
          ) : visible.length === 0 ? (
            <div className="rounded-xl border border-border bg-muted/35 px-4 py-8 text-center text-muted-foreground text-xs">{needle ? tr("No sessions match your search.") : showCloud ? tr("No Codex Cloud threads found.") : tr("No native agent sessions found.")}</div>
          ) : (
            <ul className="flex max-h-80 flex-col gap-2 overflow-y-auto pe-0.5">
              {visible.map((ns) => {
                const key = `${ns.agent}:${ns.nativeId}`;
                const busy = busyId === key;
                const updatedMs = ns.updateTime ? timestampMs(ns.updateTime) : 0;
                return (
                  <li
                    key={key}
                    className="flex flex-col gap-2 rounded-xl border border-border bg-card p-3 sm:flex-row sm:items-center"
                  >
                    <div className="flex min-w-0 flex-1 items-start gap-2.5">
                      <AgentIcon agent={ns.agent} className="mt-0.5 size-4 shrink-0" />
                      <div className="min-w-0 flex-1">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="truncate font-medium text-foreground text-sm">{ns.title || ns.nativeId}</span>
                          {ns.activeWrite && (
                            <span className="rounded-full bg-warning-surface px-1.5 py-0.5 text-[10px] font-medium text-warning-foreground">{ns.codexCloud ? tr("Running") : tr("Writing")}</span>
                          )}
                          {ns.alreadyImported && (
                            <span className="rounded-full bg-accent px-1.5 py-0.5 text-[10px] text-muted-foreground">{ns.codexCloud ? tr("Connected") : tr("Imported")}</span>
                          )}
                        </div>
                        <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[11px] text-muted-foreground tabular-nums">
                          <span>{agents?.find((a) => a.id === ns.agent)?.title ?? ns.agent}</span>
                          {ns.workspacePath && <span className="truncate" title={ns.workspacePath}>{ns.workspacePath}</span>}
                          {ns.turnCount > 0 && <span>{trx("· {0} turns", ns.turnCount)}</span>}
                          {ns.sizeBytes > 0n && <span>· {formatBytes(Number(ns.sizeBytes))}</span>}
                          {updatedMs > 0 && <span>· {relativeTime(updatedMs)}</span>}
                        </div>
                      </div>
                    </div>
                    <div className="flex shrink-0 items-center justify-end gap-1.5">
                      {ns.codexCloud ? (
                        <Button size="xs" disabled={busy} onClick={() => void doImport(ns)}>
                          <ExternalLinkIcon className="size-3" />
                          {busy ? tr("Connecting…") : ns.alreadyImported ? tr("Open") : tr("Connect Cloud thread")}
                        </Button>
                      ) : ns.alreadyImported && ns.importedSession ? (
                        <>
                          <Button
                            variant="outline"
                            size="xs"
                            disabled={busy}
                            onClick={() => void doImport(ns, true)}
                          >
                            <RefreshCwIcon className={cn("size-3", busy && "animate-spin")} />{tr("Sync latest")}</Button>
                          <Button
                            size="xs"
                            onClick={() => {
                              onOpenChange(false);
                              openSession(ns.importedSession);
                            }}
                          >
                            <ExternalLinkIcon className="size-3" />{tr("Open")}</Button>
                        </>
                      ) : (
                        <Button size="xs" disabled={busy} onClick={() => void doImport(ns, false)}>
                          <DownloadIcon className="size-3" />
                          {busy ? tr("Importing…") : tr("Import and take over")}
                        </Button>
                      )}
                    </div>
                  </li>
                );
              })}
            </ul>
          )}
        </DialogPanel>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>{tr("Close")}</Button>
        </DialogFooter>
      </DialogPopup>
    </Dialog>
  );
}
