// What a flyout shows, placed in its full-height panel beside the row that
// opened it (issue 45). It lines up with the row where there is room; near
// the window's far edge it slides back until it fits, and when it is taller
// than the window it fills the panel and scrolls.
import { useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { motion } from "motion/react";

/**
 * Where content this tall sits in a panel this tall, wanting to sit `want`
 * from the edge it is anchored to: as close to `want` as fits, and capped
 * at the panel's height when it cannot fit at all. A panel not yet measured
 * (0) leaves it at `want`.
 */
export function placeFlyout(want: number, content: number, room: number): { at: number; maxHeight?: number } {
  const at = Math.max(0, want);
  if (room <= 0) return { at };
  if (content > room) return { at: 0, maxHeight: room };
  return { at: Math.min(at, room - content) };
}

const spring = { type: "spring", stiffness: 500, damping: 40 } as const;

/**
 * The flyout's content, `offset` px from the panel's top (a Service's menu,
 * which hangs down from its row) or bottom (a Node's status, which grows up
 * from its row, the Nodes sitting at the bottom of the sidebar).
 */
export function FlyoutContent({ edge, offset, children }: { edge: "top" | "bottom"; offset: number; children: ReactNode }) {
  const box = useRef<HTMLDivElement>(null);
  const inner = useRef<HTMLDivElement>(null);
  const [size, setSize] = useState({ content: 0, room: 0 });
  useLayoutEffect(() => {
    const el = box.current;
    const panel = el?.parentElement;
    if (!el || !panel || !inner.current) return;
    const measure = () => {
      // The inner block's height is the content's own, even while the box
      // is capped and scrolling; the box adds its borders.
      const content = (inner.current?.offsetHeight ?? 0) + (el.offsetHeight - el.clientHeight);
      const room = panel.clientHeight;
      setSize((s) => (s.content === content && s.room === room ? s : { content, room }));
    };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(panel);
    ro.observe(inner.current);
    return () => ro.disconnect();
  }, []);
  const { at, maxHeight } = placeFlyout(offset, size.content, size.room);
  return (
    <motion.div
      ref={box}
      data-testid="flyout-content"
      initial={false}
      animate={{ [edge]: at }}
      transition={{ [edge]: spring }}
      className="absolute inset-x-0 overflow-y-auto border-y"
      style={{ [edge]: at, maxHeight }}
    >
      <div ref={inner}>{children}</div>
    </motion.div>
  );
}
