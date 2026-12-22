import {
  ArrowLeftIcon,
  ArrowRightIcon,
  ArrowUpIcon,
  ChevronRightIcon,
  FolderGit2Icon,
  FolderIcon,
  FolderPlusIcon,
  MonitorIcon,
  PencilIcon,
  ServerIcon,
  SearchIcon,
} from "lucide-react";
import { Fragment, useEffect, useId, useMemo, useRef, useState, type KeyboardEvent, type RefObject } from "react";

import type { BrowseDirectoryResponse } from "@tether/proto/node/v1/workspace";

import { Highlight } from "~/components/CommandPalette";
import { machines } from "~/lib/machines";
import { NodeState } from "@tether/proto/hub/v1/node";
import { workspaceLocation } from "~/components/RemoteHost";
import { Button } from "~/components/ui/button";
import {
  Dialog,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogPanel,
  DialogPopup,
  DialogTitle,
} from "~/components/ui/dialog";
import { Hint } from "~/components/ui/hint";
import { Input } from "~/components/ui/input";
import { InputGroup, InputGroupAddon, InputGroupInput } from "~/components/ui/input-group";
import { Kbd } from "~/components/ui/kbd";
import { Select, SelectItem, SelectPopup, SelectTrigger, SelectValue } from "~/components/ui/select";
import {
  NO_HISTORY,
  browserKey,
  entryToward,
  rankDirectories,
  typeAhead,
  visit,
  type KeyPlace,
  type TypeAhead,
} from "~/components/workspaceBrowser";
import { keysLabel } from "~/lib/keybindings";
import { pathCrumbs } from "~/lib/paths";
import { isMac } from "~/lib/platform";
import { isComposing } from "~/lib/utils";
import { nodeApi } from "~/rpc/client";
import { useAppStore } from "~/state/store";
import { attempt } from "~/state/toast";
import { tr, trx } from "~/lib/i18n";

/** Picks a directory on a node, or makes one, and adds it as a workspace. */
export function WorkspaceDialog({
  nodeId,
  initialMachine,
  open,
  onOpenChange,
  onCreated,
}: {
  nodeId: string;
  initialMachine?: string;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onCreated?: (workspaceName: string, runner: string, machine: string) => void;
}) {
  // The list takes the focus first: a text box would bring up a phone's keyboard, and its input method would take the keys.
  const list = useRef<HTMLDivElement>(null);
  const nodes = useAppStore((s) => s.nodes);
  const order = useAppStore((s) => s.nodeOrder);
  const hub = order.find((id) => nodes[id]!.node.entryHost && nodes[id]!.node.state === NodeState.ONLINE);
  const sshRunner = hub ?? nodeId;
  const [key, setKey] = useState(initialMachine ?? "node:" + nodeId);
  const [local, setLocal] = useState(false);
  const [hosts, setHosts] = useState<string[]>([]);
  useEffect(() => {
    if (!open) return;
    setKey(initialMachine ?? "node:" + nodeId);
    setLocal(localStorage.getItem("workspace-mode") === "local");
    setHosts([]);
    let active = true;
    void attempt(tr("Couldn't read the SSH hosts"), () => nodeApi(sshRunner).workspaces.listSSHHosts({})).then(
      (res) => { if (active && res) setHosts(res.hosts); },
    );
    return () => { active = false; };
  }, [open, nodeId, sshRunner, initialMachine]);
  const options = machines(nodes, order, hosts).filter((m) => m.nodeId
    ? nodes[m.nodeId]?.node.state === NodeState.ONLINE : m.host && (hosts.includes(m.host) || m.key === initialMachine));
  const selected = options.find((m) => m.key === key);
  const browse = selected?.nodeId ?? sshRunner;
  const host = selected?.host ?? "";
  const canRelay = hub && hub !== browse &&
    nodes[hub]?.node.info?.os !== "windows" &&
    nodes[hub]?.node.info?.nodeTargets &&
    nodes[browse]?.node.info?.nodeTargets &&
    nodes[hub]?.agents.some((a) => (a.remoteWorkspaces || a.nodeTargetMcp) && !a.unavailableReason);
  const available = browse && nodes[browse]?.agents.some((a) => !a.unavailableReason);
  const relay = canRelay && (!local || !available);
  const runner = relay ? hub : browse;
  const items = options.map((m) => ({ value: m.key, label: m.label }));
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogPopup className="sm:max-w-lg" initialFocus={list}>
        <DialogHeader>
          <DialogTitle>{tr("Add workspace")}</DialogTitle>
          <DialogDescription>{tr("Choose where the project files live.")}</DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-2 px-6">
          <Select<string> value={key} items={items} onValueChange={(v) => v && setKey(v)}>
            <SelectTrigger size="sm" aria-label={tr("Machine")}><SelectValue /></SelectTrigger>
            <SelectPopup>
              {items.map(({ value, label }) => <SelectItem key={value} value={value}>
                {value === "node:" + hub ? <MonitorIcon /> : <ServerIcon />} {label}
              </SelectItem>)}
            </SelectPopup>
          </Select>
          {canRelay && <div className="flex gap-1">
            {[false, true].map((onMachine) => <button key={String(onMachine)} type="button"
              disabled={onMachine && !available} aria-pressed={onMachine === !relay}
              className="flex-1 rounded-md border p-1 text-sm aria-pressed:bg-accent disabled:opacity-50"
              onClick={() => {
                setLocal(onMachine);
                localStorage.setItem("workspace-mode", onMachine ? "local" : "hub");
              }}>
              {onMachine ? tr("Run on {0}", selected?.label ?? "") : tr("Run on hub")}
            </button>)}
          </div>}
          {canRelay && !available && <p className="text-muted-foreground text-xs">{tr("No agents available on this machine.")}</p>}
          {host && <p className="text-muted-foreground text-xs">{hub ? tr("Runs on hub") : nodes[sshRunner]?.node.title} · SSH</p>}
        </div>
        {selected && browse && runner && <DirectoryBrowser
          key={key}
          nodeId={browse}
          runner={runner}
          target={relay ? key : ""}
          host={host}
          list={list}
          onCancel={() => onOpenChange(false)}
          onDone={(workspace) => {
            onOpenChange(false);
            onCreated?.(workspace, runner, key);
          }}
        />}
      </DialogPopup>
    </Dialog>
  );
}

function DirectoryBrowser({
  runner, target,
  nodeId,
  host,
  list,
  onCancel,
  onDone,
}: {
  nodeId: string;
  host: string;
  runner: string;
  target: string;
  list: RefObject<HTMLDivElement | null>;
  onCancel: () => void;
  onDone: (workspaceName: string) => void;
}) {
  // An ssh host's paths come as host:/abs; only the node itself may be Windows.
  const windows = useAppStore((s) => s.nodes[nodeId]?.node.info?.os === "windows") && host === "";
  const workspaces = useAppStore((s) => s.nodes[runner]?.workspaces);
  const [listing, setListing] = useState<BrowseDirectoryResponse | null>(null);
  const [history, setHistory] = useState(NO_HISTORY);
  /** The highlighted directory's path; the first row is highlighted when it is not listed. */
  const [active, setActive] = useState<string | null>(null);
  const [query, setQuery] = useState("");
  /** The path typed into the path bar while it is a text box. */
  const [typing, setTyping] = useState<string | null>(null);
  /** The name of the folder to make while its form is open. */
  const [folder, setFolder] = useState<string | null>(null);
  const [title, setTitle] = useState("");
  const request = useRef(0);
  const typed = useRef<TypeAhead | null>(null);
  const crumbBar = useRef<HTMLDivElement>(null);
  const id = useId();

  /**
   * Lists target and, once it is listed, moves there in history: to index at,
   * or as a new visit. Resolves to whether it did.
   */
  const go = async (target: string, at?: number) => {
    const seq = ++request.current;
    const res = await attempt(tr("Couldn't open the directory"), () => nodeApi(nodeId).workspaces.browseDirectory({ path: target }));
    // Only the last request counts: over ssh, answers can come back in another order.
    if (!res || seq !== request.current) return false;
    setHistory((h) => (at === undefined ? visit(h, res.path) : { ...h, at }));
    // Going up highlights the way back down.
    if (listing?.path !== res.path) setActive((listing && entryToward(res.entries, listing.path)?.path) ?? null);
    setListing(res);
    setQuery("");
    setTyping(null);
    setFolder(null);
    typed.current = null;
    return true;
  };

  useEffect(() => {
    void go(host === "" ? "" : `${host}:`);
  }, []);

  const ranked = useMemo(() => rankDirectories(listing?.entries ?? [], query), [listing, query]);
  const found = ranked.findIndex((r) => r.entry.path === active);
  const current = found >= 0 ? found : ranked.length > 0 ? 0 : -1;
  const highlighted = ranked[current]?.entry;

  useEffect(() => {
    list.current?.querySelector("[data-active]")?.scrollIntoView({ block: "nearest" });
  }, [list, highlighted]);

  // The path bar shows the end of a long path.
  useEffect(() => {
    const bar = crumbBar.current;
    if (bar) bar.scrollLeft = bar.scrollWidth;
  }, [listing, typing]);

  // On Windows, "/" lists the drives, which is no directory to add or make one in.
  const atDrives = windows && listing?.path === "/";
  const crumbs = listing ? hostCrumbs(listing.path, host, windows) : [];
  const existing = listing && workspaces && Object.values(workspaces).find((w) => target ? w.target === target && w.path === listing.path : !w.target.startsWith("node:") && workspaceLocation(w) === listing.path);

  const use = async () => {
    if (!listing || atDrives) return;
    if (existing) return onDone(existing.name);
    const res = await attempt(tr("Couldn't add the workspace"), () =>
      nodeApi(runner).workspaces.createWorkspace({ target, path: listing.path, title: title.trim() }),
    );
    if (res) onDone(res.workspace!.name);
  };

  const makeFolder = async (name: string) => {
    if (!listing) return;
    const res = await attempt(tr("Couldn't create the folder"), () => nodeApi(nodeId).workspaces.createDirectory({ parent: listing.path, name }));
    if (res && (await go(res.entry!.path))) list.current?.focus();
  };

  const editPath = () => setTyping((t) => t ?? listing?.path ?? "");

  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (isComposing(e.nativeEvent)) return;
    const target = e.target as HTMLElement;
    const place: KeyPlace = target.hasAttribute("data-filter")
      ? "filter"
      : target instanceof HTMLInputElement
        ? "text"
        : target instanceof HTMLButtonElement
          ? "button"
          : "list";
    const action = browserKey(e, place, query, isMac);
    if (!action) return;
    e.preventDefault();
    switch (action) {
      case "up":
        if (listing?.parent) void go(listing.parent);
        break;
      case "enter":
        if (highlighted) void go(highlighted.path);
        break;
      case "previous":
      case "next":
      case "first":
      case "last": {
        const to = { previous: current - 1, next: current + 1, first: 0, last: ranked.length - 1 }[action];
        const row = ranked[Math.max(0, Math.min(ranked.length - 1, to))];
        if (row) setActive(row.entry.path);
        break;
      }
      case "type": {
        const next = typeAhead(
          ranked.map((r) => r.entry.name),
          current,
          typed.current,
          e.key,
          e.timeStamp,
        );
        typed.current = next.state;
        const row = ranked[next.index];
        if (row) setActive(row.entry.path);
        break;
      }
      case "clear":
        // Esc empties the filter before it closes the dialog.
        e.stopPropagation();
        setQuery("");
        setActive(null);
        break;
      case "edit":
        editPath();
        break;
      case "use":
        void use();
        break;
    }
  };

  return (
    <div className="contents" onKeyDown={onKeyDown}>
      <DialogPanel className="flex flex-col gap-3">
        <div className="group/browser flex flex-col gap-2">
          <div className="flex items-center gap-1">
            <Hint label={tr("Go back")}>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={tr("Go back")}
                disabled={history.at <= 0}
                onClick={() => void go(history.paths[history.at - 1]!, history.at - 1)}
              >
                <ArrowLeftIcon />
              </Button>
            </Hint>
            <Hint label={tr("Forward")}>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={tr("Forward")}
                disabled={history.at >= history.paths.length - 1}
                onClick={() => void go(history.paths[history.at + 1]!, history.at + 1)}
              >
                <ArrowRightIcon />
              </Button>
            </Hint>
            <Hint label={tr("Parent folder")}>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={tr("Parent folder")}
                disabled={!listing?.parent}
                onClick={() => listing && void go(listing.parent)}
              >
                <ArrowUpIcon />
              </Button>
            </Hint>
            {typing === null ? (
              <div className="ms-1 flex h-8 min-w-0 flex-1 items-center rounded-lg border border-input bg-background ps-1 sm:h-7 dark:bg-input/32">
                <div ref={crumbBar} className="flex min-w-0 items-center overflow-x-auto [scrollbar-width:none]">
                  {crumbs.map((crumb, i) => (
                    <Fragment key={crumb.path}>
                      {i > 0 && <ChevronRightIcon className="size-3.5 shrink-0 text-muted-foreground/60" />}
                      <button
                        type="button"
                        className="shrink-0 rounded-md px-1.5 py-0.5 text-sm hover:bg-accent aria-[current=location]:font-medium"
                        aria-current={i === crumbs.length - 1 ? "location" : undefined}
                        onClick={() => void go(crumb.path)}
                      >
                        {crumb.label}
                      </button>
                    </Fragment>
                  ))}
                </div>
                {/* Clicking past the folders edits the path, as in Explorer. */}
                <div className="h-full min-w-4 flex-1 cursor-text" onClick={editPath} />
                <Hint label={tr("Edit path ({0})", keysLabel("mod+l"))}>
                  <Button variant="ghost" size="icon-xs" aria-label={tr("Edit path")} onClick={editPath}>
                    <PencilIcon />
                  </Button>
                </Hint>
              </div>
            ) : (
              <form
                className="ms-1 min-w-0 flex-1"
                onSubmit={(e) => {
                  e.preventDefault();
                  void go(typing.trim()).then((went) => went && list.current?.focus());
                }}
              >
                <Input
                  size="sm"
                  autoFocus
                  value={typing}
                  onChange={(e) => setTyping(e.target.value)}
                  onFocus={(e) => e.currentTarget.select()}
                  onBlur={() => setTyping(null)}
                  onKeyDown={(e) => {
                    if (e.key !== "Escape" || isComposing(e.nativeEvent)) return;
                    e.stopPropagation();
                    setTyping(null);
                    list.current?.focus();
                  }}
                  aria-label={tr("Path")}
                  placeholder={tr("Absolute path or ~/…, Enter to go")}
                  className="font-mono text-xs"
                />
              </form>
            )}
          </div>
          <div className="flex items-center gap-2">
            <InputGroup className="flex-1">
              <InputGroupAddon>
                <SearchIcon />
              </InputGroupAddon>
              <InputGroupInput
                size="sm"
                data-filter
                value={query}
                onChange={(e) => {
                  setQuery(e.target.value);
                  setActive(null);
                }}
                role="combobox"
                aria-expanded
                aria-label={tr("Filter subdirectories")}
                aria-controls={`${id}-list`}
                aria-activedescendant={highlighted ? `${id}-${current}` : undefined}
                placeholder={tr("Filter subdirectories")}
              />
            </InputGroup>
            <Button variant="outline" size="sm" disabled={!listing || atDrives || folder !== null} onClick={() => setFolder("")}>
              <FolderPlusIcon />{tr("New folder")}</Button>
          </div>
          {folder !== null && (
            <form
              className="flex items-center gap-2"
              onSubmit={(e) => {
                e.preventDefault();
                void makeFolder(folder.trim());
              }}
            >
              <Input
                size="sm"
                autoFocus
                value={folder}
                onChange={(e) => setFolder(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key !== "Escape" || isComposing(e.nativeEvent)) return;
                  e.stopPropagation();
                  setFolder(null);
                  list.current?.focus();
                }}
                aria-label={tr("New folder name")}
                placeholder={tr("New folder name")}
              />
              <Button type="submit" size="sm" disabled={folder.trim() === ""}>{tr("Create")}</Button>
              <Button type="button" variant="ghost" size="sm" onClick={() => setFolder(null)}>{tr("Cancel")}</Button>
            </form>
          )}
          <div
            ref={list}
            id={`${id}-list`}
            role="listbox"
            aria-label={tr("Subdirectories")}
            tabIndex={0}
            aria-activedescendant={highlighted ? `${id}-${current}` : undefined}
            className="pane-scroll h-64 overflow-y-auto rounded-lg border border-border p-1 outline-none focus-visible:border-ring"
          >
            {ranked.map((row, i) => (
              <div
                key={row.entry.path}
                id={`${id}-${i}`}
                role="option"
                aria-selected={i === current}
                data-active={i === current || undefined}
                onClick={() => void go(row.entry.path)}
                className="flex cursor-default items-center gap-2 rounded-md px-2 py-1.5 text-sm hover:bg-accent/60 group-focus-within/browser:data-active:bg-accent"
              >
                {row.entry.gitRepository ? (
                  <FolderGit2Icon className="size-4 shrink-0 text-primary" />
                ) : (
                  <FolderIcon className="size-4 shrink-0 text-muted-foreground" />
                )}
                <span className="truncate">
                  <Highlight text={row.entry.name} positions={row.positions} />
                </span>
              </div>
            ))}
            {listing && ranked.length === 0 && (
              <p className="px-2 py-6 text-center text-muted-foreground text-xs">{query === "" ? tr("No subdirectories") : tr("No matching subdirectories")}</p>
            )}
          </div>
        </div>
        <label className="flex flex-col gap-1.5">
          <span className="font-medium text-sm">{tr("Workspace name")}</span>
          <Input
            value={existing ? existing.title : title}
            onChange={(e) => setTitle(e.target.value)}
            onKeyDown={(e) => {
              if (e.key !== "Enter" || isComposing(e.nativeEvent)) return;
              e.preventDefault();
              void use();
            }}
            disabled={!listing || atDrives || !!existing}
            placeholder={crumbs.at(-1)?.label}
          />
          {existing && <span className="text-muted-foreground text-xs">{trx("This directory is already the workspace \"{0}\"", existing.title)}</span>}
        </label>
      </DialogPanel>
      <DialogFooter>
        <p className="me-auto flex items-center gap-1 self-center text-muted-foreground text-xs max-sm:hidden">
          <Kbd>\</Kbd>{tr("Parent folder")}{" "}<Kbd>/</Kbd>{tr("Enter · type letters in the list to jump")}</p>
        <Button variant="ghost" onClick={onCancel}>{tr("Cancel")}</Button>
        <Hint label={keysLabel("mod+enter")}>
          <Button onClick={() => void use()} disabled={!listing || atDrives}>
            {existing ? tr("Open this workspace") : tr("Use this directory")}
          </Button>
        </Hint>
      </DialogFooter>
    </div>
  );
}

/** pathCrumbs for a path on the node, or for host:/abs on an ssh host. */
function hostCrumbs(path: string, host: string, windows: boolean) {
  if (host === "") return pathCrumbs(path, windows);
  const prefix = `${host}:`;
  return pathCrumbs(path.slice(prefix.length), false).map((c, i) => ({
    label: i === 0 ? `${host}:/` : c.label,
    path: prefix + c.path,
  }));
}
