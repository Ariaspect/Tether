// The IDE window (docs/ide.md §16): the app's other face, which "IDE ↗" in a
// conversation switches the whole window to, laid out as Cursor's and VS
// Code's workbench, and "Agents 窗口 ↗" switches back from. Without a
// project it shows the welcome page.

import { Link, useNavigate } from "@tanstack/react-router";
import { FolderOpenIcon, FolderPlusIcon, MonitorIcon, ServerIcon } from "lucide-react";
import { useEffect, useState } from "react";

import { NodeState } from "@tether/proto/hub/v1/node";

import { InIdeWindow } from "~/components/ide/context";
import { ProjectPicker, useProjects } from "~/components/ide/ProjectPicker";
import { ideLink, type IdePlace } from "~/components/ide/route";
import { StatusBar, TitleBar } from "~/components/ide/WindowBars";
import { Workbench } from "~/components/ide/Workbench";
import { useOpenSettings } from "~/components/settings/navigation";
import { Button } from "~/components/ui/button";
import { Spinner } from "~/components/ui/spinner";
import { WorkspaceDialog } from "~/components/WorkspaceDialog";
import { useIsMobile } from "~/hooks/useMediaQuery";
import { registerAddWorkspaceOpener, registerProjectPickerOpener, useIdeCommands } from "~/lib/commands";
import { useSetting } from "~/lib/settings";
import { useAppStore, useNode } from "~/state/store";
import { toast } from "~/state/toast";
import { tr } from "~/lib/i18n";

const RECENT = 5;

/** Waits for sync.ts to deliver a newly created workspace into the store before navigating to it. */
function waitForWorkspace(nodeId: string, workspaceName: string): Promise<boolean> {
  if (useAppStore.getState().nodes[nodeId]?.workspaces[workspaceName]) return Promise.resolve(true);
  return new Promise((resolve) => {
    const unsub = useAppStore.subscribe((s) => {
      if (s.nodes[nodeId]?.workspaces[workspaceName]) {
        clearTimeout(timer);
        unsub();
        resolve(true);
      }
    });
    const timer = setTimeout(() => {
      unsub();
      resolve(false);
    }, 5000);
  });
}

export function IdeWindow({ place }: { place: IdePlace | undefined }) {
  if (useIsMobile()) {
    return (
      <main className="flex flex-1 flex-col items-center justify-center gap-3 bg-background p-6 text-center text-sm">
        <MonitorIcon className="size-6 text-muted-foreground" />
        <p className="text-muted-foreground">{tr("Use the IDE window on a computer")}</p>
        <Button variant="outline" size="sm" render={<Link to="/" />}>{tr("Back to home")}</Button>
      </main>
    );
  }
  return (
    <InIdeWindow value={true}>
      <DesktopWindow place={place} />
    </InIdeWindow>
  );
}

function DesktopWindow({ place }: { place: IdePlace | undefined }) {
  const navigate = useNavigate();
  const [picking, setPicking] = useState(false);
  const [adding, setAdding] = useState<string | null>(null);
  const statusBarVisible = useSetting("ideStatusBarVisible");
  const node = useNode(place?.nodeId ?? "");
  const workspace = place && node?.workspaces[place.workspace];
  const live = useAppStore((s) => s.stream === "live");
  const label = workspace ? `${workspace.title} · ${node!.node.title}` : tr("Open project…");
  const picker = <ProjectPicker label={label} open={picking} onOpenChange={setPicking} />;
  const welcomeCommands = useIdeCommands(undefined);

  const startAddWorkspace = () => {
    const state = useAppStore.getState();
    const online = state.nodeOrder.filter((id) => state.nodes[id]!.node.state === NodeState.ONLINE);
    if (online.length === 0) {
      toast(tr("No machines online"), tr("Connect at least one machine on the Machines page first."), { tone: "error" });
      return;
    }
    setAdding(online.find((id) => state.nodes[id]!.node.entryHost) ?? online[0]!);
  };

  useEffect(() => registerProjectPickerOpener(() => setPicking(true)), []);
  useEffect(() => registerAddWorkspaceOpener(startAddWorkspace), []);

  const openCreated = (nodeId: string, workspaceName: string) => {
    void waitForWorkspace(nodeId, workspaceName).then(() => void navigate(ideLink(nodeId, workspaceName)));
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col bg-background text-foreground">
      {place && workspace ? (
        <Workbench key={`${place.nodeId}/${place.workspace}`} place={place} workspace={workspace} picker={picker} />
      ) : (
        <>
          <TitleBar place={place} commands={welcomeCommands}>
            {picker}
          </TitleBar>
          {place && !live ? (
            <div className="flex flex-1 items-center justify-center">
              <Spinner />
            </div>
          ) : place ? (
            <main className="flex flex-1 flex-col items-center justify-center gap-3 text-muted-foreground text-sm">{tr("Project not found. It may have been removed, or its machine isn't connected yet")}<Button variant="outline" size="sm" onClick={() => setPicking(true)}>{tr("Open another project")}</Button>
            </main>
          ) : (
            <Welcome onOpenProject={() => setPicking(true)} onAddWorkspace={startAddWorkspace} />
          )}
          {statusBarVisible && <StatusBar />}
        </>
      )}
      {adding && (
        <WorkspaceDialog
          nodeId={adding}
          open
          onOpenChange={(open) => !open && setAdding(null)}
          onCreated={(ws, runner) => openCreated(runner, ws)}
        />
      )}
    </div>
  );
}

/** Cursor's welcome page: the mark, three ways in, and the projects worked on last. */
function Welcome({ onOpenProject, onAddWorkspace }: { onOpenProject: () => void; onAddWorkspace: () => void }) {
  const navigate = useNavigate();
  const openSettings = useOpenSettings();
  const projects = useProjects();
  const [all, setAll] = useState(false);
  const card =
    "flex h-[72px] w-40 cursor-pointer flex-col items-start justify-between rounded-lg border border-border/60 bg-card/60 p-3 text-left text-[13px] outline-none transition-colors hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring data-popup-open:bg-accent [&_svg]:size-4 [&_svg]:text-muted-foreground";

  return (
    <main className="pane-scroll flex flex-1 flex-col items-center overflow-y-auto">
      <div className="my-auto flex w-[min(510px,90vw)] flex-col gap-6 py-10">
        <div className="flex flex-col items-start gap-1">
          <div className="flex items-center gap-2.5">
            <img src="/favicon.svg" alt="" className="size-9" />
            <span className="font-semibold text-3xl tracking-tight">Tether</span>
          </div>
          <button type="button" onClick={() => openSettings("general")} className="ms-12 cursor-pointer text-info-foreground text-xs hover:underline">{tr("Settings")}</button>
        </div>
        <div className="flex gap-3">
          <button type="button" className={card} onClick={onOpenProject}>
            <FolderOpenIcon />{tr("Open project")}</button>
          <button type="button" className={card} onClick={onAddWorkspace}>
            <FolderPlusIcon />{tr("Open folder")}</button>
          <button type="button" className={card} onClick={() => void navigate({ to: "/machines" })}>
            <ServerIcon />{tr("Connect machine")}</button>
        </div>
        {projects.length > 0 && (
          <section className="flex flex-col gap-1 text-[13px]">
            <div className="flex items-center justify-between text-muted-foreground text-xs">
              <span>{tr("Recent projects")}</span>
              {projects.length > RECENT && (
                <button type="button" onClick={() => setAll((a) => !a)} className="cursor-pointer hover:text-foreground">
                  {all ? tr("Collapse") : tr("Show all ({0})", projects.length)}
                </button>
              )}
            </div>
            {(all ? projects : projects.slice(0, RECENT)).map((p) => (
              <button
                key={`${p.nodeId}/${p.workspace.name}`}
                type="button"
                onClick={() => void navigate(ideLink(p.nodeId, p.workspace.name))}
                className="-mx-2 flex cursor-pointer items-center gap-4 rounded-md px-2 py-1 text-left outline-none hover:bg-accent focus-visible:bg-accent"
              >
                <span className="shrink-0">
                  {p.workspace.title} <span className="text-muted-foreground">[{p.nodeTitle}]</span>
                </span>
                <span className="ml-auto min-w-0 truncate text-muted-foreground text-xs [direction:rtl]">
                  <bdi>{p.workspace.path}</bdi>
                </span>
              </button>
            ))}
          </section>
        )}
      </div>
    </main>
  );
}
