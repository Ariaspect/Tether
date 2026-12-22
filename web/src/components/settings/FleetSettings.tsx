import { create } from "@bufbuild/protobuf";
import { ChevronRightIcon, PlusIcon, SparklesIcon, Trash2Icon } from "lucide-react";
import { useCallback, useEffect, useState } from "react";

import {
  FleetConfigSchema,
  FleetSkillSchema,
  type FleetConfig,
  type FleetSkill,
} from "@tether/proto/node/v1/system";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { Collapsible, CollapsiblePanel, CollapsibleTrigger } from "~/components/ui/collapsible";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import { tr } from "~/lib/i18n";
import { hub } from "~/rpc/client";
import { attempt, toast } from "~/state/toast";

import { SettingsEmpty, SettingsRow, SettingsSection } from "./SettingsSection";

const SKILL_TEMPLATE = `---
name: my-skill
description: Briefly describe when agents should use this skill.
---

# Instructions

- Add concrete rules and steps here.
`;

/** Hub-managed global instructions and skills synced to every connected node. */
export function FleetSettingsPage() {
  const [config, setConfig] = useState<FleetConfig>(() => create(FleetConfigSchema));
  const [loading, setLoading] = useState(true);
  const [instructions, setInstructions] = useState("");
  const [savingInstructions, setSavingInstructions] = useState(false);

  const [adding, setAdding] = useState(false);
  const [newId, setNewId] = useState("");
  const [newTitle, setNewTitle] = useState("");
  const [newContent, setNewContent] = useState(SKILL_TEMPLATE);
  const [creating, setCreating] = useState(false);

  const load = useCallback(async () => {
    setLoading(true);
    const res = await attempt(tr("Couldn't load hub skills and instructions"), () => hub.fleet.getFleetConfig({}));
    if (res?.config) {
      setConfig(res.config);
      setInstructions(res.config.globalInstructions);
    }
    setLoading(false);
  }, []);

  useEffect(() => {
    void load();
  }, [load]);

  const saveConfig = async (next: FleetConfig, successMsg: string) => {
    const res = await attempt(tr("Couldn't save hub configuration"), () => hub.fleet.updateFleetConfig({ config: next }));
    if (!res?.config) return false;
    setConfig(res.config);
    setInstructions(res.config.globalInstructions);
    const failed = Object.entries(res.syncErrors);
    if (failed.length > 0) {
      toast(
        tr("Saved on Hub, but some nodes failed to sync"),
        failed.map(([id, err]) => `${id}: ${err}`).join("; "),
        { tone: "warning", duration: 5000 },
      );
    } else {
      toast(successMsg, tr("Synced to connected nodes"), { tone: "success", duration: 2000 });
    }
    return true;
  };

  const instructionsDirty = instructions.trim() !== config.globalInstructions.trim();

  const handleSaveInstructions = async () => {
    setSavingInstructions(true);
    await saveConfig(
      create(FleetConfigSchema, {
        globalInstructions: instructions.trim(),
        skills: config.skills,
        pluginDefaults: config.pluginDefaults,
        remoteFileWritePolicy: config.remoteFileWritePolicy,
      }),
      tr("Global instructions saved"),
    );
    setSavingInstructions(false);
  };

  const handleAddSkill = async () => {
    const id = newId.trim().toLowerCase();
    if (!id) return;
    setCreating(true);
    const nextSkill = create(FleetSkillSchema, {
      id,
      title: newTitle.trim() || id,
      content: newContent,
      enabled: true,
    });
    const ok = await saveConfig(
      create(FleetConfigSchema, {
        globalInstructions: config.globalInstructions,
        skills: [...config.skills, nextSkill],
        pluginDefaults: config.pluginDefaults,
        remoteFileWritePolicy: config.remoteFileWritePolicy,
      }),
      tr("Skill added"),
    );
    setCreating(false);
    if (ok) {
      setAdding(false);
      setNewId("");
      setNewTitle("");
      setNewContent(SKILL_TEMPLATE);
    }
  };

  const handleUpdateSkill = async (updated: FleetSkill) => {
    await saveConfig(
      create(FleetConfigSchema, {
        globalInstructions: config.globalInstructions,
        skills: config.skills.map((s) => (s.id === updated.id ? updated : s)),
        pluginDefaults: config.pluginDefaults,
        remoteFileWritePolicy: config.remoteFileWritePolicy,
      }),
      tr("Skill updated"),
    );
  };

  const handleDeleteSkill = async (id: string) => {
    await saveConfig(
      create(FleetConfigSchema, {
        globalInstructions: config.globalInstructions,
        skills: config.skills.filter((s) => s.id !== id),
        pluginDefaults: config.pluginDefaults,
        remoteFileWritePolicy: config.remoteFileWritePolicy,
      }),
      tr("Skill removed"),
    );
  };

  return (
    <div id="fleet" className="flex scroll-my-6 flex-col gap-8">
      <SettingsSection
        id="fleet-instructions"
        title={tr("Global instructions")}
        description={tr(
          "Synced into a managed block inside each installed agent's global instruction file (~/.claude/CLAUDE.md, ~/.codex/AGENTS.md, ~/.gemini/GEMINI.md, ~/.config/opencode/AGENTS.md) on every connected node. Your local notes outside the markers are preserved.",
        )}
      >
        <div className="flex flex-col gap-2.5 px-4 py-3.5">
          <textarea
            value={instructions}
            disabled={loading}
            onChange={(e) => setInstructions(e.target.value)}
            rows={7}
            placeholder={tr("Shared instructions for all agents across your fleet…")}
            className="w-full rounded-md border border-input bg-background p-2.5 font-mono text-xs text-foreground outline-none placeholder:text-muted-foreground focus-visible:ring-2 focus-visible:ring-ring"
          />
          <div className="flex items-center gap-2">
            <Button
              size="sm"
              variant="outline"
              disabled={loading || !instructionsDirty || savingInstructions}
              onClick={() => void handleSaveInstructions()}
            >
              {savingInstructions ? tr("Saving…") : tr("Save")}
            </Button>
            {config.globalInstructions && (
              <Button
                size="sm"
                variant="ghost"
                disabled={savingInstructions}
                onClick={() => setInstructions("")}
              >
                {tr("Clear")}
              </Button>
            )}
          </div>
        </div>
      </SettingsSection>

      <SettingsSection
        id="fleet-skills"
        title={tr("Hub-managed skills")}
        description={tr(
          "Synced into ~/.claude/skills/<id>/SKILL.md and ~/.agents/skills/<id>/SKILL.md on every connected node without dirtying git repositories.",
        )}
        action={
          <Button size="xs" variant="outline" disabled={loading || adding} onClick={() => setAdding(true)}>
            <PlusIcon className="size-3.5" />
            {tr("Add skill")}
          </Button>
        }
      >
        {adding && (
          <div className="flex flex-col gap-2.5 border-divider border-b px-4 py-3.5">
            <div className="grid gap-2 sm:grid-cols-2">
              <label className="flex flex-col gap-1">
                <span className="font-medium text-xs">{tr("Skill ID")}</span>
                <Input
                  value={newId}
                  onChange={(e) => setNewId(e.target.value)}
                  placeholder="code-review"
                  className="h-8 font-mono text-xs"
                />
              </label>
              <label className="flex flex-col gap-1">
                <span className="font-medium text-xs">{tr("Display title")}</span>
                <Input
                  value={newTitle}
                  onChange={(e) => setNewTitle(e.target.value)}
                  placeholder={tr("Code Review")}
                  className="h-8 text-xs"
                />
              </label>
            </div>
            <label className="flex flex-col gap-1">
              <span className="font-medium text-xs">SKILL.md</span>
              <textarea
                value={newContent}
                onChange={(e) => setNewContent(e.target.value)}
                rows={8}
                className="w-full rounded-md border border-input bg-background p-2.5 font-mono text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
              />
            </label>
            <div className="flex items-center gap-2">
              <Button size="sm" variant="outline" disabled={!newId.trim() || creating} onClick={() => void handleAddSkill()}>
                {creating ? tr("Saving…") : tr("Create skill")}
              </Button>
              <Button size="sm" variant="ghost" disabled={creating} onClick={() => setAdding(false)}>
                {tr("Cancel")}
              </Button>
            </div>
          </div>
        )}

        {!loading && config.skills.length === 0 && !adding ? (
          <SettingsEmpty>
            {tr("No hub-managed skills yet. Add a skill here to sync it automatically to every connected machine.")}
          </SettingsEmpty>
        ) : (
          config.skills.map((skill) => (
            <FleetSkillRow
              key={skill.id}
              skill={skill}
              onSave={handleUpdateSkill}
              onDelete={handleDeleteSkill}
            />
          ))
        )}
      </SettingsSection>
    </div>
  );
}

function FleetSkillRow({
  skill,
  onSave,
  onDelete,
}: {
  skill: FleetSkill;
  onSave: (next: FleetSkill) => Promise<void>;
  onDelete: (id: string) => Promise<void>;
}) {
  const [title, setTitle] = useState(skill.title);
  const [content, setContent] = useState(skill.content);
  const [saving, setSaving] = useState(false);

  useEffect(() => {
    setTitle(skill.title);
    setContent(skill.content);
  }, [skill]);

  const dirty = title.trim() !== skill.title.trim() || content !== skill.content;

  const saveEdit = async () => {
    setSaving(true);
    await onSave(
      create(FleetSkillSchema, {
        id: skill.id,
        title: title.trim() || skill.id,
        content,
        enabled: skill.enabled,
      }),
    );
    setSaving(false);
  };

  return (
    <SettingsRow
      id={`fleet-skill-${skill.id}`}
      title={
        <>
          <SparklesIcon className="size-4 shrink-0 text-muted-foreground" />
          {skill.title || skill.id}
          <Badge variant="secondary" className="font-mono font-normal text-muted-foreground">
            {skill.id}
          </Badge>
        </>
      }
      description={tr("Synced to ~/.claude/skills/{0} and ~/.agents/skills/{0}", skill.id)}
      control={
        <div className="flex items-center gap-2">
          <Switch
            checked={skill.enabled}
            onCheckedChange={(on) =>
              void onSave(
                create(FleetSkillSchema, {
                  id: skill.id,
                  title: skill.title,
                  content: skill.content,
                  enabled: on,
                }),
              )
            }
            aria-label={tr("Enable {0}", skill.title || skill.id)}
          />
          <Button
            size="icon-sm"
            variant="ghost"
            onClick={() => void onDelete(skill.id)}
            aria-label={tr("Remove {0}", skill.title || skill.id)}
          >
            <Trash2Icon className="size-3.5 text-muted-foreground" />
          </Button>
        </div>
      }
    >
      <Collapsible>
        <CollapsibleTrigger className="mt-1.5 flex items-center gap-1 text-muted-foreground text-xs hover:text-foreground [&[data-panel-open]>svg]:rotate-90">
          <ChevronRightIcon className="size-3.5 transition-transform" />
          {tr("Edit SKILL.md")}
        </CollapsibleTrigger>
        <CollapsiblePanel>
          <div className="flex max-w-2xl flex-col gap-2.5 pt-3">
            <label className="flex flex-col gap-1">
              <span className="font-medium text-xs">{tr("Display title")}</span>
              <Input value={title} onChange={(e) => setTitle(e.target.value)} className="h-8 text-xs" />
            </label>
            <label className="flex flex-col gap-1">
              <span className="font-medium text-xs">SKILL.md</span>
              <textarea
                value={content}
                onChange={(e) => setContent(e.target.value)}
                rows={10}
                className="w-full rounded-md border border-input bg-background p-2.5 font-mono text-xs text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring"
              />
            </label>
            <div>
              <Button size="sm" variant="outline" disabled={!dirty || saving} onClick={() => void saveEdit()}>
                {saving ? tr("Saving…") : tr("Save")}
              </Button>
            </div>
          </div>
        </CollapsiblePanel>
      </Collapsible>
    </SettingsRow>
  );
}
