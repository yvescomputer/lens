import { mark, word } from "./shapes";

export interface WordmarkProps {
  /** Height in CSS pixels. */
  height?: number;
  /** Put the mark in front of the letters. */
  withMark?: boolean;
  /** Pass "" when the surrounding link or heading is already labelled. */
  title?: string;
  className?: string;
}

export function Wordmark({ height = 24, withMark = true, title = "Lens", className }: WordmarkProps) {
  // Both boxes are 66 units high, so the letters keep their size with and without the mark.
  const [left, width] = withMark ? [4, 252.5] : [75, 181.5];
  return (
    <svg
      className={className}
      width={Math.round((height * width) / 66)}
      height={height}
      viewBox={`${left} 0 ${width} 66`}
      fill="currentColor"
      focusable="false"
      {...(title ? { role: "img", "aria-label": title } : { "aria-hidden": true })}
    >
      {withMark && <path d={mark} />}
      <path transform="translate(75 1.8)" d={word} />
    </svg>
  );
}
