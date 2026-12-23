import { useMemo } from "react";

import { useSetting } from "~/lib/settings";
import { useAppStore } from "~/state/store";

import { allSessions, matchesSession, sessionKey, shelves, subtreeStats, type DelegationIndex, type Placed } from "./model";
import { SessionRow } from "./SessionRow";
import { SessionTreeBranch } from "./WorkspaceFolder";
import { tr } from "~/lib/i18n";

/** The groups above the machines: pinned sessions, then those working or waiting, from every machine. */
export function SessionShelves({ query, delegation }: { query: string; delegation: DelegationIndex }) {
  const nodes = useAppStore((s) => s.nodes);
  const nodeOrder = useAppStore((s) => s.nodeOrder);
  const sort = useSetting("sessionSort");
  const runningShelf = useSetting("runningShelf");
  const hideChildSessions = useSetting("hideChildSessions");
  const { pinned, running } = useMemo(() => {
    const all = allSessions(nodes, nodeOrder).filter(
      (p) => matchesSession(p.nodeId, p.session, query, delegation) && (!hideChildSessions || query !== "" || !delegation.nested.has(sessionKey(p.nodeId, p.session.name))),
    );
    return shelves(all, sort, runningShelf);
  }, [nodes, nodeOrder, sort, runningShelf, query, hideChildSessions, delegation]);
  return (
    <>
      <Shelf title={tr("Pin")} sessions={pinned} delegation={delegation} searching={query !== ""} />
      <Shelf title={tr("in progress")} sessions={running} roleDelegation={delegation} />
    </>
  );
}

function Shelf({
  title,
  sessions,
  delegation,
  roleDelegation,
  searching = false,
}: {
  title: string;
  sessions: Placed[];
  delegation?: DelegationIndex;
  roleDelegation?: DelegationIndex;
  searching?: boolean;
}) {
  if (sessions.length === 0) return null;
  return (
    <section className="flex flex-col gap-0.5" aria-label={title}>
      <h2 className="flex h-8 items-center px-(--sidebar-row-content-inset) font-medium text-muted-foreground text-xs uppercase tracking-wide">
        {title}
      </h2>
      <ul className="flex flex-col gap-px">
        {sessions.map((p) => {
          const key = sessionKey(p.nodeId, p.session.name);
          return delegation ? (
            <SessionTreeBranch
              key={key}
              placed={p}
              parentNodeId={p.nodeId}
              delegation={delegation}
              depth={0}
              isLastChild={false}
              searching={searching}
              place
            />
          ) : (
            <SessionRow
              key={key}
              nodeId={p.nodeId}
              session={p.session}
              place
              showRole
              roleChildCount={roleDelegation ? subtreeStats(key, roleDelegation).total : 0}
            />
          );
        })}
      </ul>
    </section>
  );
}
