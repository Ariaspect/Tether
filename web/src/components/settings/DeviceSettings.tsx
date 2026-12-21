import { timestampDate } from "@bufbuild/protobuf/wkt";
import {
  CopyIcon,
  ExternalLinkIcon,
  KeyRoundIcon,
  LaptopIcon,
  Link2Icon,
  LogOutIcon,
  PlusIcon,
  ServerIcon,
  SmartphoneIcon,
} from "lucide-react";
import { useEffect, useState } from "react";

import { ConnectError } from "@connectrpc/connect";
import { DeviceKind, type Device } from "@tether/proto/hub/v1/auth";

import { Badge } from "~/components/ui/badge";
import { Button } from "~/components/ui/button";
import { confirm } from "~/components/ui/confirm";
import { Dialog, DialogPopup } from "~/components/ui/dialog";
import { Input } from "~/components/ui/input";
import { Switch } from "~/components/ui/switch";
import {
  clearDesktopHubToken,
  desktopOpenExternal,
  getDesktopState,
  isDesktop,
  isHubUrl,
  removeDesktopHub,
  saveDesktopHub,
  selectDesktopHub,
  setDesktopMode,
  stopDesktopStandalone,
  type DesktopHub,
  type DesktopState,
} from "~/lib/desktop";
import { bootAndConnectStandalone, connectDesktopHub, type DesktopSignedIn } from "~/lib/desktopAuth";
import { formatClock } from "~/lib/format";
import { hub } from "~/rpc/client";
import { signedInAt, useAuth } from "~/state/auth";
import { useAppStore } from "~/state/store";
import { attempt, toast } from "~/state/toast";

import { AddEntryForm } from "./AddEntryForm";
import { SettingsRow, SettingsSection } from "./SettingsSection";
import { SwitchToHubDialog, type HubTarget } from "./SwitchToHubDialog";
import { tr } from "~/lib/i18n";

/** The devices that may sign in, plus desktop dual-mode endpoint management. */
export function DeviceSettings() {
  const me = useAuth((s) => s.me);
  const desktop = isDesktop();
  const entries = useAppStore((s) => s.entries);
  const rosterRev = useAppStore((s) => s.rosterRev);
  const desktopState = useAppStore((s) => s.desktopState);
  const setDesktopState = (s: DesktopState) => useAppStore.setState({ desktopState: s });
  const [devices, setDevices] = useState<Device[]>([]);
  const [busy, setBusy] = useState(false);
  const [portText, setPortText] = useState("47910");
  const [listenAll, setListenAll] = useState(false);
  const [addingHub, setAddingHub] = useState(false);
  const [addingEntry, setAddingEntry] = useState(false);
  const [hubTitle, setHubTitle] = useState("");
  const [hubUrl, setHubUrl] = useState("https://");
  const [switching, setSwitching] = useState(false);

  const load = () => attempt(tr("Couldn't read devices"), async () => setDevices((await hub.devices.listDevices({})).devices));
  useEffect(() => {
    void load();
  }, [rosterRev]);
  useEffect(() => {
    if (!desktop) return;
    void getDesktopState()
      .then((s) => {
        setDesktopState(s);
        setPortText(String(s.standalone.port || 47910));
        setListenAll(s.standalone.listenAll);
      })
      .catch(() => {});
  }, [desktop]);

  const revoke = async (d: Device) => {
    const self = d.name === me?.name;
    const yes = await confirm({
      title: self ? tr("Remove this device, \"{0}\"?", d.title) : tr("Remove \"{0}\"?", d.title),
      description: self ? tr("It signs out immediately and must pair again.") : tr("It signs out immediately and must pair again afterwards."),
      action: tr("Remove"),
      destructive: true,
    });
    if (!yes || !(await attempt(tr("Couldn't remove the device"), () => hub.devices.revokeDevice({ name: d.name })))) return;
    if (self) {
      if (desktop) await clearDesktopHubToken().catch(() => {});
      useAuth.setState({ me: null });
    } else {
      void load();
    }
  };

  const logout = async () => {
    if (await attempt(tr("Couldn't sign out"), () => hub.auth.logout({}))) {
      if (desktop) await clearDesktopHubToken().catch(() => {});
      useAuth.setState({ me: null });
    }
  };

  /**
   * Moves the app to the hub the desktop proxy now points at: signed in there,
   * its sync started over even for the same device, or off to pair with it.
   */
  const follow = (device: Device | null) => {
    if (!device) {
      useAuth.setState({ me: null });
      return;
    }
    signedInAt(device);
    void load();
  };

  /** Signs into the remote hub just picked; one that does not answer shows the connect screen with why. */
  const enterRemote = async (next: DesktopState) => {
    setDesktopState(next);
    let signIn: DesktopSignedIn | null;
    try {
      signIn = await connectDesktopHub(next);
    } catch (err) {
      useAuth.setState({ me: undefined, error: ConnectError.from(err).rawMessage });
      return;
    }
    if (signIn) setDesktopState(signIn.state);
    follow(signIn?.device ?? null);
  };

  const activateStandalone = async () => {
    const port = Number.parseInt(portText.trim(), 10);
    if (!Number.isFinite(port) || port < 1024 || port > 65535) {
      toast(tr("Invalid port"), tr("Enter a port from 1024 to 65535"));
      return;
    }
    setBusy(true);
    try {
      const { state, device } = await bootAndConnectStandalone({ port, listenAll });
      setDesktopState(state);
      follow(device);
      toast(tr("Switched to the standalone local endpoint"), state.standalone.webUrl, { tone: "success" });
    } catch (err) {
      toast(tr("Couldn't start the local endpoint"), ConnectError.from(err).rawMessage);
    } finally {
      setBusy(false);
    }
  };

  const stopStandalone = async () => {
    setBusy(true);
    try {
      const next = await stopDesktopStandalone();
      setDesktopState(next);
      toast(tr("Standalone local endpoint stopped"), undefined, { tone: "success" });
    } catch (err) {
      toast(tr("Stop failed"), String(err));
    } finally {
      setBusy(false);
    }
  };

  const switchHub = async (id: string) => {
    setBusy(true);
    try {
      await enterRemote(await selectDesktopHub(id));
    } catch (err) {
      toast(tr("Couldn't switch hubs"), ConnectError.from(err).rawMessage);
    } finally {
      setBusy(false);
    }
  };

  const addHub = async () => {
    const clean = hubUrl.trim();
    setBusy(true);
    try {
      const next = await saveDesktopHub({ title: hubTitle.trim() || clean.replace(/^https?:\/\//, ""), url: clean });
      setAddingHub(false);
      setHubTitle("");
      setHubUrl("https://");
      await enterRemote(next);
    } catch (err) {
      toast(tr("Couldn't save the hub"), ConnectError.from(err).rawMessage);
    } finally {
      setBusy(false);
    }
  };

  /**
   * Leaves the local endpoint for a hub at a URL once that hub answers, then
   * stops the endpoint and its node. A hub that does not answer leaves the
   * endpoint running and in use.
   */
  const switchFromStandalone = async (target: HubTarget) => {
    setBusy(true);
    try {
      const next = "id" in target ? await selectDesktopHub(target.id) : await saveDesktopHub(target);
      let signIn: DesktopSignedIn | null;
      try {
        signIn = await connectDesktopHub(next);
      } catch (err) {
        setDesktopState(await setDesktopMode("standalone"));
        toast(tr("Can't reach this hub; still using the local endpoint"), ConnectError.from(err).rawMessage);
        return;
      }
      setSwitching(false);
      try {
        setDesktopState(await stopDesktopStandalone());
      } catch (err) {
        setDesktopState(signIn?.state ?? next);
        toast(tr("Switched, but the local endpoint couldn't be stopped"), ConnectError.from(err).rawMessage);
      }
      follow(signIn?.device ?? null);
    } catch (err) {
      toast(tr("Couldn't switch"), ConnectError.from(err).rawMessage);
    } finally {
      setBusy(false);
    }
  };

  const deleteHub = async (h: DesktopHub) => {
    const yes = await confirm({ title: tr("Remove the saved hub \"{0}\"?", h.title), description: h.url, action: tr("Remove"), destructive: true });
    if (!yes) return;
    setBusy(true);
    try {
      setDesktopState(await removeDesktopHub(h.id));
    } catch (err) {
      toast(tr("Couldn't delete the hub"), ConnectError.from(err).rawMessage);
    } finally {
      setBusy(false);
    }
  };

  const copyWebUrl = async (url: string) => {
    try {
      await navigator.clipboard.writeText(url);
      toast(tr("Local web address copied"), url, { tone: "success", duration: 2000 });
    } catch {
      toast(tr("Copy failed"), url);
    }
  };

  const activeHub = desktopState?.mode === "remote" ? desktopState.hubs.find((h) => h.id === desktopState.activeId) : undefined;
  const showEntries = !desktop || Boolean(activeHub);
  const currentOrigin = desktop ? (activeHub?.currentOrigin ?? "") : window.location.origin;

  return (
    <>
      {desktop && desktopState && (
        <>
          <SettingsSection
            id="desktop-standalone"
            title={tr("Standalone local endpoint (T3code mode · local web)")}
            action={
              <div className="flex min-w-0 max-w-full flex-wrap items-center justify-end gap-1.5">
                {desktopState.mode === "standalone" && (
                  <Button size="xs" disabled={busy} onClick={() => setSwitching(true)}>
                    <Link2Icon className="size-3.5" />{tr("Switch to address…")}</Button>
                )}
                {desktopState.standalone.running && (
                  <Button
                    size="xs"
                    variant="outline"
                    onClick={() => void desktopOpenExternal(desktopState.standalone.webUrl)}
                  >
                    <ExternalLinkIcon className="size-3.5" />{tr("Open local web")}</Button>
                )}
                {desktopState.standalone.running && desktopState.mode !== "standalone" && (
                  <Button size="xs" variant="ghost" disabled={busy} onClick={() => void stopStandalone()}>{tr("Stop")}</Button>
                )}
              </div>
            }
          >
            <SettingsRow
              id="desktop-standalone-row"
              title={
                <>
                  <LaptopIcon className="size-4 text-primary" />{tr("Standalone local endpoint")}{desktopState.mode === "standalone" && <Badge variant="secondary">{tr("Current mode")}</Badge>}
                  {desktopState.standalone.running && <Badge variant="outline">{tr("Running")}</Badge>}
                </>
              }
              description={
                desktopState.standalone.running ? (
                  <span className="flex flex-wrap items-center gap-2">
                    <span>{tr("Local web:")}</span>
                    <code className="font-mono text-foreground">{desktopState.standalone.webUrl}</code>
                    <button
                      type="button"
                      className="inline-flex cursor-pointer items-center gap-1 text-primary hover:underline"
                      onClick={() => void copyWebUrl(desktopState.standalone.webUrl)}
                    >
                      <CopyIcon className="size-3" />{tr("Copy")}</button>
                  </span>
                ) : (
                  tr("Runs a full hub and local node standalone on this machine without connecting to external sites, and serves a local 127.0.0.1 web app.")
                )
              }
              control={
                <Button size="xs" disabled={busy} onClick={() => void activateStandalone()}>
                  {desktopState.mode === "standalone" ? tr("Apply and restart") : tr("Switch to local endpoint")}
                </Button>
              }
            >
              <div className="mt-2.5 flex flex-wrap items-center gap-3">
                <label className="flex items-center gap-2 text-xs">
                  <span className="text-muted-foreground">{tr("Port")}</span>
                  <Input
                    value={portText}
                    onChange={(e) => setPortText(e.target.value.replace(/[^0-9]/g, ""))}
                    className="h-7 w-24 font-mono text-xs"
                  />
                </label>
                <label className="flex items-center gap-2 text-xs">
                  <span className="text-muted-foreground">{tr("Let LAN devices connect (0.0.0.0)")}</span>
                  <Switch checked={listenAll} onCheckedChange={setListenAll} aria-label={tr("Let LAN devices connect")} />
                </label>
              </div>
            </SettingsRow>
          </SettingsSection>

          <SwitchToHubDialog
            open={switching}
            onOpenChange={setSwitching}
            hubs={desktopState.hubs}
            busy={busy}
            onSwitch={(target) => void switchFromStandalone(target)}
          />

          <SettingsSection
            id="desktop-hubs"
            title={tr("Connect to an existing hub (sync with an existing web)")}
            action={
              <Button size="xs" variant="outline" onClick={() => setAddingHub((v) => !v)}>
                <PlusIcon />{tr("Add hub address")}</Button>
            }
          >
            {addingHub && (
              <div className="flex flex-col gap-2 px-3 py-3 sm:px-4">
                <div className="flex flex-wrap gap-2">
                  <Input
                    value={hubTitle}
                    onChange={(e) => setHubTitle(e.target.value)}
                    placeholder={tr("Name (e.g. Mac mini / production site)")}
                    className="h-8 min-w-36 flex-1 text-xs"
                  />
                  <Input
                    value={hubUrl}
                    onChange={(e) => setHubUrl(e.target.value)}
                    placeholder={tr("https://code.example.com or http://127.0.0.1:47900")}
                    className="h-8 min-w-52 flex-[2] font-mono text-xs"
                  />
                </div>
                <div className="flex justify-end gap-2">
                  <Button size="xs" variant="ghost" onClick={() => setAddingHub(false)}>{tr("Cancel")}</Button>
                  <Button size="xs" disabled={busy || !isHubUrl(hubUrl)} onClick={() => void addHub()}>{tr("Save and switch")}</Button>
                </div>
              </div>
            )}
            {desktopState.hubs.map((h) => {
              const active = desktopState.mode === "remote" && h.id === desktopState.activeId;
              return (
                <SettingsRow
                  key={h.id}
                  id={`hub-${h.id}`}
                  title={
                    <>
                      <Link2Icon className="size-4 text-muted-foreground" />
                      {h.title}
                      {active && <Badge variant="secondary">{tr("Current connection")}</Badge>}
                    </>
                  }
                  description={<span className="font-mono">{h.url}</span>}
                  control={
                    <div className="flex min-w-0 max-w-full flex-wrap items-center gap-1.5">
                      {!active && (
                        <Button size="xs" variant="outline" disabled={busy} onClick={() => void switchHub(h.id)}>{tr("Switch sync")}</Button>
                      )}
                      {!active && desktopState.hubs.length > 1 && (
                        <Button size="xs" variant="ghost" className="text-destructive-foreground" disabled={busy} onClick={() => void deleteHub(h)}>{tr("Remove")}</Button>
                      )}
                    </div>
                  }
                />
              );
            })}
          </SettingsSection>
        </>
      )}
      {showEntries && (
        <SettingsSection
          id="entries"
          title={tr("Entry")}
          description={
            desktop
              ? tr("An entry is a machine running the hub. With several entries, when the current one can't be reached the next is used automatically; sessions and sign-ins are unaffected.")
              : tr("An entry is a machine running the hub; all entries share devices and nodes. The browser only connects to the address it opened; when this entry can't be reached, open another one.")
          }
          action={
            <Button size="xs" variant="outline" onClick={() => setAddingEntry(true)}>
              <PlusIcon />{tr("Add entry")}</Button>
          }
        >
          {entries.length > 0 ? (
            entries.map((e) => (
              <SettingsRow
                key={e.name}
                id={`entry-${e.name.slice(e.name.lastIndexOf("/") + 1)}`}
                title={
                  <>
                    <ServerIcon className="size-4 text-muted-foreground" />
                    {e.title}
                    {e.origin === currentOrigin && <Badge variant="secondary">{tr("Current connection")}</Badge>}
                  </>
                }
                description={<span className="font-mono">{e.origin}</span>}
              />
            ))
          ) : (
            <SettingsRow
              id="entry-current"
              title={
                <>
                  <ServerIcon className="size-4 text-muted-foreground" />{tr("Current entry")}<Badge variant="secondary">{tr("Current connection")}</Badge>
                </>
              }
              description={
                <>
                  <span className="font-mono">{currentOrigin}</span>{" "}{tr("· no public address set")}</>
              }
            />
          )}
          <Dialog open={addingEntry} onOpenChange={setAddingEntry}>
            <DialogPopup className="sm:max-w-lg">
              {addingEntry && (
                <AddEntryForm entries={entries} currentOrigin={currentOrigin} onDone={() => setAddingEntry(false)} />
              )}
            </DialogPopup>
          </Dialog>
        </SettingsSection>
      )}
      <p className="px-3 text-muted-foreground text-xs sm:px-4">{tr("These devices work with every entry of this hub. When a new device starts pairing, click \"Approve\" on a signed-in device, or run this on an entry's machine:")}{" "}<code className="font-mono">{tr("tether-hub approve <pairing code>")}</code>{tr(".")}</p>
      <SettingsSection
        id="devices"
        title={tr("Authorized devices")}
        action={
          <Button size="xs" variant="outline" onClick={() => void logout()}>
            <LogOutIcon />{tr("Sign out")}</Button>
        }
      >
        {devices.map((d) => {
          const Icon = d.kind === DeviceKind.PASSKEY ? KeyRoundIcon : d.title.includes(tr("Desktop")) || d.title.includes("Desktop") ? ServerIcon : SmartphoneIcon;
          return (
            <SettingsRow
              key={d.name}
              id={`device-${d.name.slice(d.name.lastIndexOf("/") + 1)}`}
              title={
                <>
                  <Icon className="size-4 text-muted-foreground" />
                  {d.title}
                  {d.name === me?.name && <Badge variant="secondary">{tr("Current device")}</Badge>}
                  <Badge variant="outline">{d.kind === DeviceKind.PASSWORD_TOTP ? tr("Password and authenticator") : d.kind === DeviceKind.PASSKEY ? "passkey" : tr("Device key")}</Badge>
                </>
              }
              description={d.lastSeenTime && tr("Last used {0}", formatClock(timestampDate(d.lastSeenTime)))}
              control={
                <Button size="xs" variant="ghost" className="text-destructive-foreground" onClick={() => void revoke(d)}>{tr("Remove")}</Button>
              }
            />
          );
        })}
      </SettingsSection>
    </>
  );
}
