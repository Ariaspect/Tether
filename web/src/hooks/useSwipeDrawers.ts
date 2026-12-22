// Swiping sideways on a phone pulls the drawers out from the screen's sides
// and pushes them back: the sidebar from the left, the panes from the right.
// The drawer follows the finger 1:1, moved straight on the DOM each frame with
// no render (after CodexHost's use-phone-drawer-motion.ts), and on release
// springs open or shut by how far and how fast it went.

import { useEffect, useRef } from "react";

import { useSidebar } from "~/components/ui/sidebar";

const MOBILE_MAX_PX = 768;
/** A touch starting this close to a side of the screen is the OS's Back gesture. */
export const EDGE_PX = 24;
/** How far the finger goes before the swipe counts as sideways or as a scroll. */
const LOCK_PX = 10;
/** A release faster than this, in px/ms, settles the way it was going whatever the distance. */
export const FLING = 0.4;
/** The span of the last moves the release velocity is measured over. */
const VELOCITY_MS = 80;
const SETTLE_MS = 280;
const SPRING = "cubic-bezier(.32,.72,0,1)";

export type DrawerSide = "left" | "right";

const OWN_TAGS = new Set(["INPUT", "TEXTAREA", "SELECT", "PRE", "TABLE"]);

/** Whether a touch on target belongs to the page: a field, a terminal, a selection, or anything that scrolls sideways. */
export function ignoresTouch(target: EventTarget | null): boolean {
  const selection = window.getSelection();
  if (selection && !selection.isCollapsed) return true;
  // A touch lands on text and on SVG shapes too; their element decides.
  const node = target as Node | null;
  for (let el = node?.nodeType === 1 ? (node as Element) : (node?.parentElement ?? null); el; el = el.parentElement) {
    if (OWN_TAGS.has(el.tagName) || el.hasAttribute("data-terminal") || el.hasAttribute("data-no-swipe")) return true;
    if (el.scrollWidth > el.clientWidth + 4) {
      const { overflowX } = getComputedStyle(el);
      if (overflowX === "auto" || overflowX === "scroll") return true;
    }
  }
  return false;
}

/** Whether x, on a screen width px wide, is where the OS takes the swipe. */
export function inEdge(x: number, width: number): boolean {
  return x < EDGE_PX || x > width - EDGE_PX;
}

export interface Sample {
  x: number;
  t: number;
}

/** How fast the finger went over the last VELOCITY_MS of samples, in px/ms, rightward positive. */
export function velocityOf(samples: Sample[]): number {
  const last = samples.at(-1)!;
  const first = samples.find((s) => last.t - s.t <= VELOCITY_MS)!;
  return last.t === first.t ? 0 : (last.x - first.x) / (last.t - first.t);
}

/** How far out of width the drawer of side is, from shut (0) to open (width), from out once the finger moved dx. */
export function openness(side: DrawerSide, from: number, dx: number, width: number): number {
  return Math.min(width, Math.max(0, from + (side === "left" ? dx : -dx)));
}

/** Whether the drawer of side, let go out of width out with the finger at velocity (rightward positive), springs open. */
export function settlesOpen(side: DrawerSide, out: number, width: number, velocity: number): boolean {
  const opening = side === "left" ? velocity : -velocity;
  if (Math.abs(opening) >= FLING) return opening > 0;
  return out >= width / 2;
}

/** The drawer of side on screen and not on its way out. */
function drawerOf(side: DrawerSide): HTMLElement | null {
  return document.querySelector<HTMLElement>(`[data-drawer="${side}"]:not([data-ending-style])`);
}

/** What the drawer's sheet put on the page: the drawer, its backdrop and the layer under them. */
function sheetOf(drawer: HTMLElement): HTMLElement {
  return drawer.closest<HTMLElement>('[data-slot="sheet-viewport"]')!.parentElement!;
}

const DRAWER_STYLES = ["transform", "translate", "opacity", "transition"];

/** Puts the drawer out of width out, and its backdrop as dark as that is far, moving there by transition. */
function place(drawer: HTMLElement, backdrop: HTMLElement, side: DrawerSide, out: number, width: number, transition = "none") {
  drawer.style.transition = backdrop.style.transition = transition;
  // The sheet's own enter offset and fade would add to the drag.
  drawer.style.translate = "none";
  drawer.style.opacity = "1";
  drawer.style.transform = `translate3d(${side === "left" ? out - width : width - out}px,0,0)`;
  backdrop.style.opacity = String(out / width);
}

/** Hands the drawer back to its CSS. */
function release(drawer: HTMLElement, backdrop: HTMLElement) {
  for (const p of DRAWER_STYLES) {
    drawer.style.removeProperty(p);
    backdrop.style.removeProperty(p);
  }
}

export interface DrawerHandlers {
  open: () => void;
  close: () => void;
}

export interface SwipeDrawers {
  enabled?: boolean;
  left: DrawerHandlers;
  /** Without it a leftward swipe does nothing. */
  right?: DrawerHandlers;
}

interface Drag {
  /** The drawer pulled: known from the start when pushing an open one back, on taking hold when pulling one out. */
  side?: DrawerSide;
  wasOpen: boolean;
  x0: number;
  y0: number;
  x: number;
  /** Where the finger was when the swipe took hold. */
  lockX?: number;
  samples: Sample[];
  drawer?: HTMLElement | null;
  backdrop?: HTMLElement;
  width: number;
  out: number;
  frame: number;
}

const DRAWER_SIDES: DrawerSide[] = ["left", "right"];

/**
 * The drawer swipes of a phone (under 768px): a swipe starting in el pulls a
 * drawer out, rightward the sidebar and leftward the panes; one starting on an
 * open drawer or its backdrop pushes it back. A second finger, or the swipe
 * cut short, puts the drawer back as it was.
 */
export function useSwipeDrawers(el: HTMLElement | null, opts: SwipeDrawers) {
  const latest = useRef(opts);
  useEffect(() => {
    latest.current = opts;
  });
  const enabled = opts.enabled ?? true;

  useEffect(() => {
    if (!el || !enabled) return;
    let drag: Drag | undefined;
    // The spring under way, and what its end does: hands the drawer back to its CSS, or closes it.
    let settling: { timer: ReturnType<typeof setTimeout>; finish: () => void } | undefined;
    const handlers = (side: DrawerSide) => (side === "left" ? latest.current.left : latest.current.right);

    // Each frame the drawer, once its sheet is on the page, goes where the finger is.
    const follow = (d: Drag) => {
      const step = () => {
        d.drawer ||= drawerOf(d.side!);
        if (d.drawer) {
          d.backdrop ??= sheetOf(d.drawer).querySelector<HTMLElement>('[data-slot="sheet-backdrop"]')!;
          d.width ||= d.drawer.offsetWidth;
          d.out = openness(d.side!, d.wasOpen ? d.width : 0, d.x - d.lockX!, d.width);
          place(d.drawer, d.backdrop, d.side!, d.out, d.width);
        }
        d.frame = requestAnimationFrame(step);
      };
      step();
    };

    const settle = (d: Drag, open: boolean) => {
      cancelAnimationFrame(d.frame);
      drag = undefined;
      const side = d.side!;
      const { drawer, backdrop } = d;
      // Let go before its sheet showed: it opens as a tap would open it, or not at all.
      if (!drawer) {
        if (!open) handlers(side)!.close();
        return;
      }
      place(drawer, backdrop!, side, open ? d.width : 0, d.width, `transform ${SETTLE_MS}ms ${SPRING}, opacity ${SETTLE_MS}ms ${SPRING}`);
      const finish = () => {
        settling = undefined;
        if (open) release(drawer, backdrop!);
        else handlers(side)!.close();
      };
      settling = { timer: setTimeout(finish, SETTLE_MS), finish };
    };

    const onStart = (e: TouchEvent) => {
      if (drag?.lockX !== undefined) return settle(drag, drag.wasOpen);
      drag = undefined;
      if (settling || e.touches.length !== 1 || window.innerWidth >= MOBILE_MAX_PX) return;
      const t = e.touches[0]!;
      if (inEdge(t.clientX, window.innerWidth) || ignoresTouch(e.target)) return;
      const target = e.target as Node;
      const open = DRAWER_SIDES.find((side) => {
        const drawer = handlers(side) && drawerOf(side);
        return drawer && sheetOf(drawer).contains(target);
      });
      if (!open && !el.contains(target)) return;
      const at = { x: t.clientX, t: e.timeStamp };
      drag = { side: open, wasOpen: open !== undefined, x0: t.clientX, y0: t.clientY, x: t.clientX, samples: [at], width: 0, out: 0, frame: 0 };
    };

    const onMove = (e: TouchEvent) => {
      const d = drag;
      if (!d) return;
      if (e.touches.length !== 1) {
        if (d.lockX !== undefined) settle(d, d.wasOpen);
        drag = undefined;
        return;
      }
      const t = e.touches[0]!;
      d.x = t.clientX;
      d.samples = [...d.samples.filter((s) => e.timeStamp - s.t <= VELOCITY_MS), { x: t.clientX, t: e.timeStamp }];
      if (d.lockX !== undefined) return;
      if (window.getSelection()?.isCollapsed === false || document.querySelector("[data-quote-selection]")) {
        drag = undefined;
        return;
      }
      const dx = t.clientX - d.x0;
      const dy = t.clientY - d.y0;
      if (Math.abs(dy) > Math.abs(dx) && Math.abs(dy) > LOCK_PX) {
        drag = undefined;
        return;
      }
      if (Math.abs(dx) < LOCK_PX) return;
      // An open drawer only goes back; a shut one comes out of the side the finger moves away from.
      const side = d.side ?? (dx > 0 ? "left" : "right");
      if (d.wasOpen ? (side === "left") === (dx > 0) : !handlers(side)) {
        drag = undefined;
        return;
      }
      if (!d.wasOpen) handlers(side)!.open();
      d.side = side;
      d.lockX = t.clientX;
      follow(d);
    };

    const onEnd = (e: TouchEvent) => {
      const d = drag;
      if (!d || e.touches.length > 0) return;
      if (d.lockX === undefined) {
        drag = undefined;
        return;
      }
      settle(d, settlesOpen(d.side!, d.out, d.width || window.innerWidth, velocityOf(d.samples)));
    };

    const onCancel = () => {
      if (drag?.lockX !== undefined) settle(drag, drag.wasOpen);
      drag = undefined;
    };

    // On the document: the drawers are portaled out of el.
    document.addEventListener("touchstart", onStart, { passive: true });
    document.addEventListener("touchmove", onMove, { passive: true });
    document.addEventListener("touchend", onEnd, { passive: true });
    document.addEventListener("touchcancel", onCancel, { passive: true });
    return () => {
      document.removeEventListener("touchstart", onStart);
      document.removeEventListener("touchmove", onMove);
      document.removeEventListener("touchend", onEnd);
      document.removeEventListener("touchcancel", onCancel);
      // Cut short, a swipe puts the drawer back at once, and a spring ends where it was going.
      if (drag?.lockX !== undefined) settle(drag, drag.wasOpen);
      if (settling) {
        clearTimeout(settling.timer);
        settling.finish();
      }
    };
  }, [el, enabled]);
}

/** The sidebar's swipe alone, for a page with no panes. */
export function useSidebarSwipe(el: HTMLElement | null) {
  const { setOpenMobile } = useSidebar();
  useSwipeDrawers(el, { left: { open: () => setOpenMobile(true), close: () => setOpenMobile(false) } });
}
