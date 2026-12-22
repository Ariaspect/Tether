import { BellRingIcon } from "lucide-react";
import { useEffect, useState } from "react";

import { Button } from "~/components/ui/button";
import {
  desktopNotificationPermission,
  desktopNotify,
  desktopRequestNotificationPermission,
  isDesktop,
} from "~/lib/desktop";
import {
  playSound,
  supportsSystemNotifications,
  unlockSound,
  webNotificationPermission,
} from "~/lib/notifications";
import { useSetting, setSetting, type DeviceSettings } from "~/lib/settings";
import { toast } from "~/state/toast";

import { ChoiceSelect, SettingSelect, SettingSwitch } from "./controls";
import { SettingsRow, SettingsSection } from "./SettingsSection";
import { LANGUAGES, tr } from "~/lib/i18n";

const NOTIFY: { value: DeviceSettings["notifications"]; label: string; system: boolean }[] = [
  { value: "off", label: tr("Close"), system: false },
  { value: "system", label: tr("System notification"), system: true },
  { value: "sound", label: tr("Sound"), system: false },
  { value: "both", label: tr("Notification and sound"), system: true },
];

export function GeneralSettings() {
  return (
    <>
      <SettingsSection title={tr("Notifications")}>
        <NotificationsRow />
        <SettingsRow
          id="in-app-notifications"
          title={tr("In-app notifications")}
          description={tr("While the window is in front, show a notice when another session finishes, fails or needs you.")}
          setting="inAppNotifications"
          control={<SettingSwitch setting="inAppNotifications" aria-label={tr("In-app notifications")} />}
        />
      </SettingsSection>
      <SettingsSection title={tr("Sidebar")}>
        <SettingsRow
          id="session-sort"
          title={tr("Session order")}
          description={tr("Order of sessions in each workspace in the sidebar; the command palette uses the same order.")}
          setting="sessionSort"
          control={
            <SettingSelect
              setting="sessionSort"
              options={[
                { value: "activity", label: tr("Recent activity") },
                { value: "created", label: tr("Created") },
              ]}
            />
          }
        />
        <SettingsRow
          id="running-shelf"
          title={tr("In-progress group")}
          description={tr("List sessions working or waiting for you on every machine at the top of the sidebar.")}
          setting="runningShelf"
          control={<SettingSwitch setting="runningShelf" aria-label={tr("In-progress group")} />}
        />
        <SettingsRow
          id="hide-child-sessions"
          title={tr("Hide child sessions")}
          description={tr("Don't show child sessions spawned by a main session in the sidebar.")}
          setting="hideChildSessions"
          control={<SettingSwitch setting="hideChildSessions" aria-label={tr("Hide child sessions")} />}
        />
      </SettingsSection>
      <SettingsSection title={tr("Confirmations")}>
        <SettingsRow
          id="confirm-archive"
          title={tr("Confirm before archiving")}
          description={tr("After clicking a session row's archive button, click again within 3 seconds to archive.")}
          setting="confirmArchive"
          control={<SettingSwitch setting="confirmArchive" aria-label={tr("Confirm before archiving")} />}
        />
        <SettingsRow
          id="confirm-delete"
          title={tr("Confirm before deleting")}
          description={tr("Ask before deleting a session or workspace, or removing a machine.")}
          setting="confirmDelete"
          control={<SettingSwitch setting="confirmDelete" aria-label={tr("Confirm before deleting")} />}
        />
        <SettingsRow
          id="confirm-terminal-close"
          title={tr("Confirm before closing terminals")}
          description={tr("Ask before closing a terminal that's still running; its processes will be ended.")}
          setting="confirmTerminalClose"
          control={<SettingSwitch setting="confirmTerminalClose" aria-label={tr("Confirm before closing terminals")} />}
        />
      </SettingsSection>
      <SettingsSection title={tr("Display")}>
        <SettingsRow
          id="language"
          title={tr("Language")}
          description={tr("The interface language on this device. Changing it reloads the page.")}
          setting="language"
          control={<SettingSelect setting="language" options={LANGUAGES} />}
        />
        <SettingsRow
          id="time-format"
          title={tr("Time format")}
          description={tr("Times of messages, background tasks and archives.")}
          setting="timeFormat"
          control={
            <SettingSelect
              setting="timeFormat"
              options={[
                { value: "system", label: tr("System") },
                { value: "12h", label: tr("12-hour") },
                { value: "24h", label: tr("24-hour") },
              ]}
            />
          }
        />
      </SettingsSection>
    </>
  );
}

/**
 * System notifications use the native desktop notification API via
 * `/_desktop/notify` (MyGo `mygo.NewNotification`) on Desktop, or the browser
 * Notification API on HTTPS Web pages (iOS Safari only has them once added to
 * the home screen).
 */
function NotificationsRow() {
  const value = useSetting("notifications");
  const desktop = isDesktop();
  const secure = desktop || window.isSecureContext;
  const supported = supportsSystemNotifications(desktop);
  const [permission, setPermission] = useState<NotificationPermission>(() =>
    desktop ? "granted" : webNotificationPermission(),
  );
  const wantsSystem = value === "system" || value === "both";
  const wantsSound = value === "sound" || value === "both";

  useEffect(() => {
    if (!desktop) {
      setPermission(webNotificationPermission());
      return;
    }
    let alive = true;
    void desktopNotificationPermission()
      .then((p) => {
        if (alive) setPermission(p);
      })
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, [desktop]);

  const requestPermission = async (): Promise<NotificationPermission> => {
    const next = desktop ? await desktopRequestNotificationPermission() : await Notification.requestPermission();
    setPermission(next);
    return next;
  };

  const choose = async (next: DeviceSettings["notifications"]) => {
    setSetting("notifications", next);
    if (next === "sound" || next === "both") unlockSound();
    if (!NOTIFY.find((o) => o.value === next)!.system) return;
    const perm = await requestPermission();
    if (perm === "granted") return;
    toast(
      desktop ? tr("The system doesn't allow Tether to send notifications") : tr("Notification permission was denied by the browser"),
      desktop ? tr("Allow Tether to send notifications in the system notification settings.") : tr("You can turn it back on in the site permissions in the address bar; sounds still work."),
      { tone: "warning" },
    );
    setSetting("notifications", next === "both" ? "sound" : "off");
  };

  const sendTest = async () => {
    if (wantsSound) {
      unlockSound();
      playSound("completed");
    }
    if (wantsSystem && supported) {
      let perm = permission;
      if (perm === "default") perm = await requestPermission();
      if (perm !== "granted") {
        toast(desktop ? tr("The system doesn't allow notifications") : tr("Browser notification permission not granted yet"), undefined, { tone: "warning" });
        return;
      }
      if (desktop) {
        try {
          await desktopNotify(tr("Tether test notification"), tr("Approval and finished-conversation alerts are ready."), "test");
          toast(tr("System test notification sent"), undefined, { tone: "success" });
        } catch (err) {
          toast(tr("Couldn't send the desktop notification"), err instanceof Error ? err.message : String(err), { tone: "error" });
        }
      } else {
        new Notification(tr("Tether test notification"), {
          body: tr("Approval and finished-conversation alerts are ready."),
          tag: "tether-test",
          icon: "/favicon.svg",
        });
        toast(tr("Browser test notification sent"), undefined, { tone: "success" });
      }
      return;
    }
    if (wantsSound) toast(tr("Test sound played"), undefined, { tone: "success" });
    else toast(tr("System notifications aren't supported here"), undefined, { tone: "warning" });
  };

  let permissionNote: string | undefined;
  if (!desktop && !secure) {
    permissionNote = tr("This page isn't HTTPS, so the browser doesn't allow system notifications; sounds and in-app notices still work.");
  } else if (!supported) {
    permissionNote = tr("This browser has no system notifications (on iOS, add it to the Home Screen first); sounds and in-app notices still work.");
  } else if (wantsSystem && permission === "default") {
    permissionNote = tr("Select “Allow notifications” to enable system notifications.");
  } else if (wantsSystem && permission === "denied") {
    permissionNote = desktop
      ? tr("The system turned off Tether's notifications; allow them again in system settings.")
      : tr("The browser denied notification permission; allow it again in the site permissions in the address bar.");
  }

  return (
    <SettingsRow
      id="notifications"
      title={tr("Session notifications")}
      description={
        <>
          {tr("When a session needs approval, finishes or fails while the window isn't in front, send a system notification or play a sound.")}
          {permissionNote && <p className="mt-1">{permissionNote}</p>}
        </>
      }
      setting="notifications"
      control={
        <div className="flex min-w-0 flex-wrap items-center gap-2 @max-[640px]/settings-row:w-full">
          {wantsSystem && supported && permission === "default" && (
            <Button
              variant="outline"
              size="xs"
              onClick={() =>
                void requestPermission().then((perm) => {
                  if (perm === "granted") toast(tr("System notifications are on"), undefined, { tone: "success" });
                  else toast(desktop ? tr("The system doesn't allow notifications") : tr("Notification permission was denied by the browser"), undefined, { tone: "warning" });
                })
              }
            >{tr("Allow notifications")}</Button>
          )}
          {value !== "off" && (
            <Button variant="ghost" size="xs" onClick={() => void sendTest()}>
              <BellRingIcon className="size-3.5" />{tr("Test")}</Button>
          )}
          <ChoiceSelect
            className="sm:w-60 @max-[17rem]/settings-row:text-sm"
            value={value}
            onValueChange={(v) => void choose(v)}
            options={NOTIFY.map((o) => ({ value: o.value, label: o.label, disabled: o.system && !supported }))}
            aria-label={tr("Session notifications")}
          />
        </div>
      }
    />
  );
}
