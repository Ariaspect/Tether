// Monaco editor and inline review view, loaded lazily in its own chunk
// (docs/ide.md §7, §12, §13).

import { Code, ConnectError } from "@connectrpc/connect";
import { AlertCircleIcon, FileQuestionIcon, MessageSquareQuoteIcon } from "lucide-react";
import { useEffect, useRef, useState, useSyncExternalStore } from "react";

import { PaneEmpty } from "~/components/panes/PaneEmpty";
import { Skeleton } from "~/components/ui/skeleton";
import { IDE_SETTINGS_URI, ideSettingsSchema, isIdeSettingsPath, serializeIdeSettings } from "~/lib/ideSettings";
import { resolvedMonoFont } from "~/lib/monoFont";
import { isMac } from "~/lib/platform";
import { onSettingsChange, useSetting } from "~/lib/settings";
import { nodeApi } from "~/rpc/client";
import { panes } from "~/state/panes";
import { toast } from "~/state/toast";

import "./editor.css";
import { acceptHunk, readLinesText, replaceLinesEdit, resolveEditorMode, type HunkChange } from "./hunks";
import { firstLineOf } from "./language";
import { editorUriString, modelPool, type ConflictKind, type ModelEntry } from "./models";
import { ensureJsonSchema, ensureLanguage, ensureLanguageId, ensureMonacoReady, monaco } from "./monaco";
import { bindActiveEditor } from "./monaco-bridge";
import { ConflictBanner, ReviewBar } from "./ReviewBar";
import type { EditorTabProps } from "./types";
import { tr, trx } from "~/lib/i18n";

/** Thresholds above which syntax highlighting and word wrap are turned off (docs/ide.md §7). */
const LARGE_TEXT_LENGTH = 256 * 1024;
const MAX_LINE_LENGTH = 4_000;
/** Unchanged regions fold only up to this many hunks (docs/ide.md §7). */
const FOLD_HUNK_LIMIT = 50;

const MOD_N = isMac ? "⌘N" : "Ctrl+N";
const MOD_Y = isMac ? "⌘Y" : "Ctrl+Y";
const MOD_L = isMac ? "⌘L" : "Ctrl+L";

type MonacoEntry = ModelEntry<monaco.editor.ITextModel>;

type LoadState =
  | { status: "loading"; key: string }
  | { status: "ready"; key: string; large: boolean }
  | { status: "fallback"; key: string }
  | { status: "error"; key: string; error: ConnectError };

function isLargeText(text: string): boolean {
  if (text.length > LARGE_TEXT_LENGTH) return true;
  let start = 0;
  while (start < text.length) {
    const nl = text.indexOf("\n", start);
    const end = nl === -1 ? text.length : nl;
    if (end - start > MAX_LINE_LENGTH) return true;
    if (nl === -1) break;
    start = nl + 1;
  }
  return false;
}

function isFallbackMime(mimeType: string): boolean {
  return (
    mimeType.startsWith("image/") ||
    mimeType.startsWith("video/") ||
    mimeType.startsWith("audio/") ||
    mimeType === "application/pdf"
  );
}

function getEntry(wsKey: string, path: string): MonacoEntry | undefined {
  return modelPool.get(wsKey, path) as MonacoEntry | undefined;
}

function getOrCreateModel(
  scheme: "tether" | "tether-base",
  nodeId: string,
  workspace: string,
  path: string,
  text: string,
  lang: string,
): monaco.editor.ITextModel {
  const uri = monaco.Uri.parse(
    scheme === "tether" && isIdeSettingsPath(path) ? IDE_SETTINGS_URI : editorUriString(scheme, nodeId, workspace, path),
  );
  const existing = monaco.editor.getModel(uri);
  if (existing) {
    if (existing.getValue() !== text) existing.setValue(text);
    if (existing.getLanguageId() !== lang) monaco.editor.setModelLanguage(existing, lang);
    return existing;
  }
  return monaco.editor.createModel(text, lang, uri);
}

function hunkAnchorLine(change: HunkChange, lineCount: number): number {
  const raw = change.modifiedEndLineNumber > 0 ? change.modifiedEndLineNumber : Math.max(change.modifiedStartLineNumber, 1);
  return Math.max(1, Math.min(raw, lineCount));
}

function hunkStartLine(change: HunkChange, lineCount: number): number {
  return Math.max(1, Math.min(Math.max(change.modifiedStartLineNumber, 1), lineCount));
}

function findHunkIndexAtLine(changes: readonly HunkChange[], line: number): number {
  const idx = changes.findIndex((c) => {
    const start = Math.max(c.modifiedStartLineNumber, 1);
    const end = c.modifiedEndLineNumber > 0 ? c.modifiedEndLineNumber : start;
    return line >= start && line <= end;
  });
  return idx;
}

function sameHunk(a: HunkChange, b: HunkChange): boolean {
  return (
    a.originalStartLineNumber === b.originalStartLineNumber &&
    a.originalEndLineNumber === b.originalEndLineNumber &&
    a.modifiedStartLineNumber === b.modifiedStartLineNumber &&
    a.modifiedEndLineNumber === b.modifiedEndLineNumber
  );
}

function buildHunkWidget(
  modified: monaco.editor.ICodeEditor,
  change: HunkChange,
  onReject: (c: HunkChange) => void,
  onAccept: (c: HunkChange) => void,
  onRejectMenu?: (c: HunkChange, anchor: DOMRect) => void,
): monaco.editor.IContentWidget {
  const node = document.createElement("div");
  node.className = "ide-hunk-actions";

  const addButton = (label: string, shortcut: string, variant: "reject" | "accept", run: () => void) => {
    const btn = document.createElement("button");
    btn.type = "button";
    btn.className = `ide-hunk-btn ide-hunk-btn--${variant}`;
    btn.innerHTML = `${label}<span class="ide-hunk-kbd">${shortcut}</span>`;
    btn.onmousedown = (e) => {
      e.preventDefault();
      e.stopPropagation();
      run();
    };
    node.append(btn);
  };

  addButton(tr("Deny"), MOD_N, "reject", () => onReject(change));
  if (onRejectMenu) {
    const more = document.createElement("button");
    more.type = "button";
    more.className = "ide-hunk-btn ide-hunk-btn--reject ide-hunk-btn--more";
    more.title = tr("More reject actions");
    more.setAttribute("aria-label", tr("More reject actions"));
    more.innerHTML =
      '<svg width="10" height="10" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><path d="m6 9 6 6 6-6"/></svg>';
    more.onmousedown = (e) => {
      e.preventDefault();
      e.stopPropagation();
      onRejectMenu(change, more.getBoundingClientRect());
    };
    node.append(more);
  }
  addButton(tr("Accept"), MOD_Y, "accept", () => onAccept(change));

  return {
    getId: () => `ide-hunk-${change.modifiedStartLineNumber}-${change.originalStartLineNumber}`,
    getDomNode: () => node,
    getPosition: () => {
      const model = modified.getModel();
      if (!model) return null;
      const lineNumber = hunkAnchorLine(change, model.getLineCount());
      return {
        position: { lineNumber, column: model.getLineMaxColumn(lineNumber) },
        preference: [monaco.editor.ContentWidgetPositionPreference.EXACT],
      };
    },
  };
}

export default function EditorView(props: EditorTabProps) {
  const {
    nodeId,
    workspace,
    wsKey,
    path,
    line,
    lineNonce,
    revealHunkNonce,
    reviewing,
    reviewRev,
    fallback,
    onQuote,
    hasNextReviewFile,
    onNextReviewFile,
    onRejectWithReason,
    onUserEdit,
    onCursor,
  } = props;
  const tabKey = `${wsKey}\0${path}`;

  const codeFontSize = useSetting("codeFontSize");
  const codeFontFamily = useSetting("codeFontFamily");
  const codeWrap = useSetting("codeWrap");
  const editorTabSize = useSetting("editorTabSize");
  const editorInsertSpaces = useSetting("editorInsertSpaces");
  const editorMinimap = useSetting("editorMinimap");
  const editorStickyScroll = useSetting("editorStickyScroll");

  const [load, setLoad] = useState<LoadState>(() => {
    const existing = getEntry(wsKey, path);
    if (existing && (!reviewing || existing.baseModel !== null)) {
      return { status: "ready", key: tabKey, large: isLargeText(existing.model.getValue()) };
    }
    return { status: "loading", key: tabKey };
  });
  const [viewingDiskDiff, setViewingDiskDiff] = useState(false);
  const [busy, setBusy] = useState(false);
  const [hunkCount, setHunkCount] = useState(0);
  const [activeHunk, setActiveHunk] = useState(0);
  const [hasSelection, setHasSelection] = useState(false);
  const [rejectMenu, setRejectMenu] = useState<{ change: HunkChange; top: number; left: number } | null>(null);

  const conflict: ConflictKind | null = useSyncExternalStore(
    modelPool.subscribe,
    () => modelPool.conflictOf(wsKey, path),
    () => null,
  );
  const saveError: string | null = useSyncExternalStore(
    modelPool.subscribe,
    () => modelPool.saveErrorOf(wsKey, path),
    () => null,
  );

  const hostRef = useRef<HTMLDivElement>(null);
  const codeEditorRef = useRef<monaco.editor.IStandaloneCodeEditor | null>(null);
  const diffEditorRef = useRef<monaco.editor.IStandaloneDiffEditor | null>(null);
  const diskModelRef = useRef<monaco.editor.ITextModel | null>(null);
  const hunksRef = useRef<HunkChange[]>([]);
  const activeHunkRef = useRef(0);
  const busyRef = useRef(false);
  const onQuoteRef = useRef(onQuote);
  onQuoteRef.current = onQuote;
  const onRejectWithReasonRef = useRef(onRejectWithReason);
  onRejectWithReasonRef.current = onRejectWithReason;
  const onUserEditRef = useRef(onUserEdit);
  onUserEditRef.current = onUserEdit;
  const onCursorRef = useRef(onCursor);
  onCursorRef.current = onCursor;
  const lastRevealNonceRef = useRef(revealHunkNonce ?? 0);
  const pendingRevealHunkRef = useRef((revealHunkNonce ?? 0) > 0 && !getEntry(wsKey, path)?.viewState);

  const setBusyState = (next: boolean) => {
    busyRef.current = next;
    setBusy(next);
  };

  // Reset per-tab transient UI state when switching files.
  useEffect(() => {
    setViewingDiskDiff(false);
    setHunkCount(0);
    setActiveHunk(0);
    activeHunkRef.current = 0;
    setHasSelection(false);
    setRejectMenu(null);
    pendingRevealHunkRef.current = false;
  }, [tabKey]);

  // Dismiss the hunk reject menu on outside pointerdown or Escape.
  useEffect(() => {
    if (!rejectMenu) return;
    const close = () => setRejectMenu(null);
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setRejectMenu(null);
    };
    window.addEventListener("pointerdown", close);
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("pointerdown", close);
      window.removeEventListener("keydown", onKey);
    };
  }, [rejectMenu]);

  // Clear disk-diff overlay once conflict is resolved.
  useEffect(() => {
    if (conflict === null) setViewingDiskDiff(false);
  }, [conflict]);

  // Fetch file or review pair; keep unsaved edits untouched on reviewRev updates.
  useEffect(() => {
    let cancelled = false;
    const existing = getEntry(wsKey, path);
    const alreadyReady = existing !== undefined && (!reviewing || existing.baseModel !== null);
    if (alreadyReady) {
      setLoad({ status: "ready", key: tabKey, large: isLargeText(existing.model.getValue()) });
    } else {
      setLoad({ status: "loading", key: tabKey });
    }

    const fetchContent = async () => {
      await ensureMonacoReady();
      if (isIdeSettingsPath(path)) {
        await ensureJsonSchema(IDE_SETTINGS_URI, ideSettingsSchema());
        return {
          binary: false,
          truncated: false,
          mimeType: "application/json",
          text: serializeIdeSettings(),
          sha256: "",
          baseText: "",
          baseExists: false,
          baseSha256: "",
        };
      }
      if (reviewing) {
        const res = await nodeApi(nodeId).review.getReviewFile({ workspace, path });
        return {
          binary: res.binary,
          truncated: res.truncated,
          mimeType: "",
          text: res.text,
          sha256: res.sha256,
          baseText: res.baseText,
          baseExists: res.baseExists,
          baseSha256: res.baseSha256,
        };
      }
      const res = await nodeApi(nodeId).files.readFile({ workspace, path });
      return {
        binary: res.binary,
        truncated: res.truncated,
        mimeType: res.mimeType,
        text: res.text,
        sha256: res.sha256,
        baseText: "",
        baseExists: false,
        baseSha256: "",
      };
    };

    fetchContent()
      .then(async (data) => {
        if (cancelled) return;
        if (data.binary || data.truncated || (!reviewing && isFallbackMime(data.mimeType))) {
          if (getEntry(wsKey, path)) modelPool.close(wsKey, path);
          setLoad({ status: "fallback", key: tabKey });
          return;
        }

        const large = isLargeText(data.text) || (reviewing && isLargeText(data.baseText));
        const override = getEntry(wsKey, path)?.languageOverride;
        const lang = isIdeSettingsPath(path)
          ? await ensureLanguageId("json")
          : override
            ? await ensureLanguageId(override)
            : await ensureLanguage(path, large, firstLineOf(data.text));
        if (cancelled) return;

        let entry = getEntry(wsKey, path);
        if (!entry) {
          const model = getOrCreateModel("tether", nodeId, workspace, path, data.text, lang);
          const baseModel = reviewing
            ? getOrCreateModel("tether-base", nodeId, workspace, path, data.baseText, lang)
            : null;
          entry = modelPool.register({
            nodeId,
            workspace,
            wsKey,
            path,
            model,
            sha256: data.sha256,
            baseModel,
            baseExists: data.baseExists,
            baseSha256: data.baseSha256,
          }) as MonacoEntry;
        } else {
          if (reviewing) {
            if (!entry.baseModel) {
              entry.baseModel = getOrCreateModel("tether-base", nodeId, workspace, path, data.baseText, lang);
            } else if (entry.baseModel.getValue() !== data.baseText) {
              entry.baseModel.setValue(data.baseText);
            }
            entry.baseExists = data.baseExists;
            entry.baseSha256 = data.baseSha256;
          }
          if (!entry.dirty) {
            const active = diffEditorRef.current?.getModifiedEditor() ?? codeEditorRef.current;
            const savedScroll = active?.getModel() === entry.model ? active.getScrollTop() : undefined;
            const savedView = active?.getModel() === entry.model ? active.saveViewState() : undefined;
            if (data.text !== entry.model.getValue() || data.sha256 !== entry.sha256) {
              modelPool.syncFromDisk(wsKey, path, data.text, data.sha256);
              if (active && active.getModel() === entry.model) {
                if (savedView) active.restoreViewState(savedView);
                if (savedScroll !== undefined) active.setScrollTop(savedScroll);
              }
            }
          } else if (data.sha256 !== entry.sha256) {
            modelPool.setConflict(wsKey, path, "disk-changed", { text: data.text, sha256: data.sha256 });
          }
        }

        setLoad({ status: "ready", key: tabKey, large });
      })
      .catch((err) => {
        if (cancelled) return;
        const connectErr = ConnectError.from(err);
        if (alreadyReady) {
          toast(tr("Couldn't refresh the file"), connectErr.rawMessage, { tone: "error" });
        } else {
          setLoad({ status: "error", key: tabKey, error: connectErr });
        }
      });

    return () => {
      cancelled = true;
    };
  }, [nodeId, workspace, wsKey, path, tabKey, reviewing, reviewRev]);

  // Keep a clean settings.json tab in sync when preferences change from the UI.
  useEffect(() => {
    if (!isIdeSettingsPath(path)) return;
    return onSettingsChange(() => {
      const entry = getEntry(wsKey, path);
      if (!entry || entry.dirty) return;
      const next = serializeIdeSettings();
      if (next === entry.model.getValue()) return;
      const active = codeEditorRef.current;
      const savedScroll = active?.getModel() === entry.model ? active.getScrollTop() : undefined;
      const savedView = active?.getModel() === entry.model ? active.saveViewState() : undefined;
      modelPool.syncFromDisk(wsKey, path, next, "");
      if (active && active.getModel() === entry.model) {
        if (savedView) active.restoreViewState(savedView);
        if (savedScroll !== undefined) active.setScrollTop(savedScroll);
      }
    });
  }, [wsKey, path]);

  // Actions shared between Monaco keybindings, hunk widgets, and floating review bar.
  const activeCodeEditor = () => diffEditorRef.current?.getModifiedEditor() ?? codeEditorRef.current;

  const quoteSelection = () => {
    const editor = activeCodeEditor();
    const model = editor?.getModel();
    const sel = editor?.getSelection();
    if (!model || !sel || sel.isEmpty()) return;
    const endLine =
      sel.endColumn === 1 && sel.endLineNumber > sel.startLineNumber ? sel.endLineNumber - 1 : sel.endLineNumber;
    onQuoteRef.current({
      path,
      startLine: sel.startLineNumber,
      endLine,
      text: model.getValueInRange(sel),
    });
  };

  const handleSave = async (force = false) => {
    try {
      await modelPool.save(wsKey, path, force);
    } catch (err) {
      if (!isIdeSettingsPath(path)) {
        toast(tr("Save failed"), ConnectError.from(err).rawMessage, { tone: "error" });
      }
    }
  };

  const acceptSingleHunk = async (change: HunkChange) => {
    if (busyRef.current) return;
    const entry = getEntry(wsKey, path);
    if (!entry?.baseModel) return;
    setBusyState(true);
    try {
      // Never write unsaved edits into baseline before they are persisted (docs/ide.md §5.5).
      if (entry.dirty) {
        await modelPool.save(wsKey, path);
        if (entry.dirty || entry.conflict === "save-conflict") return;
      }
      const nextBase = acceptHunk(entry.baseModel.getValue(), entry.model.getValue(), change);
      const res = await nodeApi(nodeId).review.setReviewBase({
        workspace,
        path,
        baseText: nextBase,
        expectedBaseSha256: entry.baseSha256,
      });
      entry.baseSha256 = res.baseSha256;
      entry.baseExists = true;
      entry.baseModel.setValue(nextBase);
    } catch (err) {
      toast(tr("Couldn't accept the change"), ConnectError.from(err).rawMessage, { tone: "error" });
    } finally {
      setBusyState(false);
    }
  };

  const rejectSingleHunk = async (change: HunkChange, withReason = false) => {
    if (busyRef.current) return;
    const entry = getEntry(wsKey, path);
    if (!entry) return;
    if (!entry.baseExists) {
      setBusyState(true);
      try {
        const lineCount = entry.model.getLineCount();
        const rejectedText = withReason ? entry.model.getValue() : "";
        await nodeApi(nodeId).review.rejectFiles({ workspace, paths: [path] });
        modelPool.syncFromDisk(wsKey, path, "", "");
        if (withReason && onRejectWithReasonRef.current) {
          onRejectWithReasonRef.current({ path, startLine: 1, endLine: lineCount, original: "", modified: rejectedText });
        }
      } catch (err) {
        toast(tr("Couldn't reject the file"), ConnectError.from(err).rawMessage, { tone: "error" });
      } finally {
        setBusyState(false);
      }
      return;
    }
    const modified = diffEditorRef.current?.getModifiedEditor();
    if (!entry.baseModel || !modified) return;
    setBusyState(true);
    try {
      const wasDirty = entry.dirty;
      const replacement = readLinesText(entry.baseModel, change.originalStartLineNumber, change.originalEndLineNumber);
      const rejectedText = withReason
        ? readLinesText(entry.model, change.modifiedStartLineNumber, change.modifiedEndLineNumber)
        : null;
      const edit = replaceLinesEdit(entry.model, change.modifiedStartLineNumber, change.modifiedEndLineNumber, replacement);
      modified.pushUndoStop();
      modified.executeEdits("reject-hunk", [
        {
          range: new monaco.Range(edit.startLineNumber, edit.startColumn, edit.endLineNumber, edit.endColumn),
          text: edit.text,
        },
      ]);
      modified.pushUndoStop();
      if (!wasDirty) {
        await modelPool.save(wsKey, path);
      }
      if (withReason && onRejectWithReasonRef.current) {
        const lineCount = entry.model.getLineCount();
        let startLine: number;
        let endLine: number;
        if (change.originalEndLineNumber > 0) {
          startLine = change.modifiedEndLineNumber === 0 ? change.modifiedStartLineNumber + 1 : change.modifiedStartLineNumber;
          endLine = startLine + (change.originalEndLineNumber - change.originalStartLineNumber);
        } else {
          startLine = Math.max(1, Math.min(change.modifiedStartLineNumber, lineCount));
          endLine = startLine;
        }
        onRejectWithReasonRef.current({
          path,
          startLine,
          endLine,
          original: replacement ?? "",
          modified: rejectedText ?? "",
        });
      }
    } catch (err) {
      toast(tr("Couldn't reject the change"), ConnectError.from(err).rawMessage, { tone: "error" });
    } finally {
      setBusyState(false);
    }
  };

  const openRejectMenu = (change: HunkChange, anchor: DOMRect) => {
    const box = hostRef.current!.getBoundingClientRect();
    const flipUp = box.bottom - anchor.bottom < 84;
    const top = flipUp ? Math.max(8, anchor.top - box.top - 36) : anchor.bottom - box.top + 4;
    const left = Math.max(8, Math.min(anchor.left - box.left, box.width - 156));
    setRejectMenu((cur) => (cur && sameHunk(cur.change, change) ? null : { change, top, left }));
  };

  const acceptAllHunks = async () => {
    if (busyRef.current) return;
    const entry = getEntry(wsKey, path);
    if (!entry) return;
    setBusyState(true);
    try {
      if (entry.dirty) {
        await modelPool.save(wsKey, path);
        if (entry.dirty || entry.conflict === "save-conflict") return;
      }
      await nodeApi(nodeId).review.acceptFiles({ workspace, paths: [path] });
      if (entry.baseModel) {
        entry.baseModel.setValue(entry.model.getValue());
        entry.baseSha256 = entry.sha256;
        entry.baseExists = true;
      }
    } catch (err) {
      toast(tr("Couldn't accept the file"), ConnectError.from(err).rawMessage, { tone: "error" });
    } finally {
      setBusyState(false);
    }
  };

  const rejectAllHunks = async () => {
    if (busyRef.current) return;
    const entry = getEntry(wsKey, path);
    if (!entry) return;
    setBusyState(true);
    try {
      await nodeApi(nodeId).review.rejectFiles({ workspace, paths: [path] });
      const nextText = entry.baseExists && entry.baseModel ? entry.baseModel.getValue() : "";
      const nextSha = entry.baseExists ? entry.baseSha256 : "";
      modelPool.syncFromDisk(wsKey, path, nextText, nextSha);
    } catch (err) {
      toast(tr("Couldn't reject the file"), ConnectError.from(err).rawMessage, { tone: "error" });
    } finally {
      setBusyState(false);
    }
  };

  const jumpToHunk = (index: number) => {
    const changes = hunksRef.current;
    const editor = activeCodeEditor();
    const model = editor?.getModel();
    if (!editor || !model || changes.length === 0) return;
    const wrapped = ((index % changes.length) + changes.length) % changes.length;
    const target = hunkStartLine(changes[wrapped]!, model.getLineCount());
    activeHunkRef.current = wrapped;
    setActiveHunk(wrapped);
    editor.setPosition({ lineNumber: target, column: 1 });
    editor.revealLineInCenter(target);
    editor.focus();
  };

  const toggleConflictDiff = async () => {
    if (viewingDiskDiff) {
      setViewingDiskDiff(false);
      return;
    }
    const entry = getEntry(wsKey, path);
    if (!entry) return;
    if (entry.diskText === null) {
      setBusyState(true);
      try {
        const res = await nodeApi(nodeId).files.readFile({ workspace, path });
        modelPool.setConflict(wsKey, path, entry.conflict, { text: res.text, sha256: res.sha256 });
      } catch (err) {
        toast(tr("Couldn't read the file from disk"), ConnectError.from(err).rawMessage, { tone: "error" });
        return;
      } finally {
        setBusyState(false);
      }
    }
    setViewingDiskDiff(true);
  };

  const reloadFromDisk = async () => {
    const entry = getEntry(wsKey, path);
    if (!entry) return;
    setBusyState(true);
    try {
      if (entry.diskText !== null && entry.diskSha256 !== null) {
        modelPool.syncFromDisk(wsKey, path, entry.diskText, entry.diskSha256);
      } else {
        const res = await nodeApi(nodeId).files.readFile({ workspace, path });
        modelPool.syncFromDisk(wsKey, path, res.text, res.sha256);
      }
      setViewingDiskDiff(false);
    } catch (err) {
      toast(tr("Reload failed"), ConnectError.from(err).rawMessage, { tone: "error" });
    } finally {
      setBusyState(false);
    }
  };

  const forceOverwrite = async () => {
    setBusyState(true);
    try {
      await handleSave(true);
      setViewingDiskDiff(false);
    } finally {
      setBusyState(false);
    }
  };

  // Keep action refs current so Monaco commands installed once per widget call fresh closures.
  const actionsRef = useRef({
    quoteSelection,
    handleSave,
    acceptSingleHunk,
    rejectSingleHunk,
    acceptAllHunks,
    rejectAllHunks,
    openRejectMenu,
  });
  actionsRef.current = { quoteSelection, handleSave, acceptSingleHunk, rejectSingleHunk, acceptAllHunks, rejectAllHunks, openRejectMenu };

  const isReady = load.status === "ready" && load.key === tabKey;
  const isLarge = isReady && load.large;
  const currentEntry = isReady ? getEntry(wsKey, path) : undefined;
  const mode = resolveEditorMode({
    viewingDiskDiff,
    hasDiskText: currentEntry !== undefined && currentEntry.diskText !== null,
    reviewing,
    hasBaseModel: currentEntry?.baseModel != null,
    baseExists: currentEntry?.baseExists ?? false,
  });
  const isReviewMode = mode === "review" || mode === "review-new";

  // Mount and tear down the Monaco editor / diff editor when file or mode changes.
  useEffect(() => {
    if (!isReady || !hostRef.current) return;
    const entry = getEntry(wsKey, path);
    if (!entry) return;

    const common: monaco.editor.IStandaloneEditorConstructionOptions = {
      fontFamily: resolvedMonoFont(codeFontFamily),
      fontSize: codeFontSize,
      wordWrap: isLarge ? "off" : codeWrap ? "on" : "off",
      // Defaults for a file whose indentation Monaco cannot detect, as in VS Code.
      tabSize: editorTabSize,
      insertSpaces: editorInsertSpaces,
      minimap: { enabled: editorMinimap },
      stickyScroll: { enabled: editorStickyScroll, defaultModel: "outlineModel" },
      bracketPairColorization: { enabled: true },
      guides: { bracketPairs: "active", indentation: true },
      smoothScrolling: true,
      automaticLayout: true,
      scrollBeyondLastLine: false,
      maxTokenizationLineLength: MAX_LINE_LENGTH,
      lineNumbersMinChars: 4,
      renderLineHighlight: "line",
      padding: { top: 8, bottom: isReviewMode ? 56 : 16 },
      ...(path.toLowerCase().endsWith(".star") ? { unicodeHighlight: { ambiguousCharacters: false } } : {}),
    };

    const disposables: { dispose(): void }[] = [];
    let activeEditor: monaco.editor.IStandaloneCodeEditor;
    let rafId = 0;
    let shownWidgets: monaco.editor.IContentWidget[] = [];

    if (mode === "normal" || mode === "review-new") {
      const ed = monaco.editor.create(hostRef.current, { ...common, model: entry.model });
      codeEditorRef.current = ed;
      diffEditorRef.current = null;
      activeEditor = ed;

      if (mode === "review-new") {
        const decorations = ed.createDecorationsCollection();
        const wholeHunk = {
          originalStartLineNumber: 1,
          originalEndLineNumber: 0,
          modifiedStartLineNumber: 1,
          modifiedEndLineNumber: entry.model.getLineCount(),
        };
        const widget = buildHunkWidget(
          ed,
          wholeHunk,
          () => void actionsRef.current.rejectAllHunks(),
          () => void actionsRef.current.acceptAllHunks(),
          onRejectWithReasonRef.current ? (h, rect) => actionsRef.current.openRejectMenu(h, rect) : undefined,
        );
        const syncNewFile = () => {
          const lineCount = entry.model.getLineCount();
          wholeHunk.modifiedEndLineNumber = lineCount;
          decorations.set([
            {
              range: new monaco.Range(1, 1, lineCount, 1),
              options: {
                isWholeLine: true,
                className: "ide-new-file-line",
                marginClassName: "ide-new-file-gutter",
                overviewRuler: {
                  color: { id: "diffEditorOverview.insertedForeground" },
                  position: monaco.editor.OverviewRulerLane.Full,
                },
              },
            },
          ]);
          hunksRef.current = [wholeHunk];
          setHunkCount(1);
          setActiveHunk(0);
          activeHunkRef.current = 0;
          ed.layoutContentWidget(widget);
        };
        ed.addContentWidget(widget);
        syncNewFile();
        disposables.push(
          ed.onDidChangeModelContent(syncNewFile),
          ed.onDidScrollChange(() => setRejectMenu(null)),
          {
            dispose: () => {
              decorations.clear();
              ed.removeContentWidget(widget);
            },
          },
        );
      }
    } else {
      const diff = monaco.editor.createDiffEditor(hostRef.current, {
        ...common,
        renderSideBySide: false,
        useInlineViewWhenSpaceIsLimited: false,
        originalEditable: false,
        renderOverviewRuler: true,
        hideUnchangedRegions: { enabled: mode === "review" },
      });
      diffEditorRef.current = diff;
      codeEditorRef.current = null;

      let originalModel: monaco.editor.ITextModel;
      if (mode === "disk-diff") {
        originalModel = monaco.editor.createModel(entry.diskText ?? "", entry.model.getLanguageId());
        diskModelRef.current = originalModel;
      } else {
        originalModel = entry.baseModel!;
      }

      diff.setModel({ original: originalModel, modified: entry.model });
      activeEditor = diff.getModifiedEditor();

      if (mode === "review") {
        let folded = true;
        let revealedInitial = false;

        const clearWidgets = () => {
          for (const w of shownWidgets) activeEditor.removeContentWidget(w);
          shownWidgets = [];
        };

        const syncVisibleWidgets = () => {
          rafId = 0;
          clearWidgets();
          const model = activeEditor.getModel();
          if (!model) return;
          const ranges = activeEditor.getVisibleRanges();
          const lineCount = model.getLineCount();
          const visible = hunksRef.current.filter((c) => {
            const start = hunkStartLine(c, lineCount);
            const end = hunkAnchorLine(c, lineCount);
            return ranges.some((r) => end >= r.startLineNumber && start <= r.endLineNumber);
          });
          shownWidgets = visible.map((c) =>
            buildHunkWidget(
              activeEditor,
              c,
              (h) => void actionsRef.current.rejectSingleHunk(h),
              (h) => void actionsRef.current.acceptSingleHunk(h),
              onRejectWithReasonRef.current ? (h, rect) => actionsRef.current.openRejectMenu(h, rect) : undefined,
            ),
          );
          for (const w of shownWidgets) activeEditor.addContentWidget(w);
        };

        const scheduleWidgets = () => {
          if (rafId !== 0) return;
          rafId = requestAnimationFrame(syncVisibleWidgets);
        };

        disposables.push(
          diff.onDidUpdateDiff(() => {
            const changes = diff.getLineChanges() ?? [];
            hunksRef.current = changes;
            setHunkCount(changes.length);
            const nextFold = changes.length <= FOLD_HUNK_LIMIT;
            if (nextFold !== folded) {
              folded = nextFold;
              diff.updateOptions({ hideUnchangedRegions: { enabled: nextFold } });
            }
            if (changes.length > 0 && activeHunkRef.current >= changes.length) {
              activeHunkRef.current = changes.length - 1;
              setActiveHunk(activeHunkRef.current);
            }
            if ((pendingRevealHunkRef.current || (!revealedInitial && !entry.viewState)) && line === undefined && changes.length > 0) {
              revealedInitial = true;
              pendingRevealHunkRef.current = false;
              const firstLine = hunkStartLine(changes[0]!, entry.model.getLineCount());
              activeEditor.revealLineInCenter(firstLine);
            }
            scheduleWidgets();
          }),
          activeEditor.onDidScrollChange(() => {
            setRejectMenu(null);
            scheduleWidgets();
          }),
          {
            dispose: () => {
              if (rafId !== 0) cancelAnimationFrame(rafId);
              clearWidgets();
            },
          },
        );
      }
    }

    if (entry.viewState) {
      activeEditor.restoreViewState(entry.viewState as monaco.editor.ICodeEditorViewState);
    }
    const at = activeEditor.getPosition()!;
    entry.cursorLine = at.lineNumber;
    onCursorRef.current?.(at.lineNumber, at.column);

    activeEditor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS, () => {
      void actionsRef.current.handleSave();
    });
    activeEditor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyL, () => {
      actionsRef.current.quoteSelection();
    });
    if (mode === "review-new") {
      activeEditor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyY, () => {
        void actionsRef.current.acceptAllHunks();
      });
      activeEditor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyN, () => {
        void actionsRef.current.rejectAllHunks();
      });
      activeEditor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.Enter, () => {
        void actionsRef.current.acceptAllHunks();
      });
    } else if (mode === "review") {
      const currentHunk = (): HunkChange | undefined => {
        const changes = hunksRef.current;
        if (changes.length === 0) return undefined;
        const pos = activeEditor.getPosition();
        const atCursor = pos ? findHunkIndexAtLine(changes, pos.lineNumber) : -1;
        return changes[atCursor >= 0 ? atCursor : Math.min(activeHunkRef.current, changes.length - 1)];
      };
      activeEditor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyY, () => {
        const h = currentHunk();
        if (h) void actionsRef.current.acceptSingleHunk(h);
      });
      activeEditor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyN, () => {
        const h = currentHunk();
        if (h) void actionsRef.current.rejectSingleHunk(h);
      });
      activeEditor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.Enter, () => {
        void actionsRef.current.acceptAllHunks();
      });
    }

    disposables.push(
      bindActiveEditor(wsKey, path, activeEditor, entry),
      activeEditor.onDidChangeModelContent((e) => {
        if (!e.isFlush && !busyRef.current) {
          panes.pinFile(wsKey, path);
          onUserEditRef.current?.();
        }
      }),
      activeEditor.onDidChangeCursorSelection((e) => {
        entry.cursorLine = e.selection.positionLineNumber;
        setHasSelection(!e.selection.isEmpty());
        onCursorRef.current?.(e.selection.positionLineNumber, e.selection.positionColumn);
        if (mode === "review" && hunksRef.current.length > 0) {
          const idx = findHunkIndexAtLine(hunksRef.current, e.selection.positionLineNumber);
          if (idx >= 0 && idx !== activeHunkRef.current) {
            activeHunkRef.current = idx;
            setActiveHunk(idx);
          }
        }
      }),
    );

    return () => {
      entry.viewState = activeEditor.saveViewState();
      for (const d of disposables) d.dispose();
      if (diffEditorRef.current) {
        diffEditorRef.current.setModel(null);
        diffEditorRef.current.dispose();
        diffEditorRef.current = null;
      }
      if (codeEditorRef.current) {
        codeEditorRef.current.setModel(null);
        codeEditorRef.current.dispose();
        codeEditorRef.current = null;
      }
      if (diskModelRef.current) {
        diskModelRef.current.dispose();
        diskModelRef.current = null;
      }
      hunksRef.current = [];
    };
  }, [isReady, tabKey, wsKey, path, mode, isLarge]);

  // Update live editor options without recreating the editor.
  useEffect(() => {
    const editor = diffEditorRef.current ?? codeEditorRef.current;
    if (!editor) return;
    editor.updateOptions({
      fontFamily: resolvedMonoFont(codeFontFamily),
      fontSize: codeFontSize,
      wordWrap: isLarge ? "off" : codeWrap ? "on" : "off",
      minimap: { enabled: editorMinimap },
      stickyScroll: { enabled: editorStickyScroll, defaultModel: "outlineModel" },
    });
  }, [codeFontSize, codeFontFamily, codeWrap, editorMinimap, editorStickyScroll, isLarge, isReady, mode]);

  // Reveal the first hunk when following or jumping to a file without a specific line.
  useEffect(() => {
    const next = revealHunkNonce ?? 0;
    if (next <= lastRevealNonceRef.current) return;
    lastRevealNonceRef.current = next;
    pendingRevealHunkRef.current = true;
    const changes = hunksRef.current;
    const editor = diffEditorRef.current?.getModifiedEditor();
    const model = editor?.getModel();
    if (isReady && mode === "review" && line === undefined && editor && model && changes.length > 0) {
      pendingRevealHunkRef.current = false;
      editor.revealLineInCenter(hunkStartLine(changes[0]!, model.getLineCount()));
    }
  }, [isReady, mode, line, revealHunkNonce]);

  // Reveal requested line whenever line or lineNonce changes.
  useEffect(() => {
    if (!isReady || line === undefined) return;
    const editor = activeCodeEditor();
    const model = editor?.getModel();
    if (!editor || !model) return;
    const clamped = Math.max(1, Math.min(line, model.getLineCount()));
    editor.setPosition({ lineNumber: clamped, column: 1 });
    editor.revealLineInCenter(clamped);
  }, [isReady, mode, line, lineNonce]);

  if (load.key !== tabKey || load.status === "loading") {
    return (
      <div className="flex flex-col gap-2.5 p-4">
        <Skeleton className="h-4 w-3/5" />
        <Skeleton className="h-4 w-4/5" />
        <Skeleton className="h-4 w-2/5" />
      </div>
    );
  }

  if (load.status === "fallback") {
    return <>{fallback}</>;
  }

  if (load.status === "error") {
    return (
      <PaneEmpty icon={FileQuestionIcon}>
        {load.error.code === Code.NotFound ? tr("The file doesn't exist or was deleted.") : load.error.rawMessage}
      </PaneEmpty>
    );
  }

  return (
    <div data-editor="" className="relative flex h-full min-h-0 flex-col bg-background">
      {saveError && (
        <div role="alert" className="flex shrink-0 items-center gap-2 border-destructive/40 border-b bg-destructive/10 px-3 py-1.5 text-destructive text-xs">
          <AlertCircleIcon className="size-3.5 shrink-0" />
          <span className="min-w-0 flex-1 truncate">{trx("Couldn't save settings.json: {0}", saveError)}</span>
        </div>
      )}
      {conflict && (
        <ConflictBanner
          conflict={conflict}
          viewingDiskDiff={viewingDiskDiff}
          busy={busy}
          onToggleDiff={() => void toggleConflictDiff()}
          onReload={() => void reloadFromDisk()}
          onForceSave={() => void forceOverwrite()}
        />
      )}
      <div className="relative min-h-0 flex-1">
        <div ref={hostRef} className="size-full" />
        {hasSelection && (
          <button
            type="button"
            onMouseDown={(e) => e.preventDefault()}
            onClick={quoteSelection}
            className="absolute top-2 right-5 z-20 inline-flex h-6 cursor-pointer items-center gap-1 rounded-md border border-border-line bg-popover/92 px-2 text-xs font-medium text-foreground shadow-panel-sm backdrop-blur-md transition-colors hover:bg-accent"
          >
            <MessageSquareQuoteIcon className="size-3.5 text-subtle" />{tr("Add to chat")}<span className="text-[10px] text-muted-foreground">{MOD_L}</span>
          </button>
        )}
        {rejectMenu && (
          <div
            role="menu"
            aria-label={tr("Reject options")}
            onPointerDown={(e) => e.stopPropagation()}
            onMouseDown={(e) => e.preventDefault()}
            style={{ top: rejectMenu.top, left: rejectMenu.left }}
            className="absolute z-30 min-w-36 rounded-lg border border-border-line bg-popover p-1 text-xs shadow-panel"
          >
            <button
              type="button"
              role="menuitem"
              disabled={busy}
              onClick={() => {
                const target = rejectMenu.change;
                setRejectMenu(null);
                void rejectSingleHunk(target, true);
              }}
              className="flex w-full cursor-pointer items-center gap-1.5 rounded-md px-2 py-1.5 text-left font-medium text-foreground transition-colors hover:bg-accent disabled:pointer-events-none disabled:opacity-50"
            >
              <MessageSquareQuoteIcon className="size-3.5 text-diff-deletion-foreground" />{tr("Reject with a reason")}</button>
          </div>
        )}
        {isReviewMode && (
          <ReviewBar
            activeIndex={activeHunk}
            hunkCount={hunkCount}
            busy={busy}
            onPrev={() => jumpToHunk(activeHunkRef.current - 1)}
            onNext={() => jumpToHunk(activeHunkRef.current + 1)}
            onRejectAll={() => void rejectAllHunks()}
            onAcceptAll={() => void acceptAllHunks()}
            hasNextFile={hasNextReviewFile}
            onNextFile={onNextReviewFile}
          />
        )}
      </div>
    </div>
  );
}
