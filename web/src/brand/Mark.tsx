import { mark } from "./shapes";

export interface MarkProps {
  /** Width and height in CSS pixels. Sharpest at multiples of 16. */
  size?: number;
  title?: string;
  className?: string;
}

/** Loupe reduced for small sizes: favicon, navigation, avatars. */
export function Mark({ size = 24, title, className }: MarkProps) {
  return (
    <svg
      className={className}
      width={size}
      height={size}
      viewBox="0 0 64 64"
      fill="currentColor"
      focusable="false"
      {...(title ? { role: "img", "aria-label": title } : { "aria-hidden": true })}
    >
      <path d={mark} />
    </svg>
  );
}
