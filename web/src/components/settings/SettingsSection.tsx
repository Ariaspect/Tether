// Adapted from t3code (MIT License, see web/LICENSE-t3code):
// apps/web/src/components/settings/settingsLayout.tsx (SettingsSection, SettingsRow)
// and apps/web/src/components/settings/SettingsGroup.tsx.

import { Undo2Icon } from "lucide-react";
import type { ReactNode } from "react";

import { Button } from "~/components/ui/button";
import { Hint } from "~/components/ui/hint";
import { DEFAULT_SETTINGS, isDefault, setSetting, useSetting, type DeviceSettings } from "~/lib/settings";
import { cn } from "~/lib/utils";
import { tr } from "~/lib/i18n";

/** A titled block of rows on a settings page. */
export function SettingsSection({
  id,
  title,
  description,
  action,
  children,
}: {
  id?: string;
  title: string;
  description?: ReactNode;
  action?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section id={id}>
      <div className={cn("flex min-h-7 flex-wrap items-center justify-between gap-x-4 gap-y-2 px-3 sm:px-4", description ? "mb-1" : "mb-3")}>
        <h2 className="font-semibold text-base">{title}</h2>
        {action}
      </div>
      {description && <p className="mb-3 px-3 text-muted-foreground text-xs sm:px-4">{description}</p>}
      <SettingsGroup>{children}</SettingsGroup>
    </section>
  );
}

export function SettingsGroup({ children }: { children: ReactNode }) {
  return <div className="rounded-xl border border-border/60 bg-card/40 shadow-xs/5">{children}</div>;
}

/** One setting: what it is on the left, its control on the right (below it when narrow, but for a switch). */
export function SettingsRow({
  id,
  title,
  description,
  control,
  setting,
  children,
}: {
  id: string;
  title: ReactNode;
  description?: ReactNode;
  control?: ReactNode;
  /** The device setting the control changes, offered back to its default once changed. */
  setting?: keyof DeviceSettings;
  /** Shown under the row. */
  children?: ReactNode;
}) {
  return (
    <div id={id} className="@container/settings-row scroll-my-6 border-border/50 border-t px-3 py-3 first:border-t-0 sm:px-4">
      <div className="grid grid-cols-1 gap-3 has-[>div>[data-slot=switch]]:grid-cols-[minmax(0,1fr)_auto] has-[>div>[data-slot=switch]]:items-center @[640px]/settings-row:flex @[640px]/settings-row:flex-wrap @[640px]/settings-row:items-center @[640px]/settings-row:gap-x-8">
        <div className="min-w-0 flex-[1_1_20rem]">
          <h3 className="flex min-h-5 items-center gap-1.5 font-medium text-sm">
            {title}
            {setting && <ResetButton setting={setting} />}
          </h3>
          {description && <div className="mt-0.5 max-w-2xl text-muted-foreground text-xs">{description}</div>}
        </div>
        {control && (
          <div className="flex min-w-0 max-w-full flex-wrap items-center gap-2 has-[>[data-slot=switch]]:justify-end">{control}</div>
        )}
      </div>
      {children}
    </div>
  );
}

function ResetButton({ setting }: { setting: keyof DeviceSettings }) {
  useSetting(setting);
  if (isDefault(setting)) return null;
  return (
    <Hint label={tr("Restore default")}>
      <Button
        variant="ghost"
        size="icon-xs"
        className="size-5 text-muted-foreground sm:size-5"
        aria-label={tr("Restore default")}
        onClick={() => setSetting(setting, DEFAULT_SETTINGS[setting])}
      >
        <Undo2Icon className="size-3" />
      </Button>
    </Hint>
  );
}

/** What a page or a group shows when it has nothing to list. */
export function SettingsEmpty({ children, className }: { children: ReactNode; className?: string }) {
  return <p className={cn("px-4 py-8 text-center text-muted-foreground text-sm", className)}>{children}</p>;
}
