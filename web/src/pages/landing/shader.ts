// One full-screen fragment shader. It draws lines of text from two textures, so any zoom costs the same
// and the glass can bend real letters instead of a picture of them. All lengths are CSS pixels, y down.
export const VERTEX = `#version 300 es
void main() {
  gl_Position = vec4(gl_VertexID == 1 ? 3. : -1., gl_VertexID == 2 ? 3. : -1., 0., 1.);
}`

export const FRAGMENT = `#version 300 es
precision highp float;
precision highp sampler2D;
out vec4 color;

uniform sampler2D uAtlas;  // The printable ASCII letters, 16 x 6.
uniform sampler2D uText;   // One letter per texel, one line per row. Ordinary lines first, failures after them.
uniform sampler2D uMask;   // Red: the headline. Green: where the page has text of its own.
uniform vec2 uView;
uniform float uScale;      // Device pixels per CSS pixel.
uniform float uTime;
uniform float uPrint;      // 0 to 1: the lines write themselves.
uniform vec3 uInk;
uniform vec3 uPaper;
uniform vec3 uAlarm;
uniform vec2 uCell;        // Size of a small letter.
uniform vec2 uCellBig;     // Size of a letter once the zoom has arrived.
uniform vec3 uStop;        // The full stop: middle and half its width.
uniform vec2 uAnchor;      // Where the full stop is on the screen.
uniform float uZoom;
uniform float uZoomEnd;
uniform vec4 uHole;        // A rectangle without failures, for the caption.
uniform float uWall;       // How strong the failures are.
uniform float uWipe;       // Radius of the calm that spreads from Loupe.
uniform float uCipher;     // 1: unreadable outside of the glass.
uniform vec4 uLoupe;       // Middle of the glass, pixels per unit, and 1 for the animal or 0 for the tool.
uniform vec2 uGaze;
uniform float uSway;
uniform float uBlink;
uniform float uShow;

const float ROWS = 768.;
const float FAILURES = 256.;
const float COLUMNS = 112.;

float hash(float n) { return fract(sin(n * 91.3458) * 47453.5453); }
float hash2(vec2 p) { return fract(sin(dot(p, vec2(12.9898, 78.233))) * 43758.5453); }

float letter(float code, vec2 at, vec2 dx, vec2 dy) {
  float i = code - 32.;
  if (i < .5 || i > 94.5) return 0.;
  vec2 size = vec2(1. / 16., 1. / 6.);
  return textureGrad(uAtlas, (vec2(mod(i, 16.), floor(i / 16.)) + at) * size, dx * size, dy * size).r;
}
float codeAt(float column, float row) {
  return floor(texelFetch(uText, ivec2(int(column), int(row)), 0).r * 255. + .5);
}
// New lines push the old ones up, one line at a time, like a terminal.
float tail(float t) { return floor(t) + smoothstep(0., .4, fract(t)); }

float mask(vec2 w) {
  // Four samples round off the steps that would show when the letters are flown through.
  vec2 at = w / uView, o = .8 / vec2(textureSize(uMask, 0));
  float m = .25 * (texture(uMask, at + o).r + texture(uMask, at - o).r + texture(uMask, at + vec2(o.x, -o.y)).r + texture(uMask, at + vec2(-o.x, o.y)).r);
  return clamp((m - .5) / max(fwidth(m), .02) + .5, 0., 1.);
}

float within(vec2 p, vec4 r) {
  vec2 i = step(r.xy, p) * step(p, r.zw);
  return i.x * i.y;
}

// The page at rest: small lines, and a headline that is cut out of them.
vec3 page(vec2 w, vec2 dx, vec2 dy, float inside, float bare, float cut) {
  vec2 c = w / uCell;
  float block = floor(c.x / COLUMNS);
  float x = c.x - block * COLUMNS;
  float ink = bare > .5 ? 0. : cut;
  float y = c.y + tail(uTime * mix(.35, 1.1, hash(block + 3.)) + hash(block) * 700.);
  float row = mod(floor(y), ROWS);
  float column = floor(x);
  float code = codeAt(column, row);
  vec2 f = vec2(fract(x), fract(y));
  float readable = inside;
  if (uCipher > .5 && inside < .5) {
    vec2 cell = vec2(floor(c.x), floor(c.y));
    code = 33. + floor(hash2(cell + floor(uTime * .7 + hash2(cell) * 9.) * .37) * 93.);
    f.y = fract(c.y);
    row = floor(c.y);
  }
  float drawn = letter(code, f, dx / uCell, dy / uCell);
  float printed = step(hash(floor(c.y) + 5.) * .55 + clamp(w.x / uView.x, 0., 1.) * .45, uPrint * 1.01);
  vec2 middle = (floor(c) + .5) * uCell;
  float clear = 1. - (bare > .5 && uCipher < .5 ? within(middle, uHole) : step(.5, texture(uMask, middle / uView).g));
  float faint = drawn * mix(uCipher > .5 ? .5 : .2, .95, readable) * clear;
  vec3 around = mix(uPaper, uInk, faint * printed);
  vec3 letters = mix(uInk, uPaper, drawn * mix(.42, .95, readable));
  return mix(around, letters, ink * printed);
}

// Inside the full stop: every checkout that failed.
vec3 failures(vec2 s, vec2 dx, vec2 dy, float inside) {
  float k = uZoomEnd / uZoom;
  vec2 q = (s - uAnchor) * k + uView * .5;
  vec2 c = q / uCellBig;
  float block = floor(c.x / COLUMNS);
  float x = c.x - block * COLUMNS;
  float y = c.y + tail(uTime * 2.6 + block * 57.);
  float row = ROWS + mod(floor(y), FAILURES);
  float drawn = letter(codeAt(floor(x), row), vec2(fract(x), fract(y)), dx * k / uCellBig, dy * k / uCellBig);
  vec2 middle = (floor(c) + .5) * uCellBig;
  float arrived = smoothstep(.12, .6, uZoom / uZoomEnd);
  return mix(uAlarm, uPaper, drawn * arrived * max(uWall, inside * .95) * (1. - within(middle, uHole)));
}

float disc(vec2 p, float r) { return length(p) - r; }
float box(vec2 p, vec2 a, vec2 b) {
  vec2 d = abs(p - (a + b) * .5) - (b - a) * .5;
  return length(max(d, 0.)) + min(max(d.x, d.y), 0.);
}
float stroke(vec2 p, vec2 a, vec2 b, float w) {
  vec2 v = b - a;
  return length(p - a - v * clamp(dot(p - a, v) / dot(v, v), 0., 1.)) - w * .5;
}
float foot(vec2 p) {
  float toe = max(max(disc(p - vec2(18., 60.), 5.), p.x - 20.), p.y - 60.);
  return min(toe, box(p, vec2(18., 50.), vec2(25., 60.)));
}

// Loupe on his 64 unit grid, the same geometry as brand/build.py. p is measured from the middle of the glass.
float loupe(vec2 p, float animal, float radius) {
  vec2 body = p + mix(vec2(27., 35.), vec2(24., 32.), animal);
  float all = disc(body - vec2(27., 35.), 22.);
  vec2 hinge = vec2(41., 23.);
  float a = uSway;
  vec2 t = body - hinge;
  t = vec2(cos(a) * t.x + sin(a) * t.y, -sin(a) * t.x + cos(a) * t.y) + hinge;
  all = min(all, stroke(t, vec2(39., 23.), vec2(50., 12.), 5.));
  all = min(all, stroke(t, vec2(50., 12.), vec2(57., 5.), 8.));
  vec2 f = body + vec2(0., (1. - animal) * 12.);
  all = min(all, min(foot(f), foot(f - vec2(17., 0.))));
  all = max(all, -disc(p, radius));
  if (animal > .15) {
    vec2 e = p - (vec2(-3., -1.) + uGaze);
    e.y /= max(uBlink, .08);
    float r = 8. * smoothstep(.15, 1., animal);
    float pupil = max(disc(e, r), -disc(e + 3. * r / 8., 2.5 * r / 8.));
    all = min(all, max(pupil * max(uBlink, .08), disc(p, radius + 1.)));
  }
  return all;
}

void main() {
  vec2 s = vec2(gl_FragCoord.x / uScale, uView.y - gl_FragCoord.y / uScale);
  float unit = uLoupe.z;
  float animal = uLoupe.w;
  float radius = mix(19.4, 14., animal);
  vec2 p = (s - uLoupe.xy) / unit;
  float r = length(p) / radius;
  float glass = uShow * (1. - animal) * step(r, 1.);

  // A thick lens: strong in the middle, and at the rim it squeezes in what lies around it.
  float power = mix(3., 1.7, smoothstep(1., 12., uZoom));
  float bend = (1. / power) * (1. + (power * .97 - 1.) * pow(min(r, 1.), 6.));
  vec2 seen = mix(s, uLoupe.xy + (s - uLoupe.xy) * bend, glass);

  vec2 w = uStop.xy + (seen - uAnchor) / uZoom;
  vec2 dx = dFdx(seen), dy = dFdy(seen);
  float cut = mask(w);
  float stop = (length(w - uStop.xy) - uStop.z) * uZoom;
  float soft = max(fwidth(stop), .001);
  float red = clamp(.5 - stop / soft, 0., 1.) * step(.5, uStop.z) * smoothstep(.85, .95, uPrint);
  float calm = clamp(.5 - (length(s - uLoupe.xy) - uWipe) * uScale, 0., 1.);

  vec3 at_rest = vec3(0.), alarm = vec3(0.);
  if (calm > 0.) at_rest = page(seen, dx, dy, glass, 1., 0.);
  else if (red < 1.) at_rest = page(w, dx / uZoom, dy / uZoom, glass, uCipher, cut);
  if (red > 0. && calm < 1.) alarm = failures(seen, dx, dy, glass);
  vec3 c = calm > 0. ? mix(alarm, at_rest, calm) : mix(at_rest, alarm, red);

  float line = loupe(p, animal, radius) * unit * uScale;
  color = vec4(mix(c, uInk, clamp(.5 - line, 0., 1.) * uShow), 1.);
}`
