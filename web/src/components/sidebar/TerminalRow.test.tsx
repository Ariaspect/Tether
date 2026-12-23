import { create } from "@bufbuild/protobuf";
import { renderToStaticMarkup } from "react-dom/server";
import type { ReactNode } from "react";
import { expect, it, vi } from "vitest";

import { TerminalSchema, TerminalState, type Terminal } from "@tether/proto/node/v1/terminal";
import { tr } from "~/lib/i18n";
import { TerminalRow } from "./TerminalRow";

vi.mock("~/rpc/client", () => ({ nodeApi: () => ({}) }));
vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => vi.fn(),
  useParams: () => ({}),
  Link: ({ children, "aria-label": label }: { children: ReactNode; "aria-label": string }) => <a aria-label={label}>{children}</a>,
}));

function row(nativeMode: string, props: Partial<Pick<Terminal, "state" | "busy" | "attention" | "agent">> = {}, linked = true) {
  const terminal = create(TerminalSchema, { name: "terminals/t", title: "CLI", state: TerminalState.RUNNING, nativeMode, ...props });
  return renderToStaticMarkup(<TerminalRow nodeId="n" terminal={terminal} linkedInset={linked ? 20 : undefined} />);
}

it.each([
  ["live", tr("Live"), tr("Submitted messages and activity sync live")],
  ["history", tr("History"), tr("Completed turns sync from conversation history")],
  ["resume", tr("Resume"), tr("Conversation resumed without live sync")],
  ["standalone", tr("Standalone"), tr("Terminal runs independently of the session")],
])("shows %s on linked terminals", (mode, label, title) => {
  const html = row(mode);
  expect(html).toContain(`>${label}<`);
  expect(html).toContain(`title="${title}"`);
  expect(html).toContain(`aria-label="CLI · ${tr("Original CLI")} · ${title}"`);
});

it("preserves status and hides inactive or unknown modes", () => {
  expect(row("live", { busy: true })).toContain(tr("Command running"));
  expect(row("history", { attention: true })).toContain(tr("The terminal needs attention"));
  const exited = row("live", { state: TerminalState.EXITED });
  expect(exited).toContain(tr("Exited"));
  for (const html of [exited, row("live", {}, false), row(""), row("unknown")]) {
    expect(html).not.toContain(`>${tr("Live")}<`);
  }
});

it("marks Claude live attachment as experimental", () => {
  const html = row("live", { agent: "claude" });
  expect(html).toContain(tr("Experimental Claude Remote Control link. Check the terminal for connection errors."));
});
