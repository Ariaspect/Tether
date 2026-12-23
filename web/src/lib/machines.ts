import type { Workspace } from "@tether/proto/node/v1/workspace";
import type { NodeData } from "~/state/store";
import { tr } from "./i18n";

export interface UnifiedWorkspace {
  key: string;
  runnerNodeId: string;
  workspace: Workspace;
  mode: "local" | "hub";
}

export interface Machine {
  key: string;
  label: string;
  nodeId?: string;
  host?: string;
  workspaces: UnifiedWorkspace[];
}

/** Display groups only. RPCs always use the original runner and resource name. */
export function machines(nodes: Record<string, NodeData>, order: string[], hosts: string[] = []) {
  const groups = new Map<string, Machine>();
  const aliases = new Map<string, string>();
  for (const id of order) {
    const node = nodes[id]!.node;
    const key = "node:" + id;
    groups.set(key, { key, label: node.entryHost ? tr("This hub") : node.title, nodeId: id, workspaces: [] });
    if (node.sshHost && !node.wslDistro) aliases.set("ssh:" + node.sshHost, key);
  }
  function group(target: string) {
    const key = aliases.get(target) ?? target;
    if (!groups.has(key)) {
      const host = key.startsWith("ssh:") ? key.slice(4) : undefined;
      groups.set(key, { key, label: host ?? key, host, workspaces: [] });
    }
    return groups.get(key)!;
  }
  for (const host of hosts) group("ssh:" + host);
  for (const id of order) {
    for (const workspace of Object.values(nodes[id]!.workspaces)) {
      const remote = workspace.target && workspace.target !== "local";
      group(remote ? workspace.target : "node:" + id).workspaces.push({
        key: id + "/" + workspace.name, workspace, runnerNodeId: id, mode: remote ? "hub" : "local",
      });
    }
  }
  const first = (m: Machine) => m.nodeId && nodes[m.nodeId]?.node.entryHost ? 0 : 1;
  return [...groups.values()].sort((a, b) => first(a) - first(b));
}
