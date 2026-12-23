import { readFileSync } from "node:fs";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { Loupe, Mark, Wordmark } from "./index";
import { loupe, mark, word, type Mood } from "./shapes";

const moods = Object.keys(loupe) as Mood[];
const brandFile = (name: string) => readFileSync(new URL(`../../../brand/${name}`, import.meta.url), "utf8");

describe("Loupe", () => {
  it.each(moods)("draws %s without inline styles", (mood) => {
    const html = renderToStaticMarkup(<Loupe mood={mood} />);
    expect(html).toContain(`data-mood="${mood}"`);
    expect(html).toContain('aria-hidden="true"');
    expect(html).not.toContain("style=");
    expect(html).not.toContain("NaN");
  });

  it("is an image with a name when it has a title", () => {
    const html = renderToStaticMarkup(<Loupe title="No logs yet" mood="asleep" />);
    expect(html).toContain('role="img" aria-label="No logs yet"');
    expect(html).not.toContain("aria-hidden");
  });

  it("gives every instance its own clip path", () => {
    const html = renderToStaticMarkup(<><Loupe /><Loupe /></>);
    const ids = [...html.matchAll(/ id="([^"]+)"/g)].map((m) => m[1]);
    expect(ids).toHaveLength(2);
    expect(new Set(ids).size).toBe(2);
  });
});

describe("Mark and Wordmark", () => {
  it("names the wordmark and hides the mark by default", () => {
    expect(renderToStaticMarkup(<Wordmark />)).toContain('aria-label="Lens"');
    expect(renderToStaticMarkup(<Wordmark title="" />)).toContain('aria-hidden="true"');
    expect(renderToStaticMarkup(<Mark />)).toContain('aria-hidden="true"');
  });

  it("uses the same paths as the files in brand/", () => {
    expect(brandFile("mark.svg")).toContain(mark);
    expect(brandFile("logo.svg")).toContain(mark);
    expect(brandFile("logo.svg")).toContain(word);
  });
});
