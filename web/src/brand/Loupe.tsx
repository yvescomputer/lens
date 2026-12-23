import { useEffect, useId, useRef, type RefObject } from "react";
import { loupe, type Mood, type Part, type Shape } from "./shapes";

export type { Mood } from "./shapes";

/** Middle and radius of the glass, and where the pupil rests, on the 64 unit grid. */
const EYES: Partial<Record<Mood, { x: number; y: number; r: number }>> = {
  idle: { x: 24, y: 32, r: 14 },
  searching: { x: 21, y: 38, r: 14 },
  alert: { x: 24, y: 32, r: 15 },
};
const REST = { x: 21, y: 31 };
const REACH = 5;

/** Turns the pupil towards the pointer by setting --loupe-x and --loupe-y on the SVG. */
export function useGaze(ref: RefObject<SVGSVGElement | null>, active: boolean) {
  useEffect(() => {
    const svg = ref.current;
    if (!svg || !active) return;
    const still = window.matchMedia("(prefers-reduced-motion: reduce)");
    let frame = 0;
    const look = (x: number, y: number) => {
      svg.style.setProperty("--loupe-x", `${x.toFixed(2)}px`);
      svg.style.setProperty("--loupe-y", `${y.toFixed(2)}px`);
    };
    const rest = () => {
      cancelAnimationFrame(frame);
      look(0, 0);
    };
    const follow = (event: PointerEvent) => {
      if (still.matches) return;
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => {
        const box = svg.getBoundingClientRect();
        if (!box.width) return;
        const unit = box.width / 64;
        const dx = event.clientX - box.left - 24 * unit;
        const dy = event.clientY - box.top - 32 * unit;
        const pull = REACH / Math.max(Math.hypot(dx, dy), 24 * unit);
        look(24 + dx * pull - REST.x, 32 + dy * pull - REST.y);
      });
    };
    const page = document.documentElement;
    window.addEventListener("pointermove", follow, { passive: true });
    page.addEventListener("pointerleave", rest);
    still.addEventListener("change", rest);
    return () => {
      window.removeEventListener("pointermove", follow);
      page.removeEventListener("pointerleave", rest);
      still.removeEventListener("change", rest);
      rest();
    };
  }, [ref, active]);
}

function Draw({ shapes, part }: { shapes?: Shape[]; part: Part }) {
  if (!shapes) return null;
  return (
    <g className={`loupe-${part}`}>
      {shapes.map(({ d, w, cap }) =>
        w ? (
          <path key={d} d={d} fill="none" stroke="currentColor" strokeWidth={w} strokeLinecap={cap} strokeLinejoin="round" />
        ) : (
          <path key={d} d={d} fillRule="evenodd" />
        ),
      )}
    </g>
  );
}

export interface LoupeProps {
  mood?: Mood;
  /** Width and height in CSS pixels. Below 24 use Mark instead. */
  size?: number;
  /** Read out by screen readers. Leave it out when nearby text already says the same. */
  title?: string;
  /** Idle only: the eye follows the pointer. */
  follow?: boolean;
  className?: string;
}

export function Loupe({ mood = "idle", size = 96, title, follow = true, className }: LoupeProps) {
  const ref = useRef<SVGSVGElement>(null);
  const clip = useId();
  useGaze(ref, follow && mood === "idle");
  const parts = loupe[mood];
  const eye = EYES[mood];
  return (
    <svg
      ref={ref}
      className={className ? `loupe ${className}` : "loupe"}
      data-mood={mood}
      width={size}
      height={size}
      viewBox="0 0 64 64"
      fill="currentColor"
      focusable="false"
      {...(title ? { role: "img", "aria-label": title } : { "aria-hidden": true })}
    >
      <g key={mood} className="loupe-all">
        <Draw part="tail" shapes={parts.tail} />
        <Draw part="feet" shapes={parts.feet} />
        {mood === "asleep" ? (
          <Sleeper clip={clip} />
        ) : (
          <>
            <Draw part="body" shapes={parts.body} />
            <Draw part="pupil" shapes={parts.pupil} />
            <Draw part="eye" shapes={parts.eye} />
          </>
        )}
        {eye && (
          <>
            <clipPath id={clip}>
              <circle cx={eye.x} cy={eye.y} r={eye.r + 1} />
            </clipPath>
            <g clipPath={`url(#${clip})`}>
              {/* Waits above the glass; the blink pulls it down by its own height. */}
              <circle className="loupe-lid" cx={eye.x} cy={eye.y - 2 * eye.r - 2} r={eye.r + 1} />
            </g>
          </>
        )}
      </g>
      <Draw part="ticks" shapes={parts.ticks} />
      <Draw part="z" shapes={parts.z} />
    </svg>
  );
}

/** The closed eye is a hole in the body, so it shows whatever is behind Loupe. */
function Sleeper({ clip }: { clip: string }) {
  const { body, eye } = loupe.asleep;
  return (
    <>
      <mask id={clip} maskUnits="userSpaceOnUse" x="0" y="0" width="64" height="64">
        <path d="M0 0h64v64H0z" fill="#fff" />
        {eye?.map(({ d, w, cap }) => <path key={d} d={d} fill="none" stroke="#000" strokeWidth={w} strokeLinecap={cap} />)}
      </mask>
      <g mask={`url(#${clip})`}>
        <Draw part="body" shapes={body} />
      </g>
    </>
  );
}
