import { FitAddon } from "@xterm/addon-fit";
import { SearchAddon } from "@xterm/addon-search";
import { Unicode11Addon } from "@xterm/addon-unicode11";
import { WebLinksAddon } from "@xterm/addon-web-links";
import { WebglAddon } from "@xterm/addon-webgl";
import { Terminal, type ITerminalOptions } from "@xterm/xterm";
import "@xterm/xterm/css/xterm.css";
import { ClipboardPasteIcon, CopyIcon, EraserIcon, TextSelectIcon } from "lucide-react";
import { useEffect, useRef, useState } from "react";

import { create } from "@bufbuild/protobuf";
import { TerminalSizeSchema, type TerminalSize } from "@tether/proto/node/v1/terminal";

import { planTerminalInsert } from "~/components/panes/terminal/insert";
import { terminalKeyAction } from "~/components/panes/terminal/keyHandler";
import { pathLinks, type Cell } from "~/components/panes/terminal/pathLinks";
import { isTerminalResponse } from "~/components/panes/terminal/replayFilter";
import { attachTerminal, type TerminalStatus } from "~/components/panes/terminal/socket";
import { xtermTheme } from "~/components/panes/terminal/xtermTheme";
import { ContextMenu, ContextMenuItem, ContextMenuPopup, ContextMenuSeparator, ContextMenuTrigger } from "~/components/ui/context-menu";
import { desktopOpenExternal, isDesktop } from "~/lib/desktop";
import { resolvedMonoFont } from "~/lib/monoFont";
import { getSetting, onSettingsChange } from "~/lib/settings";
import { attempt } from "~/state/toast";
import { tr } from "~/lib/i18n";

export type TerminalInsertResult = { ok: true } | { ok: false; reason: string };

export interface XtermApi {
  clear(): void;
  focus(): void;
  size(): TerminalSize;
  selectAll(): void;
  selection(): string;
  paste(text: string): void;
  /** Safely inserts text without executing it, checking bracketed paste mode. */
  insert(text: string): TerminalInsertResult;
  send(data: string): void;
  search: SearchAddon;
}

/**
 * The terminal settings of this device, which change on a live terminal. The
 * font falls back to the code font, read from the settings: the page's
 * --font-mono follows them only after React's next commit.
 */
function settingsOptions(): ITerminalOptions {
  const family = getSetting("terminalFontFamily").trim() || getSetting("codeFontFamily");
  return {
    cursorBlink: getSetting("terminalCursorBlink"),
    cursorStyle: getSetting("terminalCursorStyle"),
    fontFamily: resolvedMonoFont(family),
    fontSize: getSetting("terminalFontSize"),
    scrollback: getSetting("terminalScrollback"),
  };
}

/** Loads the terminal's web fonts (matching @font-face in index.css) before xterm measures cell widths. */
function loadTerminalFonts(fontSize: number, fontFamily: string): Promise<unknown> {
  const specs = [
    `${fontSize}px ${fontFamily}`,
    `${fontSize}px "Maple Mono"`,
    `700 ${fontSize}px "Maple Mono"`,
    `${fontSize}px "Symbols Nerd Font Mono"`,
  ];
  return Promise.all([...specs.map((spec) => document.fonts.load(spec).catch(() => {})), document.fonts.ready]);
}

/**
 * How often at most a resize goes to the node while the pane is dragged: the
 * node handles input and resizes in turn, and a tmux resize takes over 100 ms,
 * so one per frame would hold typing up for seconds.
 */
const RESIZE_MS = 150;

/**
 * How long to wait after the terminal's first output for the shell to enable
 * bracketed paste mode (DECSET 2004) before falling back to plain-mode insert.
 */
const INSERT_GRACE_MS = 1200;

/** Makes the paths a line of output shows clickable, over the cells they take: a CJK character takes two. */
function pathLinkProvider(term: Terminal, open: (path: string, line?: number) => void) {
  return term.registerLinkProvider({
    provideLinks(y, callback) {
      const buffer = term.buffer.active;
      const line = buffer.getLine(y - 1)!;
      const cell = buffer.getNullCell();
      const cells: Cell[] = [];
      for (let x = 0; x < line.length; x++) {
        line.getCell(x, cell);
        cells.push({ chars: cell.getChars(), width: cell.getWidth() });
      }
      callback(
        pathLinks(cells).map((link) => ({
          text: link.text,
          range: { start: { x: link.start, y }, end: { x: link.end, y } },
          activate: () => open(link.path, link.line),
        })),
      );
    },
  });
}

/** A URL in the output opens in the browser; the desktop app's window has none of its own to open it in. */
function openUrl(uri: string) {
  if (isDesktop()) void attempt(tr("Couldn't open the link"), () => desktopOpenExternal(uri));
  else window.open(uri, "_blank", "noopener");
}

/** A touch screen types through MobileTerminalBar: focusing xterm's hidden textarea would raise a keyboard without IME. */
const touch = () => matchMedia("(pointer: coarse)").matches;

/**
 * One terminal's screen, flat on the page, attached for as long as it is
 * shown: it follows the theme and the terminal settings without reattaching.
 */
export function XtermView(p: {
  nodeId: string;
  name: string;
  /** Takes the keyboard when set, at mount or later, then calls onFocused. */
  autoFocus?: boolean;
  onFocused?: () => void;
  /** The live terminal's api, and undefined once it is gone. */
  onApi?: (api: XtermApi | undefined) => void;
  onOpenPath?: (path: string, line?: number) => void;
  /** Called on TERMINAL_FIND_KEYS in the terminal (⌘F on a Mac, Ctrl+Shift+F elsewhere), instead of the browser's find. */
  onFind?: () => void;
  /** How the connection stands, for a notice while it is down. */
  onStatus?: (status: TerminalStatus) => void;
  /** Fired once the terminal is attached and has finished rendering its first non-empty snapshot or prompt output. */
  onReady?: () => void;
}) {
  const host = useRef<HTMLDivElement>(null);
  const term = useRef<Terminal>(null);
  const callbacks = useRef(p);
  callbacks.current = p;
  const [selected, setSelected] = useState(false);
  const { nodeId, name, autoFocus } = p;

  useEffect(() => {
    const initial = settingsOptions();
    const t = new Terminal({
      allowProposedApi: true,
      cursorInactiveStyle: "outline",
      lineHeight: 1.0,
      drawBoldTextInBrightColors: false,
      macOptionIsMeta: true,
      theme: xtermTheme(),
      ...initial,
    });
    const fit = new FitAddon();
    const search = new SearchAddon();
    t.loadAddon(fit);
    t.loadAddon(search);
    t.loadAddon(new WebLinksAddon((_, uri) => openUrl(uri)));
    t.loadAddon(new Unicode11Addon());
    t.unicode.activeVersion = "11";
    term.current = t;

    // Fitted only while shown: a hidden pane measures 0×0, which fits to 2×1 and would squash the shell's lines.
    let disposed = false;
    let opened = false;
    let shown!: () => void;
    const sized = new Promise<void>((resolve) => (shown = resolve));
    let frame = 0;
    const resized = new ResizeObserver(([entry]) => {
      const { width, height } = entry!.contentRect;
      if (width === 0 || height === 0) return;
      shown();
      if (!opened) return;
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => fit.fit());
    });
    resized.observe(host.current!);

    // Forces xterm's CharSizeService to re-measure and redraw when a font face finishes loading late.
    const remeasure = () => {
      if (disposed || !opened) return;
      const family = t.options.fontFamily;
      t.options.fontFamily = family === "monospace" ? "ui-monospace" : "monospace";
      t.options.fontFamily = family;
      t.clearTextureAtlas();
      if (host.current!.clientWidth > 0 && host.current!.clientHeight > 0) fit.fit();
    };
    document.fonts.addEventListener("loadingdone", remeasure);

    // Open and attach once sized and measured in the web font: the start tells the node how big to make the pty.
    const ready = Promise.all([sized, loadTerminalFonts(initial.fontSize!, initial.fontFamily!)]).then(() => {
      if (disposed) return;
      t.open(host.current!);
      opened = true;
      const webgl = new WebglAddon();
      webgl.onContextLoss(() => webgl.dispose());
      t.loadAddon(webgl);
      fit.fit();
      if (callbacks.current.autoFocus && !touch()) t.focus();
    });

    const links = p.onOpenPath && pathLinkProvider(t, (path, line) => callbacks.current.onOpenPath!(path, line));
    t.attachCustomKeyEventHandler((e) => {
      const action = terminalKeyAction(e, {
        hasSelection: t.hasSelection(),
        canFind: !!callbacks.current.onFind,
      });
      switch (action) {
        case "xterm":
          return true;
        case "find":
          e.preventDefault();
          callbacks.current.onFind!();
          return false;
        case "browser-paste":
          return false;
        case "copy":
        case "copy-clear":
          e.preventDefault();
          void attempt(tr("Couldn't copy"), () => navigator.clipboard.writeText(t.getSelection()));
          if (action === "copy-clear") t.clearSelection();
          return false;
        case "consume":
          e.preventDefault();
          return false;
      }
    });

    const size = () => create(TerminalSizeSchema, { cols: t.cols, rows: t.rows });
    const encoder = new TextEncoder();
    // Counts in-flight snapshot writes so replayed DA/DSR/OSC queries do not send stale answers back to the PTY.
    let replayPending = 0;
    // Wait until snapshot replay finishes and either bracketed paste mode turns on
    // or a short grace period elapses after first output (for shells without DECSET 2004).
    let insertReady = false;
    let graceTimer: ReturnType<typeof setTimeout> | undefined;
    const notifyInsertReady = () => {
      if (insertReady) return;
      insertReady = true;
      clearTimeout(graceTimer);
      graceTimer = undefined;
      callbacks.current.onReady?.();
    };
    const checkInsertReady = () => {
      if (insertReady || replayPending > 0) return;
      if (t.modes.bracketedPasteMode) {
        notifyInsertReady();
        return;
      }
      graceTimer ??= setTimeout(notifyInsertReady, INSERT_GRACE_MS);
    };
    const socket = attachTerminal(
      nodeId,
      name,
      {
        size,
        snapshot: (data) => {
          t.reset();
          if (data.length === 0) return;
          replayPending++;
          t.write(data, () => {
            replayPending = Math.max(0, replayPending - 1);
            checkInsertReady();
          });
        },
        output: (data) => {
          if (!insertReady && data.length > 0) t.write(data, checkInsertReady);
          else t.write(data);
        },
        exited: (code) => t.write(tr("\r\n\u001b[2m[process exited with code {0}]\u001b[0m", code)),
        status: (status) => callbacks.current.onStatus?.(status),
      },
      ready,
    );
    t.onData((data) => {
      if (replayPending > 0 && isTerminalResponse(data)) return;
      socket.input(encoder.encode(data));
    });
    t.onBinary((data) => {
      if (replayPending > 0) return;
      socket.input(Uint8Array.from(data, (c) => c.charCodeAt(0)));
    });
    // The screen follows the pane at once; the node hears the size it settled on at most every RESIZE_MS.
    let resizing: ReturnType<typeof setTimeout> | undefined;
    t.onResize(() => {
      resizing ??= setTimeout(() => {
        resizing = undefined;
        socket.resize(size());
      }, RESIZE_MS);
    });

    const themed = new MutationObserver(() => (t.options.theme = xtermTheme()));
    themed.observe(document.documentElement, { attributes: true, attributeFilter: ["class", "data-theme"] });
    const unsubscribe = onSettingsChange(() => {
      const next = settingsOptions();
      t.options = next;
      if (opened && host.current!.clientWidth > 0 && host.current!.clientHeight > 0) {
        void loadTerminalFonts(next.fontSize!, next.fontFamily!).then(remeasure);
      }
    });

    callbacks.current.onApi?.({
      clear: () => t.clear(),
      focus: () => {
        if (!touch()) t.focus();
      },
      size,
      selectAll: () => t.selectAll(),
      selection: () => t.getSelection(),
      paste: (text) => t.paste(text),
      insert: (text) => {
        const plan = planTerminalInsert(text, t.modes.bracketedPasteMode);
        if (plan.kind === "refuse") return { ok: false, reason: plan.reason };
        if (plan.kind === "paste") t.paste(plan.text);
        else socket.input(encoder.encode(plan.text));
        return { ok: true };
      },
      send: (data) => socket.input(encoder.encode(data)),
      search,
    });

    return () => {
      disposed = true;
      callbacks.current.onApi?.(undefined);
      clearTimeout(graceTimer);
      clearTimeout(resizing);
      cancelAnimationFrame(frame);
      document.fonts.removeEventListener("loadingdone", remeasure);
      unsubscribe();
      themed.disconnect();
      resized.disconnect();
      links?.dispose();
      socket.close();
      t.dispose();
      term.current = null;
    };
  }, [nodeId, name]);

  useEffect(() => {
    if (!autoFocus) return;
    if (!touch()) term.current!.focus();
    callbacks.current.onFocused?.();
  }, [autoFocus, name]);

  const run = (action: (t: Terminal) => void) => () => {
    action(term.current!);
    term.current!.focus();
  };
  // The clipboard may be refused: an insecure page, a denied permission, a WebView without it.
  const copy = () => {
    void attempt(tr("Couldn't copy"), () => navigator.clipboard.writeText(term.current!.getSelection()));
    term.current!.focus();
  };
  const paste = async () => {
    const text = await attempt(tr("Couldn't read the clipboard"), () => navigator.clipboard.readText());
    if (text !== undefined) run((t) => t.paste(text))();
  };

  return (
    <ContextMenu onOpenChange={(open) => open && setSelected(term.current!.hasSelection())}>
      <ContextMenuTrigger
        render={<div data-terminal={name} className="h-full w-full overflow-hidden bg-(--terminal-background) px-3 pt-3 pb-1" />}
      >
        <div ref={host} className="h-full w-full overflow-hidden" />
      </ContextMenuTrigger>
      <ContextMenuPopup className="w-40">
        <ContextMenuItem disabled={!selected} onClick={copy}>
          <CopyIcon />{tr("Copy")}</ContextMenuItem>
        <ContextMenuItem onClick={() => void paste()}>
          <ClipboardPasteIcon />{tr("Paste")}</ContextMenuItem>
        <ContextMenuItem onClick={run((t) => t.selectAll())}>
          <TextSelectIcon />{tr("Select all")}</ContextMenuItem>
        <ContextMenuSeparator />
        <ContextMenuItem onClick={run((t) => t.clear())}>
          <EraserIcon />{tr("Clear")}</ContextMenuItem>
      </ContextMenuPopup>
    </ContextMenu>
  );
}
