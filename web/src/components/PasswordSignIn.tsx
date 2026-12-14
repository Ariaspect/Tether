import { Code, ConnectError } from "@connectrpc/connect";
import { PairingState } from "@tether/proto/hub/v1/auth";
import { useEffect, useRef, useState } from "react";

import { Button } from "~/components/ui/button";
import { Card, CardDescription, CardFooter, CardHeader, CardPanel, CardTitle } from "~/components/ui/card";
import { Input } from "~/components/ui/input";
import { Spinner } from "~/components/ui/spinner";
import { tr } from "~/lib/i18n";
import { hub } from "~/rpc/client";
import { useAuth } from "~/state/auth";
import { toast } from "~/state/toast";

type SetupTicket = { pairing: string; setupToken: string };
type Setup =
  | { kind: "choose" }
  | { kind: "waiting"; code: string }
  | { kind: "scan"; ticket: SetupTicket; qrSrc: string; setupKey: string };

export function PasswordSignIn({ mode, onBack }: { mode: "sign-in" | "setup"; onBack: () => void }) {
  const [setup, setSetup] = useState<Setup>({ kind: "choose" });
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const pending = useRef<AbortController | null>(null);
  useEffect(() => () => pending.current?.abort(), []);
  const enrolling = mode === "setup";
  const choosing = enrolling && setup.kind === "choose";

  const startSetup = async () => {
    pending.current?.abort();
    const abort = new AbortController();
    pending.current = abort;
    const { signal } = abort;
    setBusy(true);
    try {
      const start = await hub.passwordTOTP.startPasswordTOTPSetup({ username }, { signal });
      const ticket = { pairing: start.pairing, setupToken: start.setupToken };
      setSetup({ kind: "waiting", code: start.code });
      setBusy(false);
      for (;;) {
        const result = await hub.passwordTOTP.awaitPasswordTOTPSetup(ticket, { signal });
        if (result.state === PairingState.APPROVED) {
          const image = btoa(String.fromCharCode(...result.qrPng));
          setSetup({ kind: "scan", ticket, qrSrc: `data:image/png;base64,${image}`, setupKey: result.setupKey });
          return;
        }
        if (result.state !== PairingState.PENDING) {
          toast(tr("Pairing failed"), result.state === PairingState.DENIED
            ? tr("This pairing was denied.") : tr("The pairing expired. Start again."));
          setSetup({ kind: "choose" });
          return;
        }
      }
    } catch (err) {
      if (signal.aborted) return;
      toast(tr("Pairing failed"), ConnectError.from(err).rawMessage);
      setSetup({ kind: "choose" });
      setBusy(false);
    }
  };

  const submit = async () => {
    if (busy) return;
    if (choosing) {
      await startSetup();
      return;
    }
    setBusy(true);
    try {
      const result = setup.kind === "scan"
        ? await hub.passwordTOTP.finishPasswordTOTPSetup({ ...setup.ticket, password, code })
        : await hub.passwordTOTP.signInWithPasswordTOTP({ username, password, code });
      if (result.device) useAuth.setState({ me: result.device });
    } catch (err) {
      const failure = ConnectError.from(err);
      toast(enrolling ? tr("Pairing failed") : tr("Sign-in failed"), failure.rawMessage, { tone: "error" });
      if (enrolling && failure.code !== Code.InvalidArgument) {
        setPassword("");
        setSetup({ kind: "choose" });
      }
    } finally {
      setCode("");
      setBusy(false);
    }
  };

  return (
    <main className="flex min-h-0 flex-1 items-center-safe justify-center overflow-y-auto bg-background p-4">
      <Card className="w-full max-w-sm">
        <CardHeader>
          <CardTitle>{enrolling ? tr("Set up password and authenticator") : tr("Sign in with password and authenticator")}</CardTitle>
          {setup.kind === "waiting" && <CardDescription>{tr("Ask the hub owner to approve this code in the hub terminal.")}</CardDescription>}
          {setup.kind === "scan" && <CardDescription>{tr("Scan this QR code with your authenticator app, then enter the code it shows.")}</CardDescription>}
        </CardHeader>
        <form onSubmit={(event) => { event.preventDefault(); void submit(); }}>
          <CardPanel className="flex flex-col gap-3">
            {(!enrolling || choosing) && (
              <label className="flex flex-col gap-1.5 text-sm">
                <span>{tr("Username")}</span>
                <Input value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="username"
                  required maxLength={64} pattern={choosing ? "[A-Za-z0-9][A-Za-z0-9._\\-]{0,63}" : undefined} />
              </label>
            )}
            {setup.kind === "waiting" && (
              <div className="space-y-2">
                <p className="text-center font-mono font-semibold text-3xl tracking-[0.3em]" aria-label={tr("Code")}>{setup.code}</p>
                <code className="block rounded-md bg-muted p-2 text-xs">tether-hub approve {setup.code}</code>
              </div>
            )}
            {setup.kind === "scan" && (
              <>
                <img src={setup.qrSrc} alt={tr("Authenticator setup QR code")} className="mx-auto w-48 bg-white [image-rendering:pixelated]" />
                <p className="break-words text-xs">{tr("Manual setup key")} <code className="font-mono">{setup.setupKey}</code></p>
              </>
            )}
            {(!enrolling || setup.kind === "scan") && (
              <>
                <label className="flex flex-col gap-1.5 text-sm">
                  <span>{tr("Password")}</span>
                  <Input type="password" value={password} onChange={(e) => setPassword(e.target.value)}
                    autoComplete={enrolling ? "new-password" : "current-password"} required minLength={enrolling ? 15 : undefined} maxLength={1024} />
                  {enrolling && <span className="text-muted-foreground text-xs">{tr("At least 15 characters")}</span>}
                </label>
                <label className="flex flex-col gap-1.5 text-sm">
                  <span>{tr("Authenticator code")}</span>
                  <Input value={code} onChange={(e) => setCode(e.target.value)} autoComplete="one-time-code"
                    inputMode="numeric" required pattern="[0-9]{6}" maxLength={6} />
                </label>
              </>
            )}
          </CardPanel>
          <CardFooter className="flex-col items-stretch gap-2">
            {setup.kind !== "waiting" && (
              <Button type="submit" disabled={busy}>
                {busy && <Spinner />}
                {choosing ? tr("Request approval") : enrolling ? tr("Finish setup") : tr("Sign in")}
              </Button>
            )}
            <Button type="button" variant="ghost" onClick={onBack} disabled={busy}>{tr("Back")}</Button>
          </CardFooter>
        </form>
      </Card>
    </main>
  );
}
