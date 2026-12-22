import { CopyIcon, MessageCircleIcon, QuoteIcon } from "lucide-react";
import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from "react";
import { useCopyToClipboard } from "~/hooks/useCopyToClipboard";
import { tr } from "~/lib/i18n";

interface SelectionTarget {
  itemId: string;
  quote: string;
  x: number;
  y: number;
  touch: boolean;
  range?: Range;
}

function findAssistantItemId(node: Node | null): string | null {
  let cur: Node | null = node;
  while (cur) {
    if (cur instanceof HTMLElement) {
      const id = cur.getAttribute("data-assistant-item-id");
      if (id) return id;
    }
    cur = cur.parentNode;
  }
  return null;
}

export function SelectionMenu({
  containerRef,
  onQuote,
  onAskSide,
}: {
  containerRef: RefObject<HTMLDivElement | null>;
  onQuote?: (itemId: string, quote: string) => void;
  onAskSide?: (itemId: string, quote: string) => void;
}) {
  const [target, setTarget] = useState<SelectionTarget | null>(null);
  const menuRef = useRef<HTMLDivElement>(null);
  const customRange = useRef<Range | null>(null);
  const dismiss = () => {
    customRange.current = null;
    const selection = window.getSelection();
    if (selection?.anchorNode && containerRef.current?.contains(selection.anchorNode)) selection.removeAllRanges();
    setTarget(null);
  };
  const { copyToClipboard } = useCopyToClipboard<SelectionTarget>({
    onCopy: (copied) => {
      if (copied === target) dismiss();
    },
  });
  const toolbarRef = useRef<HTMLDivElement>(null);

  useLayoutEffect(() => {
    const bar = toolbarRef.current;
    if (!bar || !target) return;
    const margin = bar.offsetWidth / 2 + 12;
    const center = target.touch ? window.innerWidth / 2 : target.x;
    bar.style.left = `${Math.max(margin, Math.min(window.innerWidth - margin, center))}px`;
    const rect = target.range?.getBoundingClientRect();
    const height = bar.offsetHeight;
    const top = rect
      ? rect.top >= height + 34 ? rect.top - height - 26 : rect.bottom + 26
      : target.y;
    bar.style.top = `${Math.max(8, Math.min(window.innerHeight - height - 8, top))}px`;
  }, [target, onAskSide]);

  useLayoutEffect(() => {
    customRange.current = target?.range ?? null;
  }, [target]);

  useEffect(() => {
    if (!onQuote) return;
    const ios = /iPhone|iPad|iPod/.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1);
    const custom = ios && !!document.caretRangeFromPoint && typeof Intl.Segmenter !== "undefined";
    let hold: { x: number; y: number; timer: number } | undefined;
    const cancelHold = () => {
      if (hold) window.clearTimeout(hold.timer);
      hold = undefined;
    };
    const readSelection = () => {
      const container = containerRef.current;
      const sel = window.getSelection();
      if (!container || !sel || sel.isCollapsed || sel.rangeCount === 0) {
        if (!customRange.current) setTarget(null);
        return;
      }
      const quote = sel.toString().trim();
      if (!quote) {
        setTarget(null);
        return;
      }
      const range = sel.getRangeAt(0);
      if (!container.contains(range.commonAncestorContainer)) {
        setTarget(null);
        return;
      }
      const itemId = findAssistantItemId(range.startContainer) ?? findAssistantItemId(range.commonAncestorContainer);
      if (!itemId) {
        setTarget(null);
        return;
      }
      const rect = range.getBoundingClientRect();
      if (rect.width === 0 && rect.height === 0) return;
      const coarse = window.matchMedia("(pointer: coarse)").matches;
      const x = rect.left + rect.width / 2;
      const y = coarse || rect.top < 72 ? rect.bottom + 24 : rect.top - 52;
      if (coarse && custom && findAssistantItemId(range.endContainer) === itemId) {
        cancelHold();
        const saved = range.cloneRange();
        customRange.current = saved;
        sel.removeAllRanges();
        setTarget({ itemId, quote, x, y, touch: true, range: saved });
      } else {
        setTarget({ itemId, quote, x, y, touch: coarse });
      }
    };

    let frame = 0;
    const onPointerUp = (event: PointerEvent) => {
      cancelHold();
      cancelAnimationFrame(frame);
      if (menuRef.current?.contains(event.target as Node)) return;
      frame = requestAnimationFrame(readSelection);
    };
    const onSelectionChange = () => {
      const sel = window.getSelection();
      if (!sel || sel.isCollapsed) {
        if (!customRange.current) setTarget(null);
      } else if (window.matchMedia("(pointer: coarse)").matches) {
        readSelection();
      }
    };
    const onPointerDown = (e: PointerEvent) => {
      cancelHold();
      cancelAnimationFrame(frame);
      if (menuRef.current?.contains(e.target as Node)) return;
      if (customRange.current) dismiss();
      else setTarget(null);
      if (!custom || !e.isPrimary || e.pointerType !== "touch" || !(e.target instanceof Element)) return;
      if (!containerRef.current?.contains(e.target) || e.target.closest("a,button,input,textarea,img,pre,[contenteditable]")) return;
      const itemId = findAssistantItemId(e.target);
      if (!itemId) return;
      const { clientX: x, clientY: y } = e;
      const timer = window.setTimeout(() => {
        hold = undefined;
        const range = document.caretRangeFromPoint(x, y);
        const node = range?.startContainer;
        if (!range || !(node instanceof Text) || !node.length || findAssistantItemId(node) !== itemId) return;
        const word = new Intl.Segmenter(undefined, { granularity: "word" }).segment(node.data)
          .containing(Math.min(range.startOffset, node.length - 1));
        if (!word?.segment.trim()) return;
        range.setStart(node, word.index);
        range.setEnd(node, word.index + word.segment.length);
        if (!Array.from(range.getClientRects()).some(rect => x >= rect.left && x <= rect.right && y >= rect.top && y <= rect.bottom)) return;
        customRange.current = range;
        setTarget({ itemId, quote: word.segment, range, touch: true, x, y });
      }, 450);
      hold = { x, y, timer };
    };
    const onPointerMove = (e: PointerEvent) => {
      if (hold && Math.hypot(e.clientX - hold.x, e.clientY - hold.y) > 8) cancelHold();
    };
    // The bar sits where the selection was, so the timeline scrolling it away closes the bar.
    const scroller = containerRef.current!;
    const onScroll = () => {
      cancelHold();
      cancelAnimationFrame(frame);
      if (customRange.current) dismiss();
      else setTarget(null);
    };
    const onContextMenu = (event: MouseEvent) => {
      if (!customRange.current || !(event.target instanceof Element) || event.target.closest("a,button,input,textarea,img")) return;
      if (findAssistantItemId(event.target) === findAssistantItemId(customRange.current.startContainer)) event.preventDefault();
    };

    scroller.addEventListener("contextmenu", onContextMenu);
    document.addEventListener("pointermove", onPointerMove);
    document.addEventListener("pointercancel", cancelHold);
    window.addEventListener("blur", onScroll);
    window.addEventListener("resize", onScroll);
    document.addEventListener("pointerup", onPointerUp);
    document.addEventListener("selectionchange", onSelectionChange);
    document.addEventListener("pointerdown", onPointerDown, true);
    scroller.addEventListener("scroll", onScroll, { passive: true });
    return () => {
      cancelHold();
      document.removeEventListener("pointermove", onPointerMove);
      document.removeEventListener("pointercancel", cancelHold);
      window.removeEventListener("blur", onScroll);
      cancelAnimationFrame(frame);
      scroller.removeEventListener("contextmenu", onContextMenu);
      window.removeEventListener("resize", onScroll);
      document.removeEventListener("pointerup", onPointerUp);
      document.removeEventListener("selectionchange", onSelectionChange);
      document.removeEventListener("pointerdown", onPointerDown, true);
      scroller.removeEventListener("scroll", onScroll);
    };
  }, [containerRef, onQuote]);

  if (!target || !onQuote) return null;

  const commit = (to: (itemId: string, quote: string) => void) => {
    dismiss();
    to(target.itemId, target.quote);
  };

  const rects = Array.from(target.range?.getClientRects() ?? []).filter(rect => rect.width && rect.height);
  const handle = (start: boolean) => {
    if (!target.range) return null;
    const rect = rects[start ? 0 : rects.length - 1];
    if (!rect) return null;
    return (
      <div
        className="fixed z-50 flex size-[40px] touch-none select-none items-center justify-center [-webkit-touch-callout:none]"
        style={{ left: (start ? rect.left : rect.right) - 20, top: (start ? rect.top - 7 : rect.bottom + 7) - 20 }}
        onPointerDown={(event) => {
          event.preventDefault();
          event.currentTarget.setPointerCapture(event.pointerId);
        }}
        onPointerMove={(event) => {
          if (!event.currentTarget.hasPointerCapture(event.pointerId) || !target.range) return;
          const point = document.caretRangeFromPoint(event.clientX, event.clientY + (start ? 16 : -16));
          if (!point || findAssistantItemId(point.startContainer) !== target.itemId) return;
          const range = target.range.cloneRange();
          if (start) range.setStart(point.startContainer, point.startOffset);
          else range.setEnd(point.startContainer, point.startOffset);
          const quote = range.toString().trim();
          if (!quote) return;
          customRange.current = range;
          setTarget({ ...target, range, quote });
        }}
      >
        <span className="pointer-events-none size-3.5 rounded-full bg-blue-500" />
      </div>
    );
  };

  const button = "inline-flex min-h-8 shrink-0 cursor-pointer items-center justify-center gap-1.5 whitespace-nowrap rounded-full px-3 text-foreground text-xs font-medium transition-colors hover:bg-accent pointer-coarse:min-h-10 pointer-coarse:px-2";
  return (
    <div ref={menuRef} data-no-swipe data-quote-selection>
      {rects.length > 0 && (
        <div aria-hidden className="pointer-events-none fixed inset-0 z-30 opacity-30">
          {rects.map(({ left, top, width, height }, index) => (
            <span key={index} className="absolute bg-blue-500" style={{ left, top, width, height }} />
          ))}
        </div>
      )}
      {handle(true)}
      {handle(false)}
      <div
        ref={toolbarRef}
        role="toolbar"
        aria-label={tr("Selection actions")}
        onPointerDown={(event) => event.preventDefault()}
        className="glass-surface fixed z-40 flex w-max max-w-[calc(100vw-24px)] -translate-x-1/2 select-none items-center gap-1 overflow-x-auto rounded-full border border-border/80 p-1 shadow-panel [-webkit-touch-callout:none]"
      >
        {target.touch && (
          <button type="button" className={button} onClick={() => copyToClipboard(target.quote, target)}>
            <CopyIcon className="size-3.5" />
            <span className="max-[360px]:sr-only">{tr("Copy")}</span>
          </button>
        )}
        <button type="button" aria-label={tr("Add to conversation")} onClick={() => commit(onQuote)} className={button}>
          <QuoteIcon className="size-3.5 text-clay" />
          <span>{target.touch ? tr("Quote") : tr("Add to conversation")}</span>
        </button>
        {onAskSide && (
          <>
            <span className="h-4 w-px shrink-0 bg-divider" aria-hidden />
            <button type="button" aria-label={tr("Ask in the side chat")} onClick={() => commit(onAskSide)} className={button}>
              <MessageCircleIcon className="size-3.5 text-info-foreground" />
              <span>{target.touch ? tr("Side chat") : tr("Ask in the side chat")}</span>
            </button>
          </>
        )}
      </div>
    </div>
  );
}
