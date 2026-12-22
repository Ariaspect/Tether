import { create } from "@bufbuild/protobuf";
import { timestampDate } from "@bufbuild/protobuf/wkt";
import { PlusIcon } from "lucide-react";
import { useCallback, useEffect, useState } from "react";

import { NodeKind, NodeState } from "@tether/proto/hub/v1/node";
import {
  FleetConfigSchema,
  RemoteFileWritePolicy,
  type FleetConfig,
} from "@tether/proto/node/v1/system";

import { pendingUpdate } from "~/components/NodeUpdate";
import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { confirm } from "~/components/ui/confirm";
import { Dialog, DialogPopup } from "~/components/ui/dialog";
import { Spinner } from "~/components/ui/spinner";
import { formatClock } from "~/lib/format";
import { getSetting } from "~/lib/settings";
import { cn } from "~/lib/utils";
import { hub } from "~/rpc/client";
import { useAppStore, type NodeData } from "~/state/store";
import { attempt, toast } from "~/state/toast";

import { AddNodeForm } from "./AddNodeForm";
import { ChoiceSelect } from "./controls";
import { SettingsRow, SettingsSection } from "./SettingsSection";
import { tr } from "~/lib/i18n";

export function MachineSettings() {
  const order = useAppStore((s) => s.nodeOrder);
  const [adding, setAdding] = useState(false);
  return (
    <div className="flex flex-col gap-8">
      <SettingsSection
        id="machines"
        title={tr("Machine")}
        action={
          <Button size="xs" variant="outline" onClick={() => setAdding(true)}>
            <PlusIcon />{tr("Add machine")}</Button>
        }
      >
        {order.map((id) => (
          <MachineRow key={id} nodeId={id} />
        ))}
        <Dialog open={adding} onOpenChange={setAdding}>
          <DialogPopup className="sm:max-w-lg">
            <AddNodeForm onDone={() => setAdding(false)} />
          </DialogPopup>
        </Dialog>
      </SettingsSection>
      <CrossMachineFileSection />
    </div>
  );
}

function normalizeRemoteWritePolicy(p: RemoteFileWritePolicy): RemoteFileWritePolicy {
  return p === RemoteFileWritePolicy.UNSPECIFIED ? RemoteFileWritePolicy.PROMPT : p;
}

function CrossMachineFileSection() {
  const [config, setConfig] = useState<FleetConfig>(() => create(FleetConfigSchema));
  const [saving, setSaving] = useState(false);

  const load = useCallback(async () => {
    const res = await attempt(tr("Couldn't load file transfer settings"), () => hub.fleet.getFleetConfig({}));
    if (res?.config) {
      setConfig(res.config);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const policy = normalizeRemoteWritePolicy(config.remoteFileWritePolicy);

  const onChange = async (nextPolicy: RemoteFileWritePolicy) => {
    if (saving || nextPolicy === policy) return;
    setSaving(true);
    const fresh = await attempt(tr("Couldn't load file transfer settings"), () => hub.fleet.getFleetConfig({}));
    const base = fresh?.config ?? config;
    const res = await attempt(tr("Couldn't save file transfer settings"), () =>
      hub.fleet.updateFleetConfig({
        config: create(FleetConfigSchema, {
          globalInstructions: base.globalInstructions,
          skills: base.skills,
          pluginDefaults: base.pluginDefaults,
          remoteFileWritePolicy: nextPolicy,
        }),
      }),
    );
    setSaving(false);
    if (!res?.config) return;
    setConfig(res.config);
    const failed = Object.entries(res.syncErrors);
    if (failed.length > 0) {
      toast(
        tr("Saved on Hub, but some nodes failed to sync"),
        failed.map(([id, err]) => `${id}: ${err}`).join("; "),
        { tone: "warning", duration: 5000 },
      );
    } else {
      toast(tr("File transfer policy saved"), tr("Synced to connected nodes"), { tone: "success", duration: 2000 });
    }
  };

  return (
    <SettingsSection id="cross-machine-files" title={tr("Cross-machine file transfer")}>
      <SettingsRow
        id="remote-file-write-policy"
        title={tr("Writes to another machine")}
        description={tr("Reading or pulling files from any workspace never asks for approval. Choose what happens when a session pushes files or directories to a workspace on another machine.")}
        control={
          <ChoiceSelect
            value={policy}
            onValueChange={(v) => void onChange(v)}
            aria-label={tr("Writes to another machine")}
            options={[
              { value: RemoteFileWritePolicy.PROMPT, label: tr("Ask for approval"), disabled: saving },
              { value: RemoteFileWritePolicy.ALLOW, label: tr("Allow automatically"), disabled: saving },
              { value: RemoteFileWritePolicy.DENY, label: tr("Deny"), disabled: saving },
            ]}
          />
        }
      />
    </SettingsSection>
  );
}

function nodeKindLabel(node: NodeData["node"]): string {
  switch (node.kind) {
    case NodeKind.LOCAL:
      return tr("This machine");
    case NodeKind.REVERSE:
      return tr("Connects in");
    case NodeKind.SSH:
      return "SSH";
    default:
      if (node.entryHost) return tr("This machine");
      return node.transport === "reverse" ? tr("Connects in") : "SSH";
  }
}

function MachineRow({ nodeId }: { nodeId: string }) {
  const { node } = useAppStore((s) => s.nodes[nodeId]!);
  const isReverse = node.kind === NodeKind.REVERSE;

  const remove = async () => {
    const yes =
      !getSetting("confirmDelete") ||
      (await confirm({
        title: tr("Remove \"{0}\"?", node.title),
        description: isReverse
          ? tr("Revokes the node's connection key and disconnects it now; the node program and sessions on the machine are kept, and it can join again later.")
          : tr("The node program and sessions on the machine are kept; you can add it again later."),
        action: tr("Remove"),
        destructive: true,
      }));
    if (yes) void attempt(tr("Couldn't remove the machine"), () => hub.nodes.removeNode({ name: node.name }));
  };

  return (
    <SettingsRow
      id={`machine-${nodeId}`}
      title={
        <>
          {node.state === NodeState.CONNECTING ? (
            <Spinner className="size-3" />
          ) : (
            <span className={cn("size-1.5 rounded-full", node.state === NodeState.ONLINE ? "bg-success" : "bg-muted-foreground/40")} />
          )}
          {node.title}
          <Badge variant="outline">{nodeKindLabel(node)}</Badge>
        </>
      }
      description={<MachineState node={node} />}
      control={
        !node.entryHost && (
          <Button size="xs" variant="ghost" className="text-destructive-foreground" onClick={() => void remove()}>{tr("Remove")}</Button>
        )
      }
    />
  );
}

function MachineState({ node }: { node: NodeData["node"] }) {
  switch (node.state) {
    case NodeState.ONLINE: {
      const i = node.info!;
      const parts = [`${i.os}/${i.arch}`, tr("Node {0}", i.version), `${i.user}@${i.hostname}`];
      if (node.keyFingerprint) parts.push(node.keyFingerprint);
      else if (node.transport) parts.push(node.transport);
      const update = pendingUpdate(node);
      return (
        <span className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
          <span>{parts.join(" · ")}</span>
          {update && <span className="text-warning-foreground">{update}</span>}
        </span>
      );
    }
    case NodeState.CONNECTING:
      return `${node.phase}…`;
    default: {
      const meta: string[] = [];
      if (node.lastSeenTime) meta.push(tr("Last online {0}", formatClock(timestampDate(node.lastSeenTime))));
      if (node.keyFingerprint) meta.push(node.keyFingerprint);
      return (
        <span className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
          {node.error ? (
            <span className="text-destructive-foreground">{node.error}</span>
          ) : (
            <span>{tr("Offline")}</span>
          )}
          {meta.length > 0 && <span className="font-mono text-muted-foreground text-xs">{meta.join(" · ")}</span>}
        </span>
      );
    }
  }
}
