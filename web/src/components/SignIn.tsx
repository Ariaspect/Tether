import {
  CheckIcon,
  ExternalLinkIcon,
  GlobeIcon,
  KeyRoundIcon,
  LaptopIcon,
  Link2Icon,
  RefreshCwIcon,
  ServerIcon,
  Trash2Icon,
} from "lucide-react";
import { useEffect, useRef, useState } from "react";

import { ConnectError } from "@connectrpc/connect";
import { PairingState } from "@tether/proto/hub/v1/auth";

import { PasswordSignIn } from "~/components/PasswordSignIn";
import { Alert, AlertDescription } from "~/components/ui/alert";
import { Button } from "~/components/ui/button";
import { Card, CardDescription, CardFooter, CardHeader, CardPanel, CardTitle } from "~/components/ui/card";
import { confirm } from "~/components/ui/confirm";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { Switch } from "~/components/ui/switch";
import {
  bytesToBase64Url,
  desktopDeviceTitle,
  desktopOpenExternal,
  desktopPublicKeyBytes,
  desktopSignBytes,
  getDesktopState,
  hasCustomTitleBar,
  isDesktop,
  isHubUrl,
  onDesktopDragMouseDown,
  pinDesktopHub,
  removeDesktopHub,
  saveDesktopHub,
  selectDesktopHub,
  setDesktopHubAuth,
  type DesktopHub,
  type DesktopState,
} from "~/lib/desktop";
import { consumeBootstrapToken } from "~/lib/bootstrap";
import { bootAndConnectStandalone, connectDesktopHub, desktopLoginWithDeviceKey } from "~/lib/desktopAuth";
import { assertPasskey, createPasskey, guessDeviceTitle, passkeyBlocker } from "~/lib/passkey";
import { isComposing } from "~/lib/utils";
import { hub } from "~/rpc/client";
import { signedInAt, useAuth } from "~/state/auth";
import { attempt, toast } from "~/state/toast";
import { tr } from "~/lib/i18n";

type Step =
  | { kind: "choose" }
  | { kind: "naming" }
  | { kind: "pairing"; code: string; proven: boolean }
  | { kind: "ended"; message: string };

/**
 * Browser: Passkey sign-in & pairing.
 * Desktop: Desktop-first dual-mode onboarding & connection screen:
 *   Mode 1 — 本机独立端点（T3code 模式，自带 Hub + Node 并衍生本地 127.0.0.1 Web 端）
 *   Mode 2 — 连接已有 Hub / 同步现有 Web（自定义任意链接 + 当前设备 P-256 密钥配对）
 */
export function SignIn({ connectionError }: { connectionError?: string } = {}) {
  if (isDesktop()) return <DesktopSignIn connectionError={connectionError} />;
  return <BrowserSignIn />;
}

function DesktopSignIn({ connectionError }: { connectionError?: string }) {
  const [state, setState] = useState<DesktopState | null>(null);
  const [tab, setTab] = useState<"standalone" | "remote">(connectionError ? "remote" : "standalone");
  const [step, setStep] = useState<Step>({ kind: "choose" });
  const [busy, setBusy] = useState(false);
  const [statusMsg, setStatusMsg] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [localError, setLocalError] = useState<string | undefined>(connectionError);

  // Mode 1: Standalone local endpoint settings
  const [portText, setPortText] = useState("47910");
  const [listenAll, setListenAll] = useState(false);

  // Mode 2: Remote Hub URL + device identity
  const [urlInput, setUrlInput] = useState("");
  const [hubTitleInput, setHubTitleInput] = useState("");
  const [deviceTitle, setDeviceTitle] = useState(desktopDeviceTitle);

  const pairing = useRef<AbortController | null>(null);
  useEffect(() => () => pairing.current?.abort(), []);
  useEffect(() => setLocalError(connectionError), [connectionError]);

  useEffect(() => {
    void getDesktopState()
      .then((s) => {
        setState(s);
        setPortText(String(s.standalone.port || 47910));
        setListenAll(s.standalone.listenAll);
        setDeviceTitle(s.deviceTitle || desktopDeviceTitle());
        const active = s.hubs.find((h) => h.id === s.activeId) ?? s.hubs[0];
        if (active) {
          setUrlInput(active.url);
          setHubTitleInput(active.title);
        }
        if (s.mode === "remote" || connectionError) {
          setTab("remote");
        } else if (s.mode === "standalone") {
          setTab("standalone");
        }
      })
      .catch((err) => setLocalError(String(err)));
  }, [connectionError]);

  const activeHub = state?.hubs.find((h) => h.id === state.activeId) ?? state?.hubs[0];

  const startStandalone = async () => {
    const parsedPort = Number.parseInt(portText.trim(), 10);
    if (!Number.isFinite(parsedPort) || parsedPort < 1024 || parsedPort > 65535) {
      setLocalError(tr("The port must be a whole number from 1024 to 65535"));
      return;
    }
    setBusy(true);
    setLocalError(undefined);
    setNotice(null);
    setStatusMsg(tr("Starting a standalone local endpoint and initializing it…"));
    try {
      const signIn = await bootAndConnectStandalone({
        port: parsedPort,
        listenAll,
        deviceTitle,
      });
      setState(signIn.state);
      signedInAt(signIn.device);
    } catch (err) {
      setLocalError(ConnectError.from(err).rawMessage);
    } finally {
      setBusy(false);
      setStatusMsg(null);
    }
  };

  /**
   * Signs into the hub just saved or picked; one this device has not paired
   * with stays here to pair. The global sign-in state changes only once a hub
   * took the device: clearing its error while `me` is unknown would unmount
   * this screen.
   */
  const enterHub = async (next: DesktopState) => {
    setState(next);
    const selected = next.hubs.find((h) => h.id === next.activeId)!;
    setUrlInput(selected.url);
    setHubTitleInput(selected.title);
    setStep({ kind: "choose" });
    const signIn = await connectDesktopHub(next);
    if (!signIn) {
      setNotice(tr("Connected to this hub, but this device isn't paired (or its pairing was removed). Pair it below."));
      return;
    }
    setState(signIn.state);
    signedInAt(signIn.device);
  };

  /** Runs one hub step at a time, with its error shown on this screen. */
  const run = async (status: string | null, action: () => Promise<void>) => {
    if (busy) return;
    setBusy(true);
    setLocalError(undefined);
    setNotice(null);
    setStatusMsg(status);
    try {
      await action();
    } catch (err) {
      setLocalError(ConnectError.from(err).rawMessage);
    } finally {
      setBusy(false);
      setStatusMsg(null);
    }
  };

  const connectRemoteUrl = () => {
    const targetUrl = urlInput.trim();
    if (!isHubUrl(targetUrl)) {
      setLocalError(tr("Enter the hub / web address to connect to, e.g. https://code.example.com or http://127.0.0.1:47900"));
      return;
    }
    return run(tr("Connecting to the hub…"), async () =>
      enterHub(await saveDesktopHub({ title: hubTitleInput.trim() || targetUrl.replace(/^https?:\/\//, ""), url: targetUrl })),
    );
  };

  const switchSavedHub = (id: string) => run(tr("Connecting to the hub…"), async () => enterHub(await selectDesktopHub(id)));

  const deleteSavedHub = async (h: DesktopHub) => {
    const yes = await confirm({ title: tr("Delete the saved \"{0}\"?", h.title), description: h.url, action: tr("Delete"), destructive: true });
    if (!yes) return;
    await run(null, async () => {
      const next = await removeDesktopHub(h.id);
      setState(next);
      const selected = next.hubs.find((x) => x.id === next.activeId)!;
      setUrlInput(selected.url);
      setHubTitleInput(selected.title);
    });
  };

  const loginRemote = () =>
    run(null, async () => {
      const signIn = await desktopLoginWithDeviceKey(activeHub!.id, activeHub!.deviceName!);
      setState(signIn.state);
      signedInAt(signIn.device);
    });

  const pairRemote = async () => {
    const cleanUrl = urlInput.trim();
    if (!isHubUrl(cleanUrl)) {
      setLocalError(tr("Enter the hub / web address to connect to first"));
      return;
    }
    if (busy) return;
    pairing.current?.abort();
    const abort = new AbortController();
    pairing.current = abort;
    const { signal } = abort;
    setBusy(true);
    setLocalError(undefined);
    setNotice(null);
    try {
      // Ensure the entered URL is saved & selected before initiating pairing.
      const saved = await saveDesktopHub({
        title: hubTitleInput.trim() || cleanUrl.replace(/^https?:\/\//, ""),
        url: cleanUrl,
      });
      signal.throwIfAborted();
      const targetHub = saved.hubs.find((h) => h.id === saved.activeId)!;
      setState(await pinDesktopHub(targetHub.id));

      const spki = await desktopPublicKeyBytes();
      const nameToSend = deviceTitle.trim() || desktopDeviceTitle();
      const start = await hub.auth.startPairing({ title: nameToSend, credential: { case: "deviceKey", value: spki } }, { signal });
      setStep({ kind: "pairing", code: start.code, proven: false });
      const challenge = start.proofRequest.case === "challenge" ? start.proofRequest.value : new Uint8Array();
      const msg = new TextEncoder().encode(`tether-pair-v1\n${start.pairing}\n${bytesToBase64Url(challenge)}`);
      const sig = await desktopSignBytes(msg);
      await hub.auth.finishPairing({ pairing: start.pairing, proof: { case: "signature", value: sig } }, { signal });
      setStep({ kind: "pairing", code: start.code, proven: true });
      setBusy(false);

      for (;;) {
        const res = await hub.auth.awaitPairing({ pairing: start.pairing }, { signal });
        if (res.state === PairingState.APPROVED) {
          const signIn = res.signIn!;
          setState(await setDesktopHubAuth(targetHub.id, signIn.token, signIn.device!.name));
          signedInAt(signIn.device!);
          return;
        }
        if (res.state === PairingState.DENIED) return setStep({ kind: "ended", message: tr("This pairing was denied.") });
        if (res.state === PairingState.EXPIRED) return setStep({ kind: "ended", message: tr("The pairing expired. Start again.") });
      }
    } catch (err) {
      // A cancelled pairing was already reset by whoever cancelled it.
      if (signal.aborted) return;
      setBusy(false);
      setLocalError(ConnectError.from(err).rawMessage);
      setStep({ kind: "choose" });
    }
  };

  const cancelPairing = () => {
    pairing.current?.abort();
    setStep({ kind: "choose" });
    setBusy(false);
  };

  return (
    <main className="relative flex min-h-0 flex-1 items-center-safe justify-center overflow-y-auto bg-background p-4">
      {hasCustomTitleBar() && (
        <div
          data-drag-region
          onMouseDown={onDesktopDragMouseDown}
          className="fixed inset-x-0 top-0 h-10"
        />
      )}
      <Card className="w-full max-w-md">
        <CardHeader>
          <div className="mb-2 flex items-center gap-2">
            <img src="/favicon.svg" alt="" className="size-6" />
            <span className="font-semibold text-sm tracking-tight">Tether</span>
            <span className="ms-auto rounded border border-border bg-muted/60 px-1.5 py-0.5 font-mono text-[10px] text-muted-foreground">
              DESKTOP
            </span>
          </div>
          <CardTitle>{step.kind === "pairing" ? tr("Waiting for this device to be approved") : tr("Choose how the desktop app works")}</CardTitle>
          <CardDescription>
            {step.kind === "pairing"
              ? tr("Connecting \"{0}\" to {1}", deviceTitle, activeHub?.url ?? urlInput)
              : tr("Set up a standalone local endpoint with its own local web, like T3code, or sync with your existing remote web / hub.")}
          </CardDescription>
        </CardHeader>

        <CardPanel className="flex flex-col gap-3.5">
          {/* Dual-mode segmented switcher — ALWAYS visible on desktop */}
          {step.kind !== "pairing" && (
            <div className="grid grid-cols-2 gap-1.5 rounded-xl border border-border bg-muted/40 p-1">
              <button
                type="button"
                disabled={busy}
                onClick={() => {
                  setTab("standalone");
                  setLocalError(undefined);
                  setStep({ kind: "choose" });
                }}
                className={`flex cursor-pointer flex-col items-start gap-0.5 rounded-lg px-3 py-2 text-left transition-colors ${
                  tab === "standalone"
                    ? "bg-card text-foreground shadow-xs ring-1 ring-border"
                    : "text-muted-foreground hover:text-foreground"
                }`}
              >
                <span className="flex items-center gap-1.5 font-medium text-xs">
                  <LaptopIcon className="size-3.5 text-primary" />{tr("Standalone local endpoint")}</span>
                <span className="text-[11px] opacity-75">{tr("New local service + local web")}</span>
              </button>
              <button
                type="button"
                disabled={busy}
                onClick={() => {
                  setTab("remote");
                  setLocalError(undefined);
                  setStep({ kind: "choose" });
                }}
                className={`flex cursor-pointer flex-col items-start gap-0.5 rounded-lg px-3 py-2 text-left transition-colors ${
                  tab === "remote"
                    ? "bg-card text-foreground shadow-xs ring-1 ring-border"
                    : "text-muted-foreground hover:text-foreground"
                }`}
              >
                <span className="flex items-center gap-1.5 font-medium text-xs">
                  <Link2Icon className="size-3.5 text-primary" />{tr("Connect to an existing hub")}</span>
                <span className="text-[11px] opacity-75">{tr("Sync with an existing site / server")}</span>
              </button>
            </div>
          )}

          {/* MODE 1: Standalone T3code-style desktop-first local endpoint */}
          {tab === "standalone" && step.kind !== "pairing" && (
            <div className="flex flex-col gap-3 rounded-xl border border-border bg-muted/20 p-3">
              <p className="text-muted-foreground text-xs leading-relaxed">{tr("Starts a standalone Tether endpoint on this machine (fully isolated, no external sites), signs this device in automatically, and at ")}{" "}<code className="rounded bg-muted px-1 py-0.5 font-mono text-[11px] text-foreground">
                  http://localhost:{portText || "47910"}
                </code>{" "}{tr(" serves the full web app.")}</p>

              <div className="flex items-center gap-2">
                <label className="flex flex-1 flex-col gap-1 text-xs">
                  <span className="text-muted-foreground">{tr("Local web / API port")}</span>
                  <Input
                    value={portText}
                    onChange={(e) => setPortText(e.target.value.replace(/[^0-9]/g, ""))}
                    placeholder="47910"
                    className="h-8 font-mono text-xs"
                  />
                </label>
                <div className="flex flex-col items-end gap-1 pt-4">
                  <label className="flex items-center gap-2 text-xs">
                    <span className="text-muted-foreground">{tr("LAN access")}</span>
                    <Switch checked={listenAll} onCheckedChange={setListenAll} aria-label={tr("Let devices on the LAN reach this endpoint")} />
                  </label>
                </div>
              </div>

              {state?.standalone.running && (
                <div className="flex items-center justify-between gap-2 rounded-lg border border-border bg-card px-2.5 py-2 text-xs">
                  <span className="flex min-w-0 items-center gap-1.5">
                    <span className="size-2 shrink-0 rounded-full bg-success" />
                    <span className="truncate font-mono text-[11px]">{state.standalone.webUrl}</span>
                  </span>
                  <Button
                    size="xs"
                    variant="ghost"
                    onClick={() => void desktopOpenExternal(state.standalone.webUrl)}
                  >
                    <ExternalLinkIcon className="size-3" />{tr("Open web")}</Button>
                </div>
              )}

              {state && !state.standalone.bundledAvailable && (
                <Alert variant="warning">
                  <AlertDescription>{tr("The bundled local server binary wasn't found. Reinstall the full desktop package or switch to \"Connect to an existing hub\".")}</AlertDescription>
                </Alert>
              )}
            </div>
          )}

          {/* MODE 2: Connect & Sync with existing Hub / Web */}
          {tab === "remote" && step.kind !== "pairing" && (
            <div className="flex flex-col gap-3">
              {/* Always-visible Hub URL input */}
              <div className="flex flex-col gap-2 rounded-xl border border-border bg-muted/20 p-3">
                <label className="flex flex-col gap-1 text-xs">
                  <span className="flex items-center gap-1.5 font-medium text-foreground">
                    <GlobeIcon className="size-3.5 text-muted-foreground" />{tr("Hub / site address")}</span>
                  <Input
                    value={urlInput}
                    onChange={(e) => setUrlInput(e.target.value)}
                    placeholder={tr("https://code.example.com or http://127.0.0.1:47900")}
                    className="h-8 font-mono text-xs"
                    onKeyDown={(e) => {
                      if (e.key === "Enter" && !isComposing(e.nativeEvent)) void connectRemoteUrl();
                    }}
                  />
                </label>
                <div className="flex items-center gap-2">
                  <Input
                    value={hubTitleInput}
                    onChange={(e) => setHubTitleInput(e.target.value)}
                    placeholder={tr("Label (optional, e.g. Mac mini)")}
                    className="h-8 flex-1 text-xs"
                  />
                  <Button size="sm" variant="outline" disabled={busy || !isHubUrl(urlInput)} onClick={() => void connectRemoteUrl()}>
                    <CheckIcon className="size-3.5" />{tr("Connect")}</Button>
                </div>

                {/* Saved Hub quick switcher */}
                {state && state.hubs.length > 0 && (
                  <div className="mt-1 flex flex-col gap-1 border-border/70 border-t pt-2">
                    <span className="text-[11px] text-muted-foreground">{tr("Saved endpoints")}</span>
                    {state.hubs.map((h) => {
                      const selected = h.id === activeHub?.id && urlInput.trim().replace(/\/+$/, "") === h.url;
                      return (
                        <div key={h.id} className="flex items-center gap-1">
                          <button
                            type="button"
                            disabled={busy}
                            onClick={() => void switchSavedHub(h.id)}
                            className={`flex min-w-0 flex-1 cursor-pointer items-center justify-between gap-2 rounded-md px-2 py-1.5 text-left text-xs transition-colors ${
                              selected
                                ? "bg-accent font-medium text-foreground"
                                : "text-muted-foreground hover:bg-accent/50 hover:text-foreground"
                            }`}
                          >
                            <span className="min-w-0 flex-1">
                              <span className="block truncate">{h.title}</span>
                              <span className="block truncate font-mono text-[10px] opacity-75">{h.url}</span>
                            </span>
                            {h.deviceName && (
                              <span className="shrink-0 rounded bg-primary/15 px-1.5 py-0.5 text-[10px] text-primary">{tr("Paired")}</span>
                            )}
                          </button>
                          {state.hubs.length > 1 && (
                            <Button
                              size="icon-xs"
                              variant="ghost"
                              aria-label={tr("Delete {0}", h.title)}
                              className="text-muted-foreground hover:text-destructive-foreground"
                              disabled={busy}
                              onClick={() => void deleteSavedHub(h)}
                            >
                              <Trash2Icon className="size-3" />
                            </Button>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
              </div>

              {/* Current Device Identity (shows real computer name, NEVER browser name) */}
              <label className="flex flex-col gap-1 text-xs">
                <span className="flex items-center gap-1.5 text-muted-foreground">
                  <LaptopIcon className="size-3.5" />{tr("This device's name (shown when approving)")}</span>
                <Input
                  value={deviceTitle}
                  onChange={(e) => setDeviceTitle(e.target.value)}
                  placeholder={desktopDeviceTitle()}
                  className="h-8 text-xs"
                />
              </label>
            </div>
          )}

          {step.kind === "pairing" && <PairingCode code={step.code} proven={step.proven} desktop />}
          {step.kind === "ended" && <p className="text-sm">{step.message}</p>}

          {notice && <p className="text-muted-foreground text-xs">{notice}</p>}

          {statusMsg && (
            <p className="flex items-center gap-2 text-muted-foreground text-xs">
              <Spinner className="size-3.5" />
              {statusMsg}
            </p>
          )}

          {localError && (
            <Alert variant="warning">
              <AlertDescription className="flex flex-col gap-2 text-xs">
                <span>{localError}</span>
                {tab === "remote" && (
                  <Button
                    size="xs"
                    variant="outline"
                    className="self-start"
                    disabled={busy}
                    onClick={() => void connectRemoteUrl()}
                  >
                    <RefreshCwIcon className="size-3" />{tr("Retry connection")}</Button>
                )}
              </AlertDescription>
            </Alert>
          )}
        </CardPanel>

        <CardFooter className="flex-col items-stretch gap-2">
          {step.kind === "pairing" ? (
            <Button variant="ghost" onClick={cancelPairing}>{tr("Cancel pairing")}</Button>
          ) : tab === "standalone" ? (
            <Button
              onClick={() => void startStandalone()}
              disabled={busy || (state !== null && !state.standalone.bundledAvailable)}
            >
              {busy ? <Spinner /> : <ServerIcon />}
              {state?.standalone.running ? tr("Enter local endpoint") : tr("Start local endpoint and enter")}
            </Button>
          ) : (
            <>
              {activeHub?.deviceName && activeHub.url === urlInput.trim().replace(/\/+$/, "") && (
                <Button onClick={() => void loginRemote()} disabled={busy}>
                  {busy ? <Spinner /> : <KeyRoundIcon />}{tr("Sign in with this device's key")}</Button>
              )}
              <Button
                variant={activeHub?.deviceName && activeHub.url === urlInput.trim().replace(/\/+$/, "") ? "outline" : "default"}
                onClick={() => void pairRemote()}
                disabled={busy || !isHubUrl(urlInput) || deviceTitle.trim() === ""}
              >
                {busy ? <Spinner /> : <LaptopIcon />}{tr("Pair this device with the hub")}</Button>
            </>
          )}
        </CardFooter>
      </Card>
    </main>
  );
}

/** Browser-only Passkey login & pairing flow. */
function BrowserSignIn() {
  const blocker = passkeyBlocker();
  const [bootstrapToken] = useState<string | null>(() => consumeBootstrapToken());
  const [step, setStep] = useState<Step>(() => (bootstrapToken ? { kind: "naming" } : { kind: "choose" }));
  const [title, setTitle] = useState(guessDeviceTitle);
  const [busy, setBusy] = useState(false);
  const [passwordMethods, setPasswordMethods] = useState({ canSignIn: false, canEnroll: false });
  const [passwordForm, setPasswordForm] = useState<"sign-in" | "setup" | null>(null);
  const pairing = useRef<AbortController | null>(null);
  useEffect(() => () => pairing.current?.abort(), []);
  useEffect(() => {
    if (!window.isSecureContext) return;
    const abort = new AbortController();
    void hub.passwordTOTP.getPasswordTOTPStatus({}, { signal: abort.signal }).then(
      ({ canSignIn, canEnroll }) => setPasswordMethods({ canSignIn, canEnroll }),
      () => {}, // Older hubs may not implement this service.
    );
    return () => abort.abort();
  }, []);

  const login = async () => {
    setBusy(true);
    await attempt(tr("Sign-in failed"), async () => {
      const start = await hub.auth.startLogin({ credential: { case: "passkey", value: {} } });
      const assertion = await assertPasskey(start.proofRequest.value as string);
      const { signIn } = await hub.auth.finishLogin({ login: start.login, proof: { case: "passkeyAssertion", value: assertion } });
      useAuth.setState({ me: signIn!.device! });
    });
    setBusy(false);
  };

  const pair = async () => {
    if (busy) return;
    pairing.current?.abort();
    const abort = new AbortController();
    pairing.current = abort;
    const { signal } = abort;
    setBusy(true);
    try {
      const start = await hub.auth.startPairing(
        { title: title.trim(), credential: { case: "passkey", value: {} }, bootstrap: bootstrapToken ?? "" },
        { signal },
      );
      setStep({ kind: "pairing", code: start.code, proven: false });
      const credential = await createPasskey(start.proofRequest.value as string);
      await hub.auth.finishPairing({ pairing: start.pairing, proof: { case: "passkeyCredential", value: credential } }, { signal });
      setStep({ kind: "pairing", code: start.code, proven: true });
      for (;;) {
        const res = await hub.auth.awaitPairing({ pairing: start.pairing }, { signal });
        if (res.state === PairingState.APPROVED) {
          useAuth.setState({ me: res.signIn!.device! });
          return;
        }
        if (res.state === PairingState.DENIED) {
          setStep({ kind: "ended", message: tr("This pairing was denied.") });
          break;
        }
        if (res.state === PairingState.EXPIRED) {
          setStep({ kind: "ended", message: tr("The pairing expired. Start again.") });
          break;
        }
      }
    } catch (err) {
      // A cancelled pairing was already reset by whoever cancelled it.
      if (signal.aborted) return;
      toast(tr("Pairing failed"), ConnectError.from(err).rawMessage);
      setStep({ kind: "naming" });
    }
    setBusy(false);
  };

  const cancel = () => {
    pairing.current?.abort();
    setStep({ kind: "choose" });
    setBusy(false);
  };

  if (passwordForm) return <PasswordSignIn mode={passwordForm} onBack={() => setPasswordForm(null)} />;

  return (
    <main className="flex min-h-0 flex-1 items-center-safe justify-center overflow-y-auto bg-background p-4">
      <Card className="w-full max-w-sm">
        <CardHeader>
          <div className="mb-2 flex items-center gap-2">
            <img src="/favicon.svg" alt="" className="size-6" />
            <span className="font-semibold text-sm tracking-tight">Tether</span>
          </div>
          <CardTitle>{step.kind === "pairing" ? tr("Waiting for approval") : step.kind === "naming" ? tr("Pair this device") : tr("Sign in")}</CardTitle>
          <CardDescription>
            {step.kind === "pairing"
              ? tr("Have a signed-in device or the hub's owner check the code below.")
              : step.kind === "naming"
                ? tr("This device creates a passkey just for this hub and can sign in once the owner approves it.")
                : tr("Sign in with the passkey on this device; pair it first if this is your first time.")}
          </CardDescription>
        </CardHeader>
        <CardPanel className="flex flex-col gap-3">
          {blocker && (
            <Alert variant="warning">
              <AlertDescription>{blocker}</AlertDescription>
            </Alert>
          )}
          {bootstrapToken && step.kind !== "ended" && (
            <Alert variant="info">
              <AlertDescription>{tr("First device: approved automatically once verified")}</AlertDescription>
            </Alert>
          )}
          {step.kind === "naming" && (
            <label className="flex flex-col gap-1.5 text-sm">
              <span className="text-muted-foreground text-xs">{tr("Device name, shown to the owner when approving")}</span>
              <Input value={title} onChange={(e) => setTitle(e.target.value)} />
            </label>
          )}
          {step.kind === "pairing" && <PairingCode code={step.code} proven={step.proven} desktop={false} bootstrap={!!bootstrapToken} />}
          {step.kind === "ended" && <p className="text-sm">{step.message}</p>}
        </CardPanel>
        <CardFooter className="flex-col items-stretch gap-2">
          {step.kind === "choose" && (
            <>
              <Button onClick={() => void login()} disabled={busy || !!blocker}>
                {busy ? <Spinner /> : <KeyRoundIcon />}{tr("Sign in with passkey")}</Button>
              <Button variant="outline" onClick={() => setStep({ kind: "naming" })} disabled={!!blocker}>
                <LaptopIcon />{tr("Pair this device")}</Button>
              {passwordMethods.canSignIn && (
                <Button variant="outline" onClick={() => setPasswordForm("sign-in")} disabled={busy}>
                  {tr("Sign in with password and authenticator")}
                </Button>
              )}
              {passwordMethods.canEnroll && (
                <Button variant="outline" onClick={() => setPasswordForm("setup")} disabled={busy}>
                  {tr("Set up password and authenticator")}
                </Button>
              )}
            </>
          )}
          {step.kind === "naming" && (
            <>
              <Button onClick={() => void pair()} disabled={busy || title.trim() === ""}>
                <KeyRoundIcon />{tr("Create passkey and request approval")}</Button>
              <Button variant="ghost" onClick={cancel}>{tr("Back")}</Button>
            </>
          )}
          {step.kind === "pairing" && (
            <Button variant="ghost" onClick={cancel}>{tr("Cancel")}</Button>
          )}
          {step.kind === "ended" && <Button onClick={() => setStep({ kind: "naming" })}>{tr("Pair again")}</Button>}
        </CardFooter>
      </Card>
    </main>
  );
}

function PairingCode({ code, proven, desktop, bootstrap = false }: { code: string; proven: boolean; desktop: boolean; bootstrap?: boolean }) {
  if (bootstrap && !proven) {
    return (
      <p className="flex items-center justify-center gap-2 py-2 text-muted-foreground text-xs">
        <Spinner className="size-3" />{tr("Create the passkey in the browser prompt; pairing finishes automatically once it's verified…")}</p>
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <p className="text-center font-mono font-semibold text-3xl tracking-[0.35em]" aria-label={tr("Code")}>
        {code}
      </p>
      <p className="flex items-center justify-center gap-2 text-muted-foreground text-xs">
        <Spinner className="size-3" />
        {proven ? tr("Waiting for the owner to approve…") : desktop ? tr("Signing with this desktop device's key…") : tr("Create the passkey in the browser prompt…")}
      </p>
      <div className="rounded-lg border border-border bg-muted/40 p-2.5 text-xs">
        <p className="text-muted-foreground">{tr("Click \"Approve\" on a signed-in device, or run this on the hub's machine:")}</p>
        <code className="mt-1 block font-mono">tether-hub approve {code}</code>
      </div>
    </div>
  );
}
