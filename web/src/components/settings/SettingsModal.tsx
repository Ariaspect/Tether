// Shell adapted from t3code (MIT License, see web/LICENSE-t3code):
// apps/web/src/components/AppRouteModal.tsx and apps/web/src/routes/_chat.settings.tsx.

import { Dialog as DialogPrimitive } from "@base-ui/react/dialog";
import { useLocation } from "@tanstack/react-router";
import { RotateCcwIcon, XIcon } from "lucide-react";
import { useEffect, useRef, useState, type ComponentType } from "react";

import { Button } from "~/components/ui/button";
import { confirm } from "~/components/ui/confirm";
import { Dialog, DialogBackdrop, DialogPortal } from "~/components/ui/dialog";
import { isDefaultTheme, resetTheme, useTheme } from "~/hooks/useTheme";
import { clearExtraIdeSettings } from "~/lib/ideSettings";
import { DEFAULT_SETTINGS, isDefault, resetSettings, useSettings } from "~/lib/settings";

import { AboutSettings } from "./AboutSettings";
import { AgentSettingsPage } from "./AgentSettings";
import { AppearanceSettings } from "./AppearanceSettings";
import { ArchivedSettings } from "./ArchivedSettings";
import { ChatSettings } from "./ChatSettings";
import { ChoiceSelect } from "./controls";
import { DeviceSettings } from "./DeviceSettings";
import { DiffSettings } from "./DiffSettings";
import { EditorSettings } from "./EditorSettings";
import { FleetSettingsPage } from "./FleetSettings";
import { GeneralSettings } from "./GeneralSettings";
import { IdeSettings } from "./IdeSettings";
import { KeybindingSettings } from "./KeybindingSettings";
import { MachineSettings } from "./MachineSettings";
import { useCloseSettings, useOpenSettings } from "./navigation";
import { NewSessionSettings } from "./NewSessionSettings";
import { PluginSettingsPage } from "./PluginSettings";
import { SettingsNav } from "./SettingsNav";
import { SECTIONS, sectionOf, type SettingsSectionId } from "./settingsIndex";
import { TerminalSettings } from "./TerminalSettings";
import { WorkspaceSettings } from "./WorkspaceSettings";
import { tr } from "~/lib/i18n";

const PAGES: Record<SettingsSectionId, ComponentType> = {
  general: GeneralSettings,
  appearance: AppearanceSettings,
  chat: ChatSettings,
  terminal: TerminalSettings,
  diffs: DiffSettings,
  keybindings: KeybindingSettings,
  agents: AgentSettingsPage,
  fleet: FleetSettingsPage,
  plugins: PluginSettingsPage,
  "new-session": NewSessionSettings,
  workspaces: WorkspaceSettings,
  ide: IdeSettings,
  editor: EditorSettings,
  machines: MachineSettings,
  devices: DeviceSettings,
  archived: ArchivedSettings,
  about: AboutSettings,
};

/** Settings over the page under them; section comes from the URL, an unknown one shows the first page. */
export function SettingsModal({ section: requested }: { section: string }) {
  const section = sectionOf(requested) ?? SECTIONS[0]!;
  const close = useCloseSettings();
  const open = useOpenSettings();
  // Restoring the defaults mounts the page again, so fields that keep their own text show the defaults.
  const [restored, setRestored] = useState(0);
  // Focus starts on the popup rather than the search field, so "/" can take you there.
  const popup = useRef<HTMLDivElement>(null);
  const Page = PAGES[section.id];

  return (
    <Dialog open modal onOpenChange={(o) => !o && close()}>
      <DialogPortal>
        <DialogBackdrop className="bg-black/32 backdrop-blur-[2px] duration-150" />
        <DialogPrimitive.Popup
          ref={popup}
          initialFocus={popup}
          aria-label={tr("Settings")}
          className="fixed inset-0 z-50 flex overflow-hidden bg-background pt-safe pb-safe outline-none sm:pt-0 sm:pb-0 transition-[opacity,scale] duration-150 data-[starting-style]:scale-[0.985] data-[ending-style]:opacity-0 data-[starting-style]:opacity-0 sm:inset-6 sm:mx-auto sm:max-h-[60rem] sm:max-w-[80rem] sm:rounded-2xl sm:border sm:border-border sm:shadow-2xl/40 lg:inset-10"
        >
          <SettingsNav section={section.id} />
          <section className="flex min-w-0 flex-1 flex-col">
            <header className="@container/settings-header flex h-12 shrink-0 items-center gap-2 border-divider border-b ps-5 pe-2">
              <nav aria-label={tr("Location")} className="flex min-w-0 items-center gap-2 text-sm max-md:hidden">
                <span className="text-muted-foreground">{tr("Settings")}</span>
                <span className="text-muted-foreground/60">/</span>
                <span className="truncate font-medium">{section.title}</span>
              </nav>
              <div className="min-w-36 shrink-0 md:hidden">
                <ChoiceSelect
                  value={section.id}
                  onValueChange={(id) => open(id)}
                  options={SECTIONS.map((s) => ({ value: s.id, label: s.title }))}
                  aria-label={tr("Settings page")}
                />
              </div>
              <RestoreButton onRestored={() => setRestored((n) => n + 1)} />
              <DialogPrimitive.Close render={<Button size="icon-sm" variant="ghost" aria-label={tr("Close settings")} />}>
                <XIcon />
              </DialogPrimitive.Close>
            </header>
            <div className="min-h-0 flex-1 overflow-y-auto">
              <div className="mx-auto flex w-full max-w-4xl flex-col gap-8 px-5 pt-6 pb-12 sm:px-6">
                <RowFocus section={section.id} />
                <Page key={`${section.id}/${restored}`} />
              </div>
            </div>
          </section>
        </DialogPrimitive.Popup>
      </DialogPortal>
    </Dialog>
  );
}

/** Back to this device's defaults: its settings and theme, not the machines' settings or new-session choices. */
function RestoreButton({ onRestored }: { onRestored: () => void }) {
  useSettings();
  useTheme();
  const pristine = (Object.keys(DEFAULT_SETTINGS) as (keyof typeof DEFAULT_SETTINGS)[]).every(isDefault) && isDefaultTheme();
  return (
    <Button
      size="xs"
      variant="ghost"
      className="ms-auto"
      aria-label={tr("Reset device settings")}
      title={tr("Reset device settings")}
      disabled={pristine}
      onClick={async () => {
        const yes = await confirm({
          title: tr("Reset device settings?"),
          description: tr("All settings and themes on this device return to their defaults. This can't be undone. Machine settings and new-session choices are unaffected."),
          action: tr("Restore default"),
          destructive: true,
        });
        if (!yes) return;
        resetSettings();
        clearExtraIdeSettings();
        resetTheme();
        onRestored();
      }}
    >
      <RotateCcwIcon className="size-3.5" />
      <span className="hidden @[29rem]/settings-header:inline">{tr("Reset device settings")}</span>
    </Button>
  );
}

const FLASH = ["ring-2", "ring-ring/50", "rounded-xl"];

/**
 * Scrolls to the row the URL's hash names, flashing it once, each time a link
 * names one and once its page is there. A page's own anchor, taller than half
 * the window, is brought to the top rather than centered.
 */
function RowFocus({ section }: { section: SettingsSectionId }) {
  const hash = useLocation({ select: (l) => l.hash });
  const visit = useLocation({ select: (l) => l.state.__TSR_key });
  useEffect(() => {
    const row = hash ? document.getElementById(hash) : null;
    if (!row) return;
    row.scrollIntoView({ block: row.getBoundingClientRect().height > window.innerHeight / 2 ? "start" : "center" });
    row.classList.add(...FLASH);
    const done = setTimeout(() => row.classList.remove(...FLASH), 1200);
    return () => {
      clearTimeout(done);
      row.classList.remove(...FLASH);
    };
  }, [hash, visit, section]);
  return null;
}
