// Adapted from t3code (MIT License, see web/LICENSE-t3code): apps/web/src/components/chat/ComposerSurface.tsx.

import { BookmarkIcon, ClockIcon, MessageSquareIcon, PaperclipIcon, SparklesIcon, Trash2Icon, UsersIcon, XIcon, ZapIcon } from "lucide-react";
import { useEffect, useLayoutEffect, useMemo, useOptimistic, useRef, useState, useTransition, type DragEvent, type ReactNode } from "react";

import type { Agent } from "@tether/proto/node/v1/agent";
import type { Item } from "@tether/proto/node/v1/item";
import { SendMode, SessionState, type Session, type UpdateSessionRequest } from "@tether/proto/node/v1/session";

import { AgentIcon } from "~/components/AgentIcon";
import { Button } from "~/components/ui/button";
import { Hint } from "~/components/ui/hint";
import { Popover, PopoverPopup, PopoverTrigger } from "~/components/ui/popover";
import { Spinner } from "~/components/ui/spinner";
import { optionChanges } from "~/lib/agentOptions";
import { formatAnnotationsForPrompt, type TextAnnotation } from "~/lib/annotations";
import { formatWebAnnotationsForPrompt } from "~/lib/webAnnotations";
import { BackToBottom } from "~/components/session/timeline/BackToBottom";
import { extractDelegationTokens, removeDelegationToken } from "~/lib/delegationTokens";
import { isDiscussionSession } from "~/lib/discussion";
import { fileIcon } from "~/lib/fileIcon";
import { formatBytes } from "~/lib/format";
import { useCommand } from "~/lib/keybindings";
import { markInterrupted } from "~/lib/notifications";
import { isMac } from "~/lib/platform";
import { useSetting, type DeviceSettings } from "~/lib/settings";
import { mergeSkillCommands, useWorkspaceSkills } from "~/lib/skills";
import { clearStashedPrompts, removeStashedPrompt, stashPrompt, usePromptStash } from "~/lib/stash";
import type { SubagentRef } from "~/lib/subagents";
import { attachmentUrl, isImageMime, transferFiles, uploadAttachment, type UploadedAttachment } from "~/lib/uploads";
import { cn, isComposing } from "~/lib/utils";
import { nodeApi } from "~/rpc/client";
import { panes, wsKey } from "~/state/panes";
import { focusKnowledge } from "~/state/knowledge";
import { unsentText, updateDraft, useDraft, type DraftAttachment, type PromptDraft } from "~/state/drafts";
import { paneFocused, usePaneFocused } from "~/state/split";
import { timelineKey, useAppStore, useCommands, useNode } from "~/state/store";
import { putSession } from "~/state/sync";
import { useOverlay } from "~/state/overlay";
import { attempt, toast } from "~/state/toast";
import { useScopeWebAnnotations, webAnnotationsStore } from "~/state/webAnnotations";

import { AnnotationDock } from "./AnnotationDock";
import { WebAnnotationDock } from "./WebAnnotationDock";
import { ChangesDock } from "./ChangesDock";
import { useCommandMenu, type MenuSource } from "./CommandMenu";
import { ContextRing } from "./ContextRing";
import { ModelPicker, type ModelChoice } from "./ModelPicker";
import { ModeMenu } from "./ModeMenu";
import { usePendingPrompts, usePromptSlots, type AnswerFn, type MarkdownHandlers } from "./PendingPromptPanel";
import { PinnedKnowledgeBar } from "./PinnedKnowledgeBar";
import { PlanToggle } from "./PlanToggle";
import type { QueuedMessage } from "./queue";
import { SendButton } from "./SendButton";
import { SubagentsDock } from "./SubagentsDock";
import { TelemetryBar } from "./TelemetryBar";
import { TodosDock } from "./TodosDock";
import { UsageLimitBar } from "./UsageLimitBar";
import { tr, trx } from "~/lib/i18n";

export type { DraftAttachment };

let draftSeq = 0;

/** How long a first Esc away from the input waits for the second that stops the turn. */
export const ESC_ARM_MS = 1500;

/** Browsers that size a textarea to its text from CSS; the others are sized from its scrollHeight. */
const FIELD_SIZING = typeof CSS !== "undefined" && CSS.supports("field-sizing", "content");

/** Whether a key sends: Enter, or with "mod-enter" only ⌘/Ctrl+Enter; Shift+Enter always breaks the line. */
export function isSendKey(e: Pick<KeyboardEvent, "key" | "shiftKey" | "metaKey" | "ctrlKey">, shortcut: DeviceSettings["sendShortcut"]): boolean {
  return e.key === "Enter" && !e.shiftKey && (shortcut === "enter" || (isMac ? e.metaKey : e.ctrlKey));
}

/**
 * The message box under a conversation. The send shortcut follows the
 * device settings; Esc stops a running turn. The text is the caller's when
 * it passes text and onTextChange; onSubmit, when passed, is what the send
 * shortcut and the send button do instead of sending. With queued, sending
 * while the agent works is allowed: onSend then queues the text.
 */
export function Composer({
  placeholder,
  running,
  disabled,
  onSend,
  onSteer,
  onStop,
  footer,
  above,
  below,
  hasExtraContent = false,
  attached,
  onHeightChange,
  text: heldText,
  onTextChange,
  attachments: heldAttachments,
  onAttachmentsChange,
  uploadNodeId,
  primary,
  onSubmit,
  menu,
  queued,
  paneId,
}: {
  placeholder: string;
  running: boolean;
  disabled?: boolean;
  onSend: (text: string, attachments: UploadedAttachment[]) => Promise<boolean>;
  onSteer?: (text: string, attachments: UploadedAttachment[]) => Promise<boolean>;
  onStop?: () => void;
  footer: ReactNode;
  above?: ReactNode;
  below?: ReactNode;
  hasExtraContent?: boolean;
  attached?: ReactNode; // a panel over the input, such as a pending question
  onHeightChange?: (px: number) => void;
  text?: string;
  onTextChange?: (next: string | ((prev: string) => string)) => void;
  attachments?: DraftAttachment[];
  onAttachmentsChange?: (next: DraftAttachment[] | ((prev: DraftAttachment[]) => DraftAttachment[])) => void;
  /** Node to upload pasted, dropped or picked files to. */
  uploadNodeId?: string;
  primary?: ReactNode; // replaces the send button
  onSubmit?: (() => void) | undefined;
  menu?: MenuSource; // the / and @ menus draw from it
  queued?: { items: QueuedMessage[]; onEdit(i: number): Promise<void>; onRemove(i: number): void; onSteer?(i: number): void };
  /** The split pane it belongs to: shortcuts, and Esc outside any field, act on the focused pane only. */
  paneId?: string;
}) {
  const [ownText, setOwnText] = useState("");
  const text = heldText ?? ownText;
  const setText = onTextChange ?? setOwnText;
  const [ownAttachments, setOwnAttachments] = useState<DraftAttachment[]>([]);
  const attachments = heldAttachments ?? ownAttachments;
  const setAttachments = onAttachmentsChange ?? setOwnAttachments;
  const [dragging, setDragging] = useState<false | "files" | "ref">(false);
  const dragDepth = useRef(0);
  const [caret, setCaret] = useState(text.length);
  const [sending, setSending] = useState(false);
  // Set at once, unlike sending: a second Enter before React renders again must not send twice.
  const inFlight = useRef(false);
  const latestAttachments = useRef(attachments);
  latestAttachments.current = attachments;
  const focusedPane = usePaneFocused(paneId);
  const [stashOpen, setStashOpen] = useState(false);
  const stashes = usePromptStash();
  const sendShortcut = useSetting("sendShortcut");
  const rootRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLTextAreaElement>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  const movedCaret = useRef<number | null>(null);

  const uploading = attachments.some((a) => !a.uploaded);
  const readyAttachments = attachments.flatMap((a) => (a.uploaded ? [a.uploaded] : []));
  const delegationTokens = extractDelegationTokens(text);
  const hasContent = text.trim() !== "" || readyAttachments.length > 0 || hasExtraContent;
  const canAttach = !!uploadNodeId && !disabled && !onSubmit;
  const canSend = hasContent && !uploading && (!running || queued !== undefined) && !sending && !disabled;
  const canSteer = running && hasContent && !uploading && !sending && !disabled && !onSubmit && !!onSteer;

  const stashCurrent = () => {
    const trimmed = text.trim();
    if (!trimmed) {
      setStashOpen((o) => !o);
      return;
    }
    if (stashPrompt(trimmed)) {
      setText("");
      toast(tr("Draft stashed"), tr("Get it back any time from the bookmark icon at the bottom left of the input"), { tone: "success", duration: 2200 });
    }
  };
  useCommand("composer.stash", stashCurrent, !disabled && !onSubmit && focusedPane);

  const commandMenu = useCommandMenu(menu, text, caret, (next) => {
    setText(next.text);
    setCaret(next.caret);
    movedCaret.current = next.caret;
  });

  // A completion puts the caret after what it inserted, once the new text is in the textarea.
  useLayoutEffect(() => {
    if (movedCaret.current === null) return;
    inputRef.current!.setSelectionRange(movedCaret.current, movedCaret.current);
    movedCaret.current = null;
  });

  useLayoutEffect(() => {
    const el = rootRef.current!;
    if (!onHeightChange) return;
    onHeightChange(el.offsetHeight);
    const observer = new ResizeObserver(() => onHeightChange(el.offsetHeight));
    observer.observe(el);
    return () => observer.disconnect();
  }, [onHeightChange]);

  useLayoutEffect(() => {
    if (onHeightChange) onHeightChange(rootRef.current!.offsetHeight);
  }, [attached, onHeightChange]);

  // Esc stops a running turn once nothing over the page takes it: at once from the input, else only
  // on a second press within ESC_ARM_MS, with a hint between, so an Esc meant for something gone never ends a long turn.
  const [stopArmed, setStopArmed] = useState(false);
  useEffect(() => {
    if (!stopArmed) return;
    const t = setTimeout(() => setStopArmed(false), ESC_ARM_MS);
    return () => clearTimeout(t);
  }, [stopArmed]);
  useOverlay(
    "composer",
    running && !!onStop,
    () => {
      if (document.activeElement !== inputRef.current && !stopArmed) return setStopArmed(true);
      setStopArmed(false);
      onStop!();
    },
    // The composer holding focus takes it; with focus in no field, the conversation's own (not a pane's) on the focused side.
    () => {
      const focus = document.activeElement;
      if (rootRef.current!.contains(focus)) return true;
      return !focus?.closest("input, textarea, select, [contenteditable]") && !rootRef.current!.closest("[data-pane]") && paneFocused(paneId);
    },
  );

  // Revoke local preview URLs when the composer unmounts, unless a draft the caller holds keeps them.
  const ownsAttachments = heldAttachments === undefined;
  useEffect(
    () => () => {
      if (!ownsAttachments) return;
      for (const a of latestAttachments.current) if (a.previewUrl) URL.revokeObjectURL(a.previewUrl);
    },
    [ownsAttachments],
  );

  useLayoutEffect(() => {
    if (FIELD_SIZING) return;
    const el = inputRef.current!;
    el.style.height = "auto";
    el.style.height = `${el.scrollHeight}px`;
  }, [text]);

  const addFiles = (files: File[]) => {
    if (!uploadNodeId || files.length === 0) return;
    const targetNode = uploadNodeId;
    for (const file of files) {
      const key = `draft-${++draftSeq}`;
      const previewUrl = isImageMime(file.type) ? URL.createObjectURL(file) : undefined;
      setAttachments((prev) => [...prev, { key, name: file.name, mimeType: file.type, size: file.size, previewUrl }]);
      void uploadAttachment(targetNode, file)
        .then((uploaded) => {
          setAttachments((prev) =>
            prev.map((item) =>
              item.key === key
                ? { ...item, name: uploaded.name, mimeType: uploaded.mimeType, size: uploaded.size, uploaded }
                : item,
            ),
          );
        })
        .catch((err) => {
          if (previewUrl) URL.revokeObjectURL(previewUrl);
          setAttachments((prev) => prev.filter((item) => item.key !== key));
          toast(tr("Upload failed"), err instanceof Error ? err.message : String(err), { tone: "error" });
        });
    }
  };

  const removeAttachment = (key: string) => {
    setAttachments((prev) => {
      const target = prev.find((item) => item.key === key);
      if (target?.previewUrl) URL.revokeObjectURL(target.previewUrl);
      return prev.filter((item) => item.key !== key);
    });
  };

  /**
   * Hands the text and the uploaded attachments to deliver, once at a time.
   * What it took leaves the composer when delivered; what was typed or
   * attached meanwhile stays.
   */
  const deliver = async (to: (text: string, attachments: UploadedAttachment[]) => Promise<boolean>) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setSending(true);
    const sentText = text;
    const sent = attachments.filter((a) => a.uploaded);
    const ok = await to(text.trim(), readyAttachments).finally(() => {
      inFlight.current = false;
      setSending(false);
    });
    if (!ok) return;
    const keys = new Set(sent.map((a) => a.key));
    for (const a of sent) if (a.previewUrl) URL.revokeObjectURL(a.previewUrl);
    setText((now) => unsentText(now, sentText));
    setAttachments((prev) => prev.filter((a) => !keys.has(a.key)));
    inputRef.current?.focus();
  };
  const submit = () => (onSubmit ? onSubmit() : void send());
  const send = async () => {
    if (canSend) await deliver(onSend);
  };
  const steerNow = async () => {
    if (canSteer && onSteer) await deliver(onSteer);
  };

  const dragKind = (e: DragEvent): false | "files" | "ref" => {
    const types = Array.from(e.dataTransfer.types);
    if (types.includes("application/x-tether-session") || types.includes("application/x-tether-file")) return "ref";
    if (canAttach && types.includes("Files")) return "files";
    return false;
  };

  const insertAtCaret = (snippet: string) => {
    const pos = Math.min(caret, text.length);
    const prefix = text.slice(0, pos);
    const suffix = text.slice(pos);
    const sep = prefix && !/\s$/.test(prefix) ? " " : "";
    const nextText = `${prefix}${sep}${snippet}${suffix && !/^\s/.test(suffix) ? " " : ""}${suffix}`;
    const nextPos = pos + sep.length + snippet.length;
    setText(nextText);
    setCaret(nextPos);
    movedCaret.current = nextPos;
    inputRef.current?.focus();
  };

  return (
    <div ref={rootRef} data-composer className={cn("relative", disabled && "opacity-60")}>
      {stopArmed && (
        <div
          role="status"
          className="pointer-events-none absolute bottom-full left-1/2 z-10 mb-2 -translate-x-1/2 whitespace-nowrap rounded-full border border-border bg-popover/95 px-3 py-1 text-popover-foreground text-xs shadow-panel-sm backdrop-blur-md"
        >{tr("Press Esc again to stop the current reply")}</div>
      )}
      {commandMenu.popup}
      {above}
      {queued && queued.items.length > 0 && (
        <QueuedList
          {...queued}
          onEdit={async (i) => {
            await queued.onEdit(i);
            inputRef.current?.focus();
          }}
        />
      )}
      {/* A card over the input continues into it: one surface, the input's top edge the line between. */}
      {attached && <div className="rounded-t-composer border border-input border-b-0 bg-card pb-2">{attached}</div>}
      <div
        onDragEnter={(e) => {
          const kind = dragKind(e);
          if (!kind || disabled) return;
          e.preventDefault();
          e.stopPropagation();
          dragDepth.current++;
          setDragging(kind);
        }}
        onDragOver={(e) => {
          const kind = dragKind(e);
          if (!kind || disabled) return;
          e.preventDefault();
          e.stopPropagation();
          e.dataTransfer.dropEffect = "copy";
        }}
        onDragLeave={(e) => {
          const kind = dragKind(e);
          if (!kind) return;
          dragDepth.current = Math.max(0, dragDepth.current - 1);
          if (dragDepth.current === 0) setDragging(false);
        }}
        onDrop={(e) => {
          const kind = dragKind(e);
          if (!kind || disabled) return;
          e.preventDefault();
          e.stopPropagation();
          dragDepth.current = 0;
          setDragging(false);
          if (kind === "ref") {
            const rawSession = e.dataTransfer.getData("application/x-tether-session");
            if (rawSession) {
              try {
                const parsed = JSON.parse(rawSession) as { nodeId: string; sessionName: string; title: string };
                const cleanTitle = (parsed.title || parsed.sessionName).replace(/[\[\]()]/g, "");
                insertAtCaret(`[@${cleanTitle}](tether-session://${parsed.nodeId}/${parsed.sessionName}) `);
                return;
              } catch {
                // ignore malformed drag payload
              }
            }
            const filePath = e.dataTransfer.getData("application/x-tether-file");
            if (filePath) {
              insertAtCaret(`@${filePath} `);
              return;
            }
          }
          if (canAttach) addFiles(transferFiles(e.dataTransfer));
        }}
        className={cn(
          "relative rounded-composer bg-card shadow-composer transition-shadow focus-within:shadow-composer-focus",
          attached && "rounded-t-none",
          dragging && "ring-2 ring-primary/60",
        )}
      >
        {dragging && (
          <div className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center rounded-composer bg-background/85 text-foreground text-sm font-medium backdrop-blur-[1px]">
            {dragging === "ref" ? tr("Release to reference in the input") : tr("Release to add images or files")}
          </div>
        )}
        {attachments.length > 0 && (
          <div className="flex max-h-36 flex-wrap gap-2 overflow-y-auto px-4 pt-3">
            {attachments.map((a) => (
              <AttachmentChip key={a.key} item={a} nodeId={uploadNodeId} onRemove={() => removeAttachment(a.key)} />
            ))}
          </div>
        )}
        {delegationTokens.length > 0 && (
          <div className="flex flex-wrap gap-1.5 px-4 pt-2.5">
            {delegationTokens.map((tok, i) => (
              <span
                key={`${tok.kind}:${tok.start}:${i}`}
                className="inline-flex h-6 max-w-64 items-center gap-1 rounded-md border border-border bg-accent/55 ps-2 pe-1 text-foreground text-xs"
              >
                {tok.kind === "delegate" ? (
                  <AgentIcon agent={tok.agentId} className="size-3.5 shrink-0" />
                ) : (
                  <MessageSquareIcon className="size-3 shrink-0 text-muted-foreground" />
                )}
                <span className="min-w-0 truncate">
                  {tok.kind === "delegate" ? `#${tok.label}` : `@${tok.label}`}
                </span>
                <button
                  type="button"
                  aria-label={tr("Remove {0}", tok.label)}
                  onClick={() => setText(removeDelegationToken(text, tok))}
                  className="flex size-4 shrink-0 cursor-pointer items-center justify-center rounded text-muted-foreground hover:bg-accent hover:text-foreground"
                >
                  <XIcon className="size-2.5" />
                </button>
              </span>
            ))}
          </div>
        )}
        <div className="px-4 pt-3.5 pb-2">
          <textarea
            ref={inputRef}
            value={text}
            onChange={(e) => {
              setText(e.target.value);
              setCaret(e.target.selectionStart);
            }}
            onSelect={(e) => setCaret(e.currentTarget.selectionStart)}
            onPaste={(e) => {
              if (!canAttach) return;
              const files = transferFiles(e.clipboardData);
              if (files.length === 0) return;
              if (!e.clipboardData.getData("text/plain")) e.preventDefault();
              addFiles(files);
            }}
            onKeyDown={(e) => {
              if (isComposing(e.nativeEvent) || commandMenu.onKeyDown(e)) return;
              if (e.key === "Enter" && e.altKey && !e.shiftKey && canSteer) {
                e.preventDefault();
                void steerNow();
                return;
              }
              if (!isSendKey(e, sendShortcut)) return;
              e.preventDefault();
              submit();
            }}
            placeholder={placeholder}
            disabled={disabled}
            rows={1}
            className="field-sizing-content max-h-52 min-h-[calc(2lh)] w-full resize-none bg-transparent text-[15px] leading-[21px] outline-none placeholder:text-placeholder pointer-coarse:text-[16px]"
            data-composer-input
          />
        </div>
        {/* The footer's controls name themselves by icon alone as it narrows, the least needed first. */}
        <div className="@container/composer-footer flex items-center gap-1 px-2 pb-2">
          {canAttach && (
            <>
              <input
                ref={fileInputRef}
                type="file"
                multiple
                className="hidden"
                onChange={(e) => {
                  const list = Array.from(e.target.files ?? []);
                  e.target.value = "";
                  addFiles(list);
                }}
              />
              <Hint label={tr("Add images or files")}>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-xs"
                  aria-label={tr("Add images or files")}
                  className="text-muted-foreground hover:text-foreground"
                  onClick={() => fileInputRef.current?.click()}
                >
                  <PaperclipIcon className="size-4" />
                </Button>
              </Hint>
            </>
          )}
          {!disabled && !onSubmit && (
            <Popover open={stashOpen} onOpenChange={setStashOpen}>
              <Hint label={text.trim() ? tr("Draft stash (⌘⇧S stashes the current one)") : tr("Draft stash ({0})", stashes.length)}>
                <PopoverTrigger
                  render={
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-xs"
                      aria-label={tr("Draft stash")}
                      className="relative text-muted-foreground hover:text-foreground"
                    />
                  }
                >
                  <BookmarkIcon className="size-3.5" />
                  {stashes.length > 0 && (
                    <span className="absolute top-0.5 right-0.5 size-1.5 rounded-full bg-clay" aria-hidden />
                  )}
                </PopoverTrigger>
              </Hint>
              <PopoverPopup side="top" align="start" className="w-72 max-w-[calc(100vw-1rem)] p-0">
                <div className="flex flex-wrap items-center justify-between gap-1 border-divider border-b px-3 py-2">
                  <span className="font-medium text-xs">{tr("Draft stash")}</span>
                  <div className="flex items-center gap-1">
                    {text.trim() && (
                      <Button
                        type="button"
                        variant="outline"
                        size="xs"
                        onClick={() => {
                          stashCurrent();
                          setStashOpen(false);
                        }}
                      >{tr("Stash current")}</Button>
                    )}
                    {stashes.length > 0 && (
                      <Button type="button" variant="ghost" size="xs" onClick={() => clearStashedPrompts()}>{tr("Clear")}</Button>
                    )}
                  </div>
                </div>
                {stashes.length === 0 ? (
                  <p className="px-3 py-4 text-center text-muted-foreground text-xs">{trx("No stashed drafts. Press {0} to stash at any time.", isMac ? "⌘⇧S" : "Ctrl+Shift+S")}</p>
                ) : (
                  <ul className="max-h-56 divide-y divide-divider overflow-y-auto">
                    {stashes.map((item) => (
                      <li key={item.id} className="group flex items-start gap-2 px-3 py-2 hover:bg-accent/50">
                        <button
                          type="button"
                          onClick={() => {
                            setText(text.trim() ? `${text}\n${item.text}` : item.text);
                            removeStashedPrompt(item.id);
                            setStashOpen(false);
                            inputRef.current?.focus();
                          }}
                          className="min-w-0 flex-1 cursor-pointer text-left text-xs leading-relaxed line-clamp-2 text-foreground"
                        >
                          {item.text}
                        </button>
                        <button
                          type="button"
                          aria-label={tr("Delete stashed draft")}
                          onClick={() => removeStashedPrompt(item.id)}
                          className="mt-0.5 flex size-5 shrink-0 cursor-pointer items-center justify-center rounded text-muted-foreground opacity-70 hover:bg-accent hover:text-foreground hover:opacity-100"
                        >
                          <Trash2Icon className="size-3" />
                        </button>
                      </li>
                    ))}
                  </ul>
                )}
              </PopoverPopup>
            </Popover>
          )}
          <div className="flex min-w-0 flex-1 items-center gap-0.5">{footer}</div>
          {canSteer && (
            <Hint label={tr("Interject in the current turn now (Alt+Enter)")}>
              <Button
                type="button"
                variant="outline"
                size="xs"
                aria-label={tr("Interject now")}
                className="shrink-0 gap-1 border-clay/40 text-clay hover:bg-clay/10 hover:text-clay"
                onClick={() => void steerNow()}
              >
                <ZapIcon className="size-3" />
                <span className="@max-[30rem]/composer-footer:hidden">{tr("Interject")}</span>
              </Button>
            </Hint>
          )}
          {primary ?? (
            <SendButton
              running={running && !onSubmit}
              empty={!hasContent}
              disabled={onSubmit ? !!disabled : !canSend}
              queues={queued !== undefined}
              onSend={submit}
              onStop={onStop}
            />
          )}
        </div>
      </div>
      {below}
    </div>
  );
}

function AttachmentChip({ item, nodeId, onRemove }: { item: DraftAttachment; nodeId: string | undefined; onRemove: () => void }) {
  const image = isImageMime(item.mimeType);
  const src = item.previewUrl ?? (item.uploaded && nodeId ? attachmentUrl(nodeId, item.uploaded.id) : undefined);
  const Icon = fileIcon(item.name);
  if (image && src) {
    return (
      <div className="group relative size-14 shrink-0 overflow-hidden rounded-lg border border-border bg-accent/40" title={item.name}>
        <img src={src} alt={item.name} className={cn("size-full object-cover", !item.uploaded && "opacity-50")} />
        {!item.uploaded && (
          <span className="absolute inset-0 flex items-center justify-center bg-background/40">
            <Spinner className="size-4" />
          </span>
        )}
        <button
          type="button"
          aria-label={tr("Remove {0}", item.name)}
          onClick={onRemove}
          className="absolute top-0.5 right-0.5 flex size-5 cursor-pointer items-center justify-center rounded-full bg-background/85 text-foreground shadow-xs transition-opacity hover:bg-background"
        >
          <XIcon className="size-3" />
        </button>
      </div>
    );
  }
  return (
    <div className="flex h-9 max-w-56 items-center gap-1.5 rounded-lg border border-border bg-accent/40 ps-2 pe-1 text-xs" title={item.name}>
      {item.uploaded ? <Icon className="size-3.5 shrink-0 text-subtle" /> : <Spinner className="size-3.5 shrink-0" />}
      <span className="min-w-0 truncate text-foreground">{item.name}</span>
      <span className="shrink-0 text-muted-foreground tabular-nums">{formatBytes(item.size)}</span>
      <button
        type="button"
        aria-label={tr("Remove {0}", item.name)}
        onClick={onRemove}
        className="flex size-5 shrink-0 cursor-pointer items-center justify-center rounded-md text-muted-foreground hover:bg-accent hover:text-foreground"
      >
        <XIcon className="size-3" />
      </button>
    </div>
  );
}

/** Messages waiting for the turn to end, oldest first, each to steer immediately, take back into the input, or drop. */
function QueuedList({
  items,
  onEdit,
  onRemove,
  onSteer,
}: {
  items: QueuedMessage[];
  onEdit(i: number): Promise<void>;
  onRemove(i: number): void;
  onSteer?(i: number): void;
}) {
  // The message being taken back: it is out of the queue, and in the input, once the node answers.
  const [editing, setEditing] = useState<number>();
  return (
    <ul aria-label={tr("Queued messages")} className="mb-2 flex flex-col gap-1">
      {items.map((item, i) => (
        <li key={i} className="flex items-center gap-2 rounded-lg bg-accent px-3 py-1.5 text-sm">
          <ClockIcon className="size-3.5 shrink-0 text-muted-foreground" />
          <span className="shrink-0 text-muted-foreground text-xs">{tr("Queued")}</span>
          <span className="min-w-0 flex-1 truncate">
            {item.text || item.attachments?.map((a) => a.name).join(tr(","))}
            {item.text && item.attachments?.length ? tr(" (+{0} attachments)", item.attachments.length) : ""}
          </span>
          {onSteer && (
            <Hint label={tr("Interject in the current turn now")}>
              <Button variant="ghost" size="xs" className="gap-1 text-clay hover:text-clay" onClick={() => onSteer(i)}>
                <ZapIcon className="size-3" />{tr("Interject now")}</Button>
            </Hint>
          )}
          <Button
            variant="ghost"
            size="xs"
            disabled={editing !== undefined}
            onClick={() => {
              setEditing(i);
              void onEdit(i).finally(() => setEditing(undefined));
            }}
          >
            {editing === i ? <Spinner className="size-3" /> : tr("Edit")}
          </Button>
          <Button variant="ghost" size="icon-xs" aria-label={tr("Remove from queue")} onClick={() => onRemove(i)}>
            <XIcon />
          </Button>
        </li>
      ))}
    </ul>
  );
}

/** A setting shown as chosen while the node applies it, back to what the session says once it answers. */
function useOptimisticSetting<T>(current: T, commit: (next: T) => Promise<unknown>) {
  const [shown, setShown] = useOptimistic(current);
  const [busy, startTransition] = useTransition();
  const set = (next: T) =>
    startTransition(async () => {
      setShown(next);
      await commit(next);
    });
  return [shown, set, busy] as const;
}

/**
 * The composer of an open session: its model, mode, plan and context in the
 * footer, any question or plan it waits on, and the messages written while
 * it works, sent one by one as its turns end.
 */
export function SessionComposer({
  nodeId,
  session,
  agent,
  items,
  onAnswer,
  onReview,
  onHandoffAgent,
  annotations = [],
  onJumpAnnotation,
  onHoverAnnotation,
  onRemoveAnnotation,
  onClearAnnotations,
  onHeightChange,
  paneId,
  markdown,
  placeholder,
  onOpenSubagent,
  onBackToBottom,
}: {
  nodeId: string;
  session: Session;
  agent: Agent | undefined;
  items: Item[] | undefined;
  onAnswer: AnswerFn;
  onReview: (path?: string) => void;
  onHandoffAgent?: (agentId: string) => void;
  annotations?: TextAnnotation[];
  onJumpAnnotation?: (itemId: string) => void;
  onHoverAnnotation?: (itemId: string | undefined) => void;
  onRemoveAnnotation?: (id: string) => void;
  onClearAnnotations?: () => void;
  onHeightChange?: (px: number) => void;
  paneId?: string;
  /** What a prompt's markdown does with the files, commands and images it names. */
  markdown?: MarkdownHandlers;
  /** Overrides the default idle/running placeholder (e.g. subagent follow-up). */
  placeholder?: string;
  /** Opens a running subagent from the "运行中 N" chip above the composer. */
  onOpenSubagent?: (ref: SubagentRef) => void;
  /** Scrolls the conversation back to its end, while it is far from there. */
  onBackToBottom?: () => void;
}) {
  const agents = useNode(nodeId)?.agents ?? [];
  const baseCommands = useCommands(nodeId, session, agent);
  const skills = useWorkspaceSkills(nodeId, session.workspace);
  const commands = useMemo(() => mergeSkillCommands(baseCommands, skills), [baseCommands, skills]);
  const api = nodeApi(nodeId).sessions;
  const scope = timelineKey(nodeId, session.name);
  const webAnnotations = useScopeWebAnnotations(scope);
  const earlierChanges = useAppStore((s) => s.timelines[scope]?.earlierChanges);
  const serverQueue = session.queuedMessages ?? [];
  const queuedItems = useMemo<QueuedMessage[]>(
    () =>
      serverQueue.map((q) => ({
        text: q.text,
        ...(q.attachments.length > 0
          ? {
              attachments: q.attachments.map((a) => ({
                id: a.id,
                name: a.name,
                mimeType: a.mimeType,
                size: Number(a.size),
              })),
            }
          : {}),
      })),
    [serverQueue],
  );
  // The draft outlives this view: another session opened in its place leaves it for when this one shows again.
  const { text, attachments, prompt: promptDraft } = useDraft(scope);
  const setText = (next: string | ((prev: string) => string)) =>
    updateDraft(scope, (d) => ({ ...d, text: typeof next === "function" ? next(d.text) : next }));
  const setAttachments = (next: DraftAttachment[] | ((prev: DraftAttachment[]) => DraftAttachment[])) =>
    updateDraft(scope, (d) => ({ ...d, attachments: typeof next === "function" ? next(d.attachments) : next }));
  const setPromptDraft = (f: (d: PromptDraft | undefined) => PromptDraft) => updateDraft(scope, (d) => ({ ...d, prompt: f(d.prompt) }));
  const running = session.state === SessionState.RUNNING;
  const isDiscussion = isDiscussionSession(session);
  const hasDiscussionEntries = useMemo(() => (items ?? []).some((it) => it.body.case === "discussion"), [items]);
  const [summarizing, setSummarizing] = useState(false);

  const summarizeNow = async () => {
    if (summarizing) return;
    setSummarizing(true);
    try {
      await send("/summarize", [], running ? SendMode.STEER : SendMode.UNSPECIFIED);
    } finally {
      setSummarizing(false);
    }
  };

  const update = async (title: string, req: Partial<Omit<UpdateSessionRequest, "name" | "$typeName">>) => {
    const res = await attempt(title, () => api.updateSession({ name: session.name, ...req }));
    if (res) putSession(nodeId, res.session!);
  };
  const [choice, setChoice, choiceBusy] = useOptimisticSetting<ModelChoice>(
    { agent: session.agent, model: session.model, options: session.options },
    (next) =>
      update(tr("Couldn't switch the model"), {
        ...(next.model !== session.model ? { model: next.model } : {}),
        options: optionChanges(session.options, next.options),
      }),
  );
  const [mode, setMode, modeBusy] = useOptimisticSetting(session.mode, (next) => update(tr("Couldn't switch the mode"), { mode: next }));
  const [plan, setPlan, planBusy] = useOptimisticSetting(session.plan, (next) => update(tr("Couldn't switch plan mode"), { plan: next }));

  const send = async (t: string, atts: UploadedAttachment[] = [], sendMode: SendMode = SendMode.UNSPECIFIED) =>
    (await attempt(tr("Couldn't send"), () =>
      api.sendMessage({ session: session.name, text: t, attachments: atts.map((a) => a.id), mode: sendMode }),
    )) !== undefined;

  /** Sends the annotations with the text; those added while it is on its way stay for the next message. */
  const sendWithAnnotations = async (t: string, atts: UploadedAttachment[], sendMode: SendMode) => {
    const sentText = annotations;
    const sentWeb = webAnnotations;
    const withTextAnns = formatAnnotationsForPrompt(sentText, t);
    const webFormatted = formatWebAnnotationsForPrompt(sentWeb, withTextAnns);
    const mergedAtts = [...webFormatted.attachments, ...atts];
    const ok = await send(webFormatted.text, mergedAtts, sendMode);
    if (ok) {
      for (const a of sentText) onRemoveAnnotation?.(a.id);
      for (const a of sentWeb) webAnnotationsStore.remove(scope, a.id);
    }
    return ok;
  };

  const pending = usePendingPrompts(items, onBackToBottom);
  const slots = usePromptSlots({
    item: pending.item,
    nav: pending.nav,
    agentTitle: agent?.title ?? session.agent,
    text,
    setText,
    held: promptDraft,
    setHeld: setPromptDraft,
    onAnswer,
    markdown,
    paneId,
    onBackToBottom,
  });

  return (
    <Composer
      placeholder={
        slots.placeholder ??
        placeholder ??
        (isDiscussion
          ? running
            ? tr("Type an interjection (Enter to queue, Alt+Enter for the next round · @ participants)")
            : tr("Speak to the room (@ a participant to ask them · /summarize to summarize now)")
          : running
            ? tr("Keep typing (Enter to queue, Alt+Enter to interject now)")
            : tr("Continue the conversation"))
      }
      running={running}
      text={text}
      onTextChange={setText}
      attachments={attachments}
      onAttachmentsChange={setAttachments}
      uploadNodeId={nodeId}
      hasExtraContent={annotations.length > 0 || webAnnotations.length > 0}
      above={
        <>
          <div className="mb-1.5 flex flex-wrap items-center gap-1.5 empty:hidden">
            {onOpenSubagent && <SubagentsDock nodeId={nodeId} session={session} onOpenSubagent={onOpenSubagent} />}
            <TodosDock items={items} />
            <ChangesDock
              nodeId={nodeId}
              workspace={session.workspace}
              items={items}
              earlier={earlierChanges}
              running={running}
              onOpenDiff={(path) => {
                const key = wsKey(nodeId, session.workspace);
                panes.setDiffScope(key, "session");
                if (path) panes.showDiffFile(scope, key, path);
                else panes.open(scope, "diff");
              }}
              onReview={onReview}
            />
            {onBackToBottom && !pending.item && <BackToBottom attention={session.attention} onClick={onBackToBottom} className="only:mx-auto" />}
          </div>
          <WebAnnotationDock
            nodeId={nodeId}
            annotations={webAnnotations}
            onRemove={(id) => webAnnotationsStore.remove(scope, id)}
            onRemoveScreenshot={(id) => webAnnotationsStore.removeScreenshot(scope, id)}
            onClear={() => webAnnotationsStore.clear(scope)}
          />
          <AnnotationDock
            annotations={annotations}
            onJump={(id) => onJumpAnnotation?.(id)}
            onHover={(id) => onHoverAnnotation?.(id)}
            onRemove={(id) => onRemoveAnnotation?.(id)}
            onClear={() => onClearAnnotations?.()}
          />
          <UsageLimitBar session={session} />
          <PinnedKnowledgeBar
            nodeId={nodeId}
            session={session}
            onOpen={(kind, name) => {
              focusKnowledge(nodeId, session.workspace, kind === "note" ? "notes" : "plans", name);
              panes.open(scope, "knowledge");
            }}
          />
        </>
      }
      below={<TelemetryBar context={session.context} />}
      onSend={(t, atts) => sendWithAnnotations(t, atts, running ? SendMode.QUEUE : SendMode.UNSPECIFIED)}
      onSteer={(t, atts) => sendWithAnnotations(t, atts, SendMode.STEER)}
      onStop={() => {
        markInterrupted(scope);
        void attempt(tr("Couldn't interrupt"), () => api.interrupt({ session: session.name }));
      }}
      attached={slots.attached}
      primary={slots.primary}
      onSubmit={slots.onSubmit}
      onHeightChange={onHeightChange}
      menu={{
        nodeId,
        workspace: session.workspace,
        commands,
        ...(isDiscussion
          ? {
              participants: session.discussion!.participants,
              discussionMode: session.discussion!.modeSnapshot!,
            }
          : {}),
      }}
      paneId={paneId}
      queued={{
        items: queuedItems,
        // Back into the input only once out of the queue: a message the turn's end took meanwhile was sent and stays sent.
        onEdit: async (i) => {
          const raw = serverQueue[i]!;
          const item = queuedItems[i]!;
          const res = await attempt(tr("Couldn't take the queued message back"), () => api.deleteQueuedMessage({ session: session.name, id: raw.id }));
          if (!res) return;
          putSession(nodeId, res.session!);
          setText((now) => (now ? `${item.text}\n${now}` : item.text));
          if (item.attachments?.length) {
            setAttachments((prev) => [
              ...prev,
              ...item.attachments!.map((a) => ({ key: `restored-${++draftSeq}`, name: a.name, mimeType: a.mimeType, size: a.size, uploaded: a })),
            ]);
          }
        },
        onSteer: (i) => {
          const raw = serverQueue[i];
          if (!raw) return;
          void attempt(tr("Couldn't interject"), () =>
            api.updateQueuedMessage({ session: session.name, id: raw.id, mode: SendMode.STEER }),
          ).then((res) => {
            if (res?.session) putSession(nodeId, res.session);
          });
        },
        onRemove: (i) => {
          const raw = serverQueue[i];
          if (!raw) return;
          void attempt(tr("Couldn't remove the queued message"), () => api.deleteQueuedMessage({ session: session.name, id: raw.id })).then((res) => {
            if (res?.session) putSession(nodeId, res.session);
          });
        },
      }}
      footer={
        session.codexCloudThreadId ? (
          <span className="text-xs text-muted-foreground">{session.model || tr("Codex Cloud")}</span>
        ) : isDiscussion ? (
          <>
            <span className="inline-flex items-center gap-1.5 rounded-full border border-clay/30 bg-clay/10 px-2.5 py-0.5 text-[11px] text-clay">
              <UsersIcon className="size-3" />
              <span>{trx("{0} · {1} people", session.discussion!.modeSnapshot!.title, session.discussion!.participants.length)}</span>
            </span>
            <Button
              type="button"
              variant="outline"
              size="chip"
              disabled={summarizing || (!running && !hasDiscussionEntries)}
              onClick={() => void summarizeNow()}
              className="gap-1 border-clay/35 text-clay hover:bg-clay/10"
            >
              <SparklesIcon className="size-3" />
              <span>{summarizing ? tr("Triggering a summary…") : tr("Summarize now")}</span>
            </Button>
            <ContextRing nodeId={nodeId} session={session} items={items} commands={commands} onSend={(t) => void send(t)} className="ms-auto" paneId={paneId} />
          </>
        ) : (
          <>
            <ModelPicker
              nodeId={nodeId}
              agents={agents}
              lockedAgent={session.agent}
              onHandoffAgent={onHandoffAgent}
              value={choice}
              onChange={setChoice}
              busy={choiceBusy}
              paneId={paneId}
            />
            {agent && (
              <>
                <ModeMenu agent={agent} value={mode} onChange={setMode} busy={modeBusy} paneId={paneId} />
                <PlanToggle agent={agent} value={plan} onChange={setPlan} busy={planBusy} />
              </>
            )}
            <ContextRing nodeId={nodeId} session={session} items={items} commands={commands} onSend={(t) => void send(t)} className="ms-auto" paneId={paneId} />
          </>
        )
      }
    />
  );
}

/**
 * Read-only bar replacing SessionComposer while the subagent overlay shows a
 * native subagent that cannot accept direct follow-up messages.
 */
export function ReadOnlySubagentComposer({
  message,
  onStop,
  onHeightChange,
}: {
  message: string;
  onStop?: () => Promise<void>;
  onHeightChange: (px: number) => void;
}) {
  const rootRef = useRef<HTMLDivElement>(null);
  const [stopping, setStopping] = useState(false);

  useLayoutEffect(() => {
    const el = rootRef.current!;
    const observer = new ResizeObserver(() => onHeightChange(el.offsetHeight));
    observer.observe(el);
    return () => observer.disconnect();
  }, [onHeightChange]);

  return (
    <div ref={rootRef} data-composer className="relative">
      <div className="flex items-center gap-3 rounded-composer bg-card px-4 py-3 text-muted-foreground text-sm shadow-composer opacity-85">
        <input
          type="text"
          readOnly
          disabled
          aria-label={message}
          value={message}
          className="min-w-0 flex-1 cursor-default bg-transparent text-muted-foreground text-sm outline-none"
        />
        {onStop && (
          <Button
            type="button"
            variant="outline"
            size="xs"
            disabled={stopping}
            onClick={() => {
              setStopping(true);
              void onStop().finally(() => setStopping(false));
            }}
            className="shrink-0"
          >{tr("Stop")}</Button>
        )}
      </div>
    </div>
  );
}
