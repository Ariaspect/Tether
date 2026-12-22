import { create } from "@bufbuild/protobuf";
import { describe, expect, it } from "vitest";
import { NodeSchema } from "@tether/proto/hub/v1/node";
import { WorkspaceSchema } from "@tether/proto/node/v1/workspace";
import type { NodeData } from "~/state/store";
import { machines } from "./machines";

function data(title: string, targets: string[], sshHost = "", wslDistro = "") {
  const node = create(NodeSchema, { title, entryHost: title === "hub", sshHost, wslDistro });
  const workspaces = Object.fromEntries(targets.map((target, i) => {
    const name = "workspaces/" + i;
    return [name, create(WorkspaceSchema, { name, path: "/project", target })];
  }));
  return { node, workspaces } as NodeData;
}

describe("machine groups", () => {
  it("keeps runner keys unique and a Windows machine separate from its distributions", () => {
    const nodes = {
      win: data("win", [""], "win"),
      linux: data("linux", [""], "win", "Ubuntu"),
      hub: data("hub", ["node:win", "ssh:win", "node:linux", "ssh:other"]),
    };
    const result = machines(nodes, Object.keys(nodes), ["win", "other", "other"]);
    expect(result.map((m) => m.key)).toEqual(["node:hub", "node:win", "node:linux", "ssh:other"]);
    expect(result[1]!.workspaces.map((w) => w.key)).toEqual(["win/workspaces/0", "hub/workspaces/0", "hub/workspaces/1"]);
    expect(result[2]!.workspaces.map((w) => w.runnerNodeId)).toEqual(["linux", "hub"]);
    expect(result[1]!.workspaces[2]!.workspace.target).toBe("ssh:win");
  });

  it("preserves the owner when a destination disappears or the entry has no runner", () => {
    const result = machines({ a: data("a", ["node:gone", "ssh:server"]) }, ["a"]);
    expect(result.map((m) => m.key)).toEqual(["node:a", "node:gone", "ssh:server"]);
    expect(result[1]!.workspaces[0]!.runnerNodeId).toBe("a");
  });
});
