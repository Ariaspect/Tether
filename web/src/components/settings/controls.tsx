// The controls of settings rows, each bound to one device setting.

import type { ReactNode } from "react";

import { Input } from "~/components/ui/input";
import { NumberField } from "~/components/ui/number-field";
import { Segmented, SegmentedItem } from "~/components/ui/segmented";
import { Select, SelectItem, SelectPopup, SelectTrigger, SelectValue } from "~/components/ui/select";
import { Switch } from "~/components/ui/switch";
import { setSetting, useSetting, type DeviceSettings } from "~/lib/settings";
import { cn, isComposing } from "~/lib/utils";

type Key = keyof DeviceSettings;
type KeyOf<T> = { [K in Key]: DeviceSettings[K] extends T ? K : never }[Key];

export interface Choice<V> {
  value: V;
  label: ReactNode;
  disabled?: boolean;
}

/** A select of the settings-row size. */
export function ChoiceSelect<V>({
  value,
  onValueChange,
  options,
  className,
  "aria-label": ariaLabel,
}: {
  value: V;
  onValueChange: (value: V) => void;
  options: Choice<V>[];
  className?: string;
  "aria-label"?: string;
}) {
  return (
    <Select<V> value={value} onValueChange={(v) => onValueChange(v as V)} items={options}>
      <SelectTrigger size="sm" className={cn("w-full min-w-36 sm:w-44", className)} aria-label={ariaLabel}>
        <SelectValue />
      </SelectTrigger>
      <SelectPopup align="end" alignItemWithTrigger={false}>
        {options.map((o) => (
          <SelectItem key={String(o.value)} value={o.value} disabled={o.disabled}>
            {o.label}
          </SelectItem>
        ))}
      </SelectPopup>
    </Select>
  );
}

export function SettingSelect<K extends Key>({ setting, options }: { setting: K; options: Choice<DeviceSettings[K]>[] }) {
  return <ChoiceSelect value={useSetting(setting)} onValueChange={(v) => setSetting(setting, v)} options={options} />;
}

export function SettingSwitch({ setting, "aria-label": ariaLabel }: { setting: KeyOf<boolean>; "aria-label"?: string }) {
  return (
    <Switch checked={useSetting(setting)} onCheckedChange={(v) => setSetting(setting, v)} aria-label={ariaLabel} />
  );
}

export function SettingSegmented<K extends KeyOf<string>>({
  setting,
  options,
}: {
  setting: K;
  options: { value: DeviceSettings[K]; label: ReactNode }[];
}) {
  return (
    <Segmented<DeviceSettings[K] & string> value={useSetting(setting)} onValueChange={(v) => setSetting(setting, v)}>
      {options.map((o) => (
        <SegmentedItem key={o.value} value={o.value}>
          {o.label}
        </SegmentedItem>
      ))}
    </Segmented>
  );
}

export function SettingNumber({ setting, min, max }: { setting: KeyOf<number>; min: number; max: number }) {
  return <NumberField value={useSetting(setting)} onValueChange={(v) => setSetting(setting, v)} min={min} max={max} />;
}

/** Text that takes effect once typing ends: on Enter or when the field loses focus. */
export function TextField({
  value,
  onCommit,
  placeholder,
  className,
  "aria-label": ariaLabel,
}: {
  value: string;
  onCommit: (value: string) => void;
  placeholder?: string;
  className?: string;
  "aria-label"?: string;
}) {
  return (
    <Input
      key={value}
      defaultValue={value}
      placeholder={placeholder}
      aria-label={ariaLabel}
      className={className ?? "h-8 w-full sm:w-64"}
      onBlur={(e) => {
        const next = e.currentTarget.value.trim();
        if (next !== value) onCommit(next);
      }}
      onKeyDown={(e) => {
        if (e.key === "Enter" && !isComposing(e.nativeEvent)) e.currentTarget.blur();
      }}
    />
  );
}

export function SettingInput({ setting, placeholder }: { setting: KeyOf<string>; placeholder: string }) {
  return <TextField value={useSetting(setting)} onCommit={(v) => setSetting(setting, v)} placeholder={placeholder} />;
}
