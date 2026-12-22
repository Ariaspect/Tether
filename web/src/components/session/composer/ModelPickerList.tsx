// Adapted from t3code (MIT License, see web/LICENSE-t3code): apps/web/src/components/chat/ModelPickerContent.tsx, ModelListRow.tsx.

import { CheckIcon, SearchIcon } from "lucide-react";
import { useEffect, useRef, type KeyboardEvent, type RefObject } from "react";

import type { Agent, AgentModel } from "@tether/proto/node/v1/agent";

import { AgentIcon } from "~/components/AgentIcon";
import { shortModelTitle } from "~/lib/agentOptions";
import { cn } from "~/lib/utils";

import { Hint } from "~/components/ui/hint";
import { tr, trx } from "~/lib/i18n";

export type Row =
  | { key: string; kind: "model"; agent: Agent; model: AgentModel }
  | { key: string; kind: "custom"; agent: Agent; id: string }
  | { key: string; kind: "more"; count: number; open: boolean };

export const rowKey = (agent: string, model: string) => `${agent}\n${model}`;

const modelRow = (agent: Agent, model: AgentModel): Row => ({
  key: rowKey(agent.id, model.id),
  kind: "model",
  agent,
  model,
});

/**
 * The list's rows: the agent's models with hidden ones behind "show more";
 * while searching, matches across every agent offered, or the typed id itself
 * where the agent takes any model.
 */
export function listRows(agent: Agent, searchable: Agent[], query: string, showHidden: boolean): Row[] {
  const q = query.trim().toLowerCase();
  if (q) {
    const found = searchable.flatMap((a) =>
      a.models.filter((m) => `${m.title} ${m.id}`.toLowerCase().includes(q)).map((m) => modelRow(a, m)),
    );
    if (found.length > 0 || !agent.customModels) return found;
    return [{ key: rowKey(agent.id, query.trim()), kind: "custom", agent, id: query.trim() }];
  }
  const visible = agent.models.filter((m) => !m.hidden).map((m) => modelRow(agent, m));
  const hidden = agent.models.filter((m) => m.hidden).map((m) => modelRow(agent, m));
  if (hidden.length === 0) return visible;
  return [...visible, { key: "more", kind: "more", count: hidden.length, open: showHidden }, ...(showHidden ? hidden : [])];
}

export function ModelPickerList({
  rows,
  query,
  onQuery,
  highlight,
  selected,
  onPick,
  onKeyDown,
  searchRef,
  empty,
}: {
  rows: Row[];
  query: string;
  onQuery: (q: string) => void;
  highlight: string | undefined;
  selected: string;
  onPick: (row: Row) => void;
  onKeyDown: (e: KeyboardEvent<HTMLInputElement>) => void;
  searchRef: RefObject<HTMLInputElement | null>;
  empty: string;
}) {
  const listRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (highlight) listRef.current?.querySelector(`[data-row="${CSS.escape(highlight)}"]`)?.scrollIntoView({ block: "nearest" });
  }, [highlight]);

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col border-border border-l">
      <label className="flex h-9 shrink-0 items-center gap-2 border-border border-b px-3 text-sm">
        <SearchIcon className="size-4 shrink-0 text-muted-foreground" />
        <input
          ref={searchRef}
          value={query}
          onChange={(e) => onQuery(e.target.value)}
          onKeyDown={onKeyDown}
          placeholder={tr("Search models…")}
          aria-label={tr("Search models")}
          role="combobox"
          aria-expanded
          aria-controls="model-picker-list"
          className="min-w-0 flex-1 bg-transparent outline-none placeholder:text-placeholder pointer-coarse:text-[16px]"
        />
      </label>
      <div
        ref={listRef}
        id="model-picker-list"
        role="listbox"
        className="flex min-h-0 flex-1 flex-col gap-px overflow-y-auto overscroll-contain p-1"
      >
        {rows.length === 0 && <p className="px-2 py-1.5 text-muted-foreground text-sm">{empty}</p>}
        {rows.map((row) => (
          <ListRow
            key={row.key}
            row={row}
            highlighted={row.key === highlight}
            selected={row.key === selected}
            onPick={() => onPick(row)}
          />
        ))}
      </div>
    </div>
  );
}

function ListRow({ row, highlighted, selected, onPick }: { row: Row; highlighted: boolean; selected: boolean; onPick: () => void }) {
  const className = cn(
    "flex h-8 w-full shrink-0 cursor-pointer items-center gap-2 rounded-sm px-2 text-left text-sm outline-none hover:bg-accent",
    highlighted && "bg-accent",
  );
  const common = {
    type: "button",
    tabIndex: -1,
    "data-row": row.key,
    // The search field keeps focus, so typing and arrows still reach it.
    onMouseDown: (e: { preventDefault: () => void }) => e.preventDefault(),
    onClick: onPick,
  } as const;
  switch (row.kind) {
    case "more":
      return (
        <button {...common} aria-expanded={row.open} className={cn(className, "text-muted-foreground hover:text-foreground")}>
          {row.open ? tr("Collapse") : tr("Show more ({0})", row.count)}
        </button>
      );
    case "custom":
      return (
        <button {...common} role="option" aria-selected={selected} className={className}>
          <AgentIcon agent={row.agent.id} className="size-4" />
          <span className="min-w-0 truncate">{trx("Use model id \"{0}\"", row.id)}</span>
        </button>
      );
    case "model":
      return (
        <Hint side="left" label={row.model.description}>
          <button {...common} role="option" aria-selected={selected} className={className}>
            <AgentIcon agent={row.agent.id} className="size-4" />
            <span className="min-w-0 truncate">{shortModelTitle(row.model)}</span>
            {selected && <CheckIcon className="size-3.5 shrink-0" />}
            {row.model.upgrade && (
              <span className="ms-auto shrink-0 rounded border border-info/35 bg-info/15 px-1 text-3xs text-info-foreground leading-4">{tr("Update available")}</span>
            )}
          </button>
        </Hint>
      );
  }
}
