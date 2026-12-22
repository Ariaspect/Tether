import { create } from "@bufbuild/protobuf";
import { ChevronRightIcon, EyeIcon, EyeOffIcon, PlugIcon } from "lucide-react";
import { useCallback, useEffect, useMemo, useState } from "react";

import {
  FleetConfigSchema,
  PluginSettingsSchema,
  type FleetConfig,
  type NodeSettings,
  type Plugin,
  type PluginSettingField,
  type PluginSettings,
  PluginServiceState,
} from "@tether/proto/node/v1/system";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Collapsible, CollapsiblePanel, CollapsibleTrigger } from "~/components/ui/collapsible";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { tr } from "~/lib/i18n";
import {
  BUILTIN_PLUGINS,
  isPluginActive,
  toggleBuiltinPlugin,
  type BuiltinPlugin,
} from "~/plugins/registry";
import { useBuiltinPluginState } from "~/plugins/store";
import { hub, nodeApi } from "~/rpc/client";
import { useAppStore } from "~/state/store";
import { attempt, toast } from "~/state/toast";

import { useOnlineNodes } from "./nodes";
import { SettingsEmpty, SettingsRow, SettingsSection } from "./SettingsSection";

interface NodePluginState {
  plugins: Plugin[];
  pluginsDir: string;
}

/** Modular plugins installed on each online machine, plus Hub-wide shared defaults. */
export function PluginSettingsPage() {
  const online = useOnlineNodes();
  const [fleet, setFleet] = useState<FleetConfig>(() => create(FleetConfigSchema));
  const [byNode, setByNode] = useState<Record<string, NodePluginState>>({});
  const [loading, setLoading] = useState(true);

  const loadAll = useCallback(async () => {
    setLoading(true);
    const [fleetRes, ...nodeResults] = await Promise.all([
      attempt(tr("Couldn't load hub plugin defaults"), () => hub.fleet.getFleetConfig({})),
      ...online.map(async (nodeId) => {
        const res = await attempt(tr("Couldn't list plugins"), () => nodeApi(nodeId).system.listPlugins({}));
        return [nodeId, res] as const;
      }),
    ]);
    if (fleetRes?.config) setFleet(fleetRes.config);
    const next: Record<string, NodePluginState> = {};
    for (const [nodeId, res] of nodeResults) {
      if (res) next[nodeId] = { plugins: res.plugins, pluginsDir: res.pluginsDir };
    }
    setByNode(next);
    setLoading(false);
  }, [online.join(",")]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  // Unique plugin descriptors across all online nodes for the Hub Fleet Defaults section.
  const catalog = useMemo(() => {
    const map = new Map<string, Plugin>();
    for (const st of Object.values(byNode)) {
      for (const p of st.plugins) {
        if (!map.has(p.id) || (map.get(p.id)!.error && !p.error)) {
          map.set(p.id, p);
        }
      }
    }
    return [...map.values()].sort((a, b) => a.id.localeCompare(b.id));
  }, [byNode]);

  const updateFleetPlugin = async (id: string, patch: Partial<Pick<PluginSettings, "enabled" | "values">>) => {
    const cur = fleet.pluginDefaults[id];
    const nextEntry = create(PluginSettingsSchema, {
      enabled: patch.enabled ?? cur?.enabled ?? false,
      values: patch.values ?? cur?.values ?? {},
    });
    const res = await attempt(tr("Couldn't save hub plugin defaults"), () =>
      hub.fleet.updateFleetConfig({
        config: create(FleetConfigSchema, {
          globalInstructions: fleet.globalInstructions,
          skills: fleet.skills,
          pluginDefaults: {
            ...fleet.pluginDefaults,
            [id]: nextEntry,
          },
          remoteFileWritePolicy: fleet.remoteFileWritePolicy,
        }),
      }),
    );
    if (!res?.config) return false;
    setFleet(res.config);
    const failed = Object.entries(res.syncErrors);
    if (failed.length > 0) {
      toast(
        tr("Saved on Hub, but some nodes failed to sync"),
        failed.map(([nid, err]) => `${nid}: ${err}`).join("; "),
        { tone: "warning", duration: 5000 },
      );
    } else {
      toast(tr("Hub plugin defaults saved"), tr("Synced to connected nodes"), { tone: "success", duration: 2000 });
    }
    return true;
  };

  return (
    <div id="plugins" className="flex scroll-my-6 flex-col gap-8">
      <BuiltinPluginsSection />
      {online.length === 0 ? (
        <SettingsEmpty>{tr("No machines online")}</SettingsEmpty>
      ) : (
        <>
          {catalog.length > 0 && (
            <SettingsSection
              title={tr("Hub defaults (all nodes)")}
              description={tr("Shared plugin settings pushed automatically to every connected node. Individual nodes below can override any field.")}
              action={
                <Button size="xs" variant="outline" disabled={loading} onClick={() => void loadAll()}>
                  {loading ? tr("Refreshing…") : tr("Refresh")}
                </Button>
              }
            >
              {catalog.map((plugin) => (
                <FleetPluginRow
                  key={plugin.id}
                  plugin={plugin}
                  saved={fleet.pluginDefaults[plugin.id]}
                  onSave={(patch) => updateFleetPlugin(plugin.id, patch)}
                />
              ))}
            </SettingsSection>
          )}
          {online.map((id) => (
            <NodePlugins
              key={id}
              nodeId={id}
              state={byNode[id]}
              loading={loading}
              fleetDefaults={fleet.pluginDefaults}
              onRefresh={loadAll}
            />
          ))}
        </>
      )}
    </div>
  );
}

function BuiltinPluginsSection() {
  const state = useBuiltinPluginState();
  return (
    <SettingsSection
      title={tr("Built-in plugins")}
      description={tr("Modular interface plugins active across all connected machines.")}
    >
      {BUILTIN_PLUGINS.map((plugin) => (
        <BuiltinPluginRow key={plugin.id} plugin={plugin} active={isPluginActive(state, plugin)} />
      ))}
    </SettingsSection>
  );
}

function BuiltinPluginRow({ plugin, active }: { plugin: BuiltinPlugin; active: boolean }) {
  const SettingsPanel = plugin.SettingsPanel;
  return (
    <SettingsRow
      id={`builtin-plugin-${plugin.id}`}
      title={
        <>
          <PlugIcon className="size-4 shrink-0 text-muted-foreground" />
          {plugin.title}
          {plugin.version && (
            <Badge variant="secondary" className="font-normal text-muted-foreground">
              {plugin.version}
            </Badge>
          )}
          {plugin.badges?.map((b) => (
            <Badge key={b} variant="secondary">
              {b}
            </Badge>
          ))}
          {active && <Badge variant="secondary">{tr("Active")}</Badge>}
        </>
      }
      description={plugin.description}
      control={
        <Switch
          checked={active}
          onCheckedChange={(on) => toggleBuiltinPlugin(plugin, on)}
          aria-label={tr("Enable {0}", plugin.title)}
        />
      }
    >
      {SettingsPanel && (
        <Collapsible defaultOpen={active}>
          <CollapsibleTrigger className="mt-1.5 flex items-center gap-1 text-muted-foreground text-xs hover:text-foreground [&[data-panel-open]>svg]:rotate-90">
            <ChevronRightIcon className="size-3.5 transition-transform" />
            {tr("Configuration")}
          </CollapsibleTrigger>
          <CollapsiblePanel>
            <div className="pt-3">
              <SettingsPanel />
            </div>
          </CollapsiblePanel>
        </Collapsible>
      )}
    </SettingsRow>
  );
}

function FleetPluginRow({
  plugin,
  saved,
  onSave,
}: {
  plugin: Plugin;
  saved: PluginSettings | undefined;
  onSave: (patch: Partial<Pick<PluginSettings, "enabled" | "values">>) => Promise<boolean>;
}) {
  const enabled = saved?.enabled ?? false;
  const [draft, setDraft] = useState<Record<string, string>>(() => initialDraft(plugin, saved?.values));
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    setDraft(initialDraft(plugin, saved?.values));
  }, [plugin, saved]);

  const missingReq = missingRequiredFields(plugin, saved?.values);
  const dirty = !sameValues(plugin, draft, saved?.values);

  const saveValues = async () => {
    const cleaned: Record<string, string> = {};
    for (const f of plugin.settings) {
      const v = (draft[f.key] ?? "").trim();
      if (v) cleaned[f.key] = v;
    }
    setSaving(true);
    await onSave({ values: cleaned });
    setSaving(false);
  };

  return (
    <SettingsRow
      id={`fleet-plugin-${plugin.id}`}
      title={
        <>
          <PlugIcon className="size-4 shrink-0 text-muted-foreground" />
          {plugin.title}
          {plugin.version && (
            <Badge variant="secondary" className="font-normal text-muted-foreground">
              {plugin.version}
            </Badge>
          )}
          {plugin.hasMcp && <Badge variant="secondary">MCP</Badge>}
          {plugin.hasSkill && <Badge variant="secondary">Skill</Badge>}
          {plugin.hasService && <Badge variant="secondary">{tr("Service")}</Badge>}
          {enabled && missingReq && <Badge variant="warning">{tr("Needs configuration")}</Badge>}
          {enabled && !missingReq && <Badge variant="secondary">{tr("Active")}</Badge>}
        </>
      }
      description={plugin.description || plugin.dir}
      control={
        <Switch
          checked={enabled}
          onCheckedChange={(on) => void onSave({ enabled: on })}
          aria-label={tr("Enable {0}", plugin.title)}
        />
      }
    >
      <PluginPermissions plugin={plugin} />
      {plugin.settings.length > 0 && (
        <Collapsible defaultOpen={enabled && missingReq}>
          <CollapsibleTrigger className="mt-1.5 flex items-center gap-1 text-muted-foreground text-xs hover:text-foreground [&[data-panel-open]>svg]:rotate-90">
            <ChevronRightIcon className="size-3.5 transition-transform" />
            {tr("Configuration")}
          </CollapsibleTrigger>
          <CollapsiblePanel>
            <div className="flex max-w-2xl flex-col gap-3 pt-3">
              {plugin.settings.map((field) => (
                <PluginFieldInput
                  key={field.key}
                  field={field}
                  value={draft[field.key] ?? ""}
                  onChange={(val) => setDraft((prev) => ({ ...prev, [field.key]: val }))}
                />
              ))}
              <div className="flex items-center gap-2 pt-1">
                <Button size="sm" variant="outline" disabled={!dirty || saving} onClick={() => void saveValues()}>
                  {saving ? tr("Saving…") : tr("Save")}
                </Button>
                <span className="text-muted-foreground text-xs">
                  {tr("Synced to all connected nodes; applies to new sessions.")}
                </span>
              </div>
            </div>
          </CollapsiblePanel>
        </Collapsible>
      )}
    </SettingsRow>
  );
}

function NodePlugins({
  nodeId,
  state,
  loading,
  fleetDefaults,
  onRefresh,
}: {
  nodeId: string;
  state: NodePluginState | undefined;
  loading: boolean;
  fleetDefaults: Record<string, PluginSettings>;
  onRefresh: () => Promise<void>;
}) {
  const data = useAppStore((s) => s.nodes[nodeId]!);
  if (!data.settings) return null;

  const plugins = state?.plugins ?? [];
  const pluginsDir = state?.pluginsDir ?? "";

  return (
    <SettingsSection
      title={data.node.title}
      description={pluginsDir ? tr("Plugins directory: {0}", pluginsDir) : undefined}
      action={
        <Button size="xs" variant="outline" disabled={loading} onClick={() => void onRefresh()}>
          {loading ? tr("Refreshing…") : tr("Refresh")}
        </Button>
      }
    >
      {!loading && plugins.length === 0 ? (
        <SettingsEmpty>
          {tr("No plugins installed on this machine. Place plugin folders containing plugin.json in {0}.", pluginsDir || "~/.tether/node/plugins")}
        </SettingsEmpty>
      ) : (
        plugins.map((plugin) => (
          <PluginRow
            key={plugin.id}
            nodeId={nodeId}
            nodeTitle={data.node.title}
            plugin={plugin}
            settings={data.settings!}
            fleetDefault={fleetDefaults[plugin.id]}
          />
        ))
      )}
    </SettingsSection>
  );
}

function updatePlugin(
  nodeId: string,
  settings: NodeSettings,
  id: string,
  patch: Partial<Pick<PluginSettings, "enabled" | "values">> | null,
) {
  const nextPlugins = { ...settings.plugins };
  if (patch === null) {
    delete nextPlugins[id];
  } else {
    const cur = settings.plugins[id];
    nextPlugins[id] = create(PluginSettingsSchema, {
      enabled: patch.enabled ?? cur?.enabled ?? false,
      values: patch.values ?? cur?.values ?? {},
    });
  }
  return attempt(tr("Couldn't save plugin settings"), () =>
    nodeApi(nodeId).system.updateSettings({
      settings: {
        agents: settings.agents,
        disableAutoTitle: settings.disableAutoTitle,
        titleInstructions: settings.titleInstructions,
        plugins: nextPlugins,
      },
    }),
  );
}

function initialDraft(
  plugin: Plugin,
  saved: Record<string, string> | undefined,
  fallback?: Record<string, string>,
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const field of plugin.settings) {
    out[field.key] = saved?.[field.key] ?? fallback?.[field.key] ?? field.defaultValue ?? "";
  }
  return out;
}

function effectiveValues(
  plugin: Plugin,
  own: Record<string, string> | undefined,
  fleet: Record<string, string> | undefined,
): Record<string, string> {
  const out: Record<string, string> = {};
  for (const f of plugin.settings) {
    out[f.key] = own?.[f.key]?.trim() || fleet?.[f.key]?.trim() || f.defaultValue.trim();
  }
  return out;
}

function missingRequiredFields(
  plugin: Plugin,
  values: Record<string, string> | undefined,
  fallback?: Record<string, string>,
): boolean {
  const eff = effectiveValues(plugin, values, fallback);
  return plugin.settings.some((f) => f.required && !eff[f.key]);
}

function sameValues(
  plugin: Plugin,
  a: Record<string, string>,
  b: Record<string, string> | undefined,
  fallback?: Record<string, string>,
): boolean {
  return plugin.settings.every(
    (f) => (a[f.key] ?? "").trim() === (b?.[f.key] ?? fallback?.[f.key] ?? f.defaultValue ?? "").trim(),
  );
}

function PluginRow({
  nodeId,
  nodeTitle,
  plugin,
  settings,
  fleetDefault,
}: {
  nodeId: string;
  nodeTitle: string;
  plugin: Plugin;
  settings: NodeSettings;
  fleetDefault: PluginSettings | undefined;
}) {
  const own = settings.plugins[plugin.id];
  const inherited = !own && Boolean(fleetDefault);
  const enabled = own ? own.enabled : (fleetDefault?.enabled ?? false);
  const [draft, setDraft] = useState<Record<string, string>>(() =>
    initialDraft(plugin, own?.values, fleetDefault?.values),
  );
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    setDraft(initialDraft(plugin, own?.values, fleetDefault?.values));
  }, [plugin, own, fleetDefault]);

  const missingReq = missingRequiredFields(plugin, own?.values, fleetDefault?.values);
  const dirty = !sameValues(plugin, draft, own?.values, fleetDefault?.values);
  const serviceFailed = plugin.serviceState === PluginServiceState.FAILED;

  const saveValues = async () => {
    const cleaned: Record<string, string> = {};
    for (const f of plugin.settings) {
      const v = (draft[f.key] ?? "").trim();
      const base = (fleetDefault?.values?.[f.key] ?? "").trim();
      // Store only values that differ from Hub default (or all non-empty when no Hub default).
      if (v && v !== base) cleaned[f.key] = v;
    }
    setSaving(true);
    const res = await updatePlugin(nodeId, settings, plugin.id, { enabled, values: cleaned });
    setSaving(false);
    if (res) {
      toast(tr("Plugin settings saved"), `${plugin.title} · ${nodeTitle}`, { tone: "success", duration: 2000 });
    }
  };

  const resetOverride = async () => {
    setSaving(true);
    const res = await updatePlugin(nodeId, settings, plugin.id, null);
    setSaving(false);
    if (res) {
      toast(tr("Reset to Hub default"), `${plugin.title} · ${nodeTitle}`, { tone: "success", duration: 2000 });
    }
  };

  return (
    <SettingsRow
      id={`plugin-${nodeId}-${plugin.id}`}
      title={
        <>
          <PlugIcon className="size-4 shrink-0 text-muted-foreground" />
          {plugin.title}
          {plugin.version && (
            <Badge variant="secondary" className="font-normal text-muted-foreground">
              {plugin.version}
            </Badge>
          )}
          {plugin.hasMcp && <Badge variant="secondary">MCP</Badge>}
          {plugin.hasSkill && <Badge variant="secondary">Skill</Badge>}
          {plugin.hasService && <Badge variant="secondary">{tr("Service")}</Badge>}
          {plugin.error && <Badge variant="warning">{tr("Error")}</Badge>}
          {!plugin.error && inherited && <Badge variant="secondary">{tr("Inherited from Hub")}</Badge>}
          {!plugin.error && own && fleetDefault && <Badge variant="secondary">{tr("Node override")}</Badge>}
          {!plugin.error && enabled && missingReq && <Badge variant="warning">{tr("Needs configuration")}</Badge>}
          {!plugin.error && enabled && !missingReq && <Badge variant="secondary">{tr("Active")}</Badge>}
          {serviceFailed && <Badge variant="warning">{tr("Service failed")}</Badge>}
        </>
      }
      description={
        <span className={plugin.error || serviceFailed ? "text-warning-foreground" : undefined}>
          {plugin.error || (serviceFailed && plugin.serviceError) || plugin.description || plugin.dir}
        </span>
      }
      control={
        <Switch
          checked={enabled}
          disabled={Boolean(plugin.error)}
          onCheckedChange={(on) => void updatePlugin(nodeId, settings, plugin.id, { enabled: on })}
          aria-label={tr("Enable {0}", plugin.title)}
        />
      }
    >
      <PluginPermissions plugin={plugin} />
      {plugin.settings.length > 0 && (
        <Collapsible defaultOpen={enabled && missingReq}>
          <CollapsibleTrigger className="mt-1.5 flex items-center gap-1 text-muted-foreground text-xs hover:text-foreground [&[data-panel-open]>svg]:rotate-90">
            <ChevronRightIcon className="size-3.5 transition-transform" />
            {fleetDefault ? tr("Node override") : tr("Configuration")}
          </CollapsibleTrigger>
          <CollapsiblePanel>
            <div className="flex max-w-2xl flex-col gap-3 pt-3">
              {plugin.settings.map((field) => (
                <PluginFieldInput
                  key={field.key}
                  field={field}
                  value={draft[field.key] ?? ""}
                  onChange={(val) => setDraft((prev) => ({ ...prev, [field.key]: val }))}
                />
              ))}
              <div className="flex items-center gap-2 pt-1">
                <Button size="sm" variant="outline" disabled={!dirty || saving} onClick={() => void saveValues()}>
                  {saving ? tr("Saving…") : tr("Save")}
                </Button>
                {own && fleetDefault && (
                  <Button size="sm" variant="ghost" disabled={saving} onClick={() => void resetOverride()}>
                    {tr("Use Hub default")}
                  </Button>
                )}
                <span className="text-muted-foreground text-xs">
                  {tr("Changes apply to new sessions (or after restarting an active agent).")}
                </span>
              </div>
            </div>
          </CollapsiblePanel>
        </Collapsible>
      )}
    </SettingsRow>
  );
}

/** What a plugin's service may call on the node, shown before it is enabled. */
function PluginPermissions({ plugin }: { plugin: Plugin }) {
  if (!plugin.hasService) return null;
  return (
    <p className="mt-1 text-muted-foreground text-xs">
      {plugin.permissions.length > 0
        ? tr("Its service may call: {0}", plugin.permissions.join(", "))
        : tr("Its service may not call the node API.")}
    </p>
  );
}

function PluginFieldInput({
  field,
  value,
  onChange,
}: {
  field: PluginSettingField;
  value: string;
  onChange: (next: string) => void;
}) {
  const [revealed, setRevealed] = useState(false);

  if (field.type === "boolean") {
    const checked = value === "true" || value === "1";
    return (
      <div className="flex items-center justify-between gap-4">
        <div className="flex flex-col gap-0.5">
          <span className="text-xs font-medium">
            {field.label}
            {field.required && <span className="text-destructive"> *</span>}
          </span>
          {field.description && <span className="text-muted-foreground text-xs">{field.description}</span>}
        </div>
        <Switch checked={checked} onCheckedChange={(on) => onChange(on ? "true" : "false")} aria-label={field.label} />
      </div>
    );
  }

  return (
    <label className="flex flex-col gap-1">
      <span className="text-xs font-medium">
        {field.label}
        {field.required && <span className="text-destructive"> *</span>}
      </span>
      {field.type === "select" && field.options.length > 0 ? (
        <select
          value={value || field.defaultValue}
          onChange={(e) => onChange(e.target.value)}
          className="h-8 rounded-md border border-input bg-background px-2 text-foreground text-xs outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          {field.options.map((opt) => (
            <option key={opt.value} value={opt.value}>
              {opt.label || opt.value}
            </option>
          ))}
        </select>
      ) : field.type === "secret" ? (
        <div className="flex gap-1.5">
          <Input
            type={revealed ? "text" : "password"}
            value={value}
            onChange={(e) => onChange(e.target.value)}
            placeholder={field.placeholder}
            autoComplete="off"
            className="h-8 font-mono text-xs"
          />
          <Button
            type="button"
            size="icon-sm"
            variant="outline"
            onClick={() => setRevealed((r) => !r)}
            aria-label={revealed ? tr("Hide secret") : tr("Show secret")}
          >
            {revealed ? <EyeOffIcon className="size-3.5" /> : <EyeIcon className="size-3.5" />}
          </Button>
        </div>
      ) : (
        <Input
          type={field.type === "number" ? "number" : "text"}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          placeholder={field.placeholder}
          className="h-8 font-mono text-xs"
        />
      )}
      {field.description && <span className="text-muted-foreground text-xs">{field.description}</span>}
    </label>
  );
}
