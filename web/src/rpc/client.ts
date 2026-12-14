import { Code, ConnectError, createClient, type Client, type Interceptor } from "@connectrpc/connect";
import { createConnectTransport } from "@connectrpc/connect-web";
import type { DescService } from "@bufbuild/protobuf";

import { AuthService, DeviceService, PasswordTOTPService } from "@tether/proto/hub/v1/auth";
import { EventService as HubEventService } from "@tether/proto/hub/v1/event";
import { FleetService } from "@tether/proto/hub/v1/fleet";
import { NodeService } from "@tether/proto/hub/v1/node";
import { OrchestrationService } from "@tether/proto/hub/v1/orchestration";
import { UsageService as HubUsageService } from "@tether/proto/hub/v1/usage";
import { AgentService } from "@tether/proto/node/v1/agent";
import { BrowserService } from "@tether/proto/node/v1/browser";
import { FileService } from "@tether/proto/node/v1/file";
import { GitService } from "@tether/proto/node/v1/git";
import { KnowledgeService } from "@tether/proto/node/v1/knowledge";
import { PortService } from "@tether/proto/node/v1/port";
import { ReviewService } from "@tether/proto/node/v1/review";
import { SessionService } from "@tether/proto/node/v1/session";
import { SystemService } from "@tether/proto/node/v1/system";
import { TerminalService } from "@tether/proto/node/v1/terminal";
import { UsageService } from "@tether/proto/node/v1/usage";
import { WorkspaceService } from "@tether/proto/node/v1/workspace";

import { useAuth } from "~/state/auth";

/**
 * Any call the hub refuses for want of a sign-in signs the client out. A
 * stream is refused in its body, after its response came: its messages are
 * watched for the error that ends them, as the Watch stream is after a
 * revoke.
 */
export const signOutWhenRefused: Interceptor = (next) => async (req) => {
  try {
    const res = await next(req);
    return res.stream ? { ...res, message: signOutOnRefusal(res.message) } : res;
  } catch (err) {
    signOutIfRefused(err);
    throw err;
  }
};

async function* signOutOnRefusal<T>(messages: AsyncIterable<T>): AsyncIterable<T> {
  try {
    yield* messages;
  } catch (err) {
    signOutIfRefused(err);
    throw err;
  }
}

function signOutIfRefused(err: unknown) {
  if (ConnectError.from(err).code === Code.Unauthenticated) useAuth.setState({ me: null });
}

function transport(baseUrl: string) {
  return createConnectTransport({ baseUrl, interceptors: [signOutWhenRefused] });
}

const hubTransport = transport(window.location.origin);

export const hub = {
  auth: createClient(AuthService, hubTransport),
  passwordTOTP: createClient(PasswordTOTPService, hubTransport),
  devices: createClient(DeviceService, hubTransport),
  nodes: createClient(NodeService, hubTransport),
  events: createClient(HubEventService, hubTransport),
  fleet: createClient(FleetService, hubTransport),
  orchestration: createClient(OrchestrationService, hubTransport),
  usage: createClient(HubUsageService, hubTransport),
};

/** Clients of one node's API, which the hub serves under /nodes/{node}/. */
export interface NodeClients {
  agents: Client<typeof AgentService>;
  workspaces: Client<typeof WorkspaceService>;
  sessions: Client<typeof SessionService>;
  terminals: Client<typeof TerminalService>;
  ports: Client<typeof PortService>;
  browser: Client<typeof BrowserService>;
  system: Client<typeof SystemService>;
  files: Client<typeof FileService>;
  git: Client<typeof GitService>;
  knowledge: Client<typeof KnowledgeService>;
  review: Client<typeof ReviewService>;
  usage: Client<typeof UsageService>;
}

const nodeClients = new Map<string, NodeClients>();

/** nodeId is the last segment of the node's resource name. */
export function nodeApi(nodeId: string): NodeClients {
  let clients = nodeClients.get(nodeId);
  if (!clients) {
    const nodeTransport = transport(`${window.location.origin}/nodes/${nodeId}`);
    const make = <S extends DescService>(service: S) => createClient(service, nodeTransport);
    clients = {
      agents: make(AgentService),
      workspaces: make(WorkspaceService),
      sessions: make(SessionService),
      terminals: make(TerminalService),
      ports: make(PortService),
      browser: make(BrowserService),
      system: make(SystemService),
      files: make(FileService),
      git: make(GitService),
      knowledge: make(KnowledgeService),
      review: make(ReviewService),
      usage: make(UsageService),
    };
    nodeClients.set(nodeId, clients);
  }
  return clients;
}
