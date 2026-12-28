# Page Theme — Nord-Inspired Design System

Lessons and references render inside an iframe within the Pharos dashboard. They must match the dashboard's Nord-inspired palette so they feel integral to the app, not embedded.

The dashboard controls theme via `data-theme` attribute on `<html>` — light or dark. The server injects `pharos-theme.js` into every page before `</head>`: it sets `data-theme` before first paint and keeps the iframe in sync when the user toggles.

---

## Architecture

| Concern | Mechanism |
|---|---|
| Palette | CSS custom properties on `:root` / `[data-theme="dark"]` |
| Theme sync | injected `pharos-theme.js` — sets `data-theme` before first paint (FOUC-safe) and applies dashboard toggles live |
| Shared styles | `assets/style.css`, injected by the server into lessons and references (variables, typography, layout, and component classes — quiz `.q`, `.callout`, `.source-box`) |
| Quiz interactivity | embedded `pharos-quiz.js`, injected when `.q` elements are detected |
| Font delivery | Inter injected by the server (`/vendor/inter/inter.css` companion + pinned variable woff2 from @fontsource-variable/inter 5.3.0) |
| Copy code | add `data-copy` to a `<pre>` block — the server detects it and auto-injects the copy-button logic (no script tag needed) |

---

## Nord Palette (CSS Variables)

These are the shared variables every HTML page must use — never hardcoded color values.

### Light mode (`:root`)

| Variable | Nord | Usage |
|---|---|---|
| `--slate-900` | `#2e3440` | Headings |
| `--slate-800` | `#3b4252` | Strong emphasis |
| `--slate-700` | `#4c566a` | Body text |
| `--slate-500` | `#6b7689` | Muted / secondary text |
| `--slate-400` | `#8891a0` | Metadata / captions |
| `--slate-200` | `#e5e9f0` | Borders / dividers |
| `--slate-100` | `#eceff4` | Code / blockquote bg |
| `--slate-50` | `#f8fafc` | Subtle highlight |
| `--white` | `#ffffff` | Page background |
| `--blue-700` | `#5e81ac` | Links / accent |
| `--emerald-600` | `#4a7a2e` | Success / correct |
| `--emerald-100` | `#e6f0e6` | Success background |
| `--red-600` | `#bf4e5a` | Error / incorrect |
| `--red-100` | `#fce4e4` | Error background |
| `--amber-600` | `#d08770` | Warning / attention |

### Dark mode (`[data-theme="dark"]`)

Reverse the luminance: backgrounds become dark, text becomes light, keeping Nord's overall contrast ratio.

| Variable | Nord | Usage |
|---|---|---|
| `--slate-900` | `#eceff4` | Headings |
| `--slate-800` | `#d8dee9` | Strong emphasis |
| `--slate-700` | `#aebbcf` | Body text |
| `--slate-500` | `#94adcb` | Muted / secondary text |
| `--slate-400` | `#81a1c1` | Metadata / captions |
| `--slate-200` | `#434c5e` | Borders / dividers |
| `--slate-100` | `#353b4a` | Code / blockquote bg |
| `--slate-50` | `#2e3440` | Subtle background |
| `--white` | `#3b4252` | Page background |
| `--blue-700` | `#81a1c1` | Links / accent |
| `--emerald-600` | `#95c088` | Success / correct |
| `--emerald-100` | `#2e3440` | Success background |
| `--red-600` | `#e8a0a0` | Error / incorrect |
| `--red-100` | `#4c566a` | Error background |
| `--amber-600` | `#d08770` | Warning / attention |

---

## Page Skeleton

Pages are **semantic HTML only — the server owns the chrome**. Before `</head>` it injects the shared stylesheet (lessons and references), theme sync, and — when a marker triggers it — the quiz binder, glossary tooltips, copy buttons, and library stacks. Hand-written `<script>` or stylesheet `<link>` tags for any of this duplicate server-owned behavior; the only script a page ever carries is a vega JSON spec (content, not wiring).

Every HTML page — lessons and references alike — is:

```html
<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8">
<meta name="viewport" content="width=device-width, initial-scale=1.0">
<title>Page Title</title>
</head>
<body>

<div class="container">

  <!-- lesson content: semantic markup + markers -->

</div>

</body>
</html>
```

Key rules:
- **No scripts, no stylesheet links** — everything behavioral is injected; a full document with `</head>` is required for injection to land. Exception: question stimuli get no stylesheet injection — link `assets/style.css` yourself when the stimulus uses component styles ([QUESTION-FORMAT.md](QUESTION-FORMAT.md))
- **No `data-theme` on `<html>`** — the injected theme script sets it
- **Asset paths are root-relative** — no `../`; see [references/pharos-cli.md](references/pharos-cli.md#links-inside-lesson-html-iframe-escape) for why

---

## Libraries

The server detects which **library markers** a page uses from the conventions
below and loads the libraries itself. Author semantic content with the right
marker; the server wires everything else. The content-kind → marker dispatch
table is canonical in [SKILL.md](SKILL.md#library-markers); this section holds
the per-library detail.

**If a chart, diagram, 3D structure, or highlighter doesn't render**, the
vendor cache is likely missing that library — run `pharos vendor sync` while
online and reload.

Chart specs, worked examples, and chart-type selection:
[references/chart.md](references/chart.md).

### Mermaid

For flowcharts, sequence diagrams, mindmaps, and other structure diagrams in
lessons — relationships between things, not quantities. Data comparisons
belong in a vega chart. Put each diagram in a `<div class="mermaid">` with
the diagram text inside — the server loads and themes mermaid for any page
containing one.

Container background styles (rounded, padded, dark/light swap) are seeded in
`assets/style.css`. Diagrams cap at `max-height: 65vh`; the expand button
opens them full-size for readable detail.

### 3Dmol.js

Use 3Dmol.js for rotatable 3D protein and molecule structures. Add a container
with the `viewer_3Dmoljs` class and an explicit height and width. The server
detects it and loads 3Dmol.js from the vendor cache:

```html
<div class="viewer_3Dmoljs"
     style="height: 420px; width: 100%; position: relative;"
     data-pdb="1CRN"
     data-backgroundalpha="0"
     data-style="cartoon"></div>
```

`data-pdb` loads a structure from RCSB. This requires network access. For
local data, set `data-href` to a workspace asset path such as
`assets/1crn.pdb`. Set `data-type="pdb"`. Use `data-style` with
`cartoon`, `stick`, `sphere`, `line`, or `surface`. The example uses a
transparent background so the page theme shows through. Set
`data-backgroundcolor` only when the viewer needs its own background.

### Highlight.js

For syntax highlighting in code blocks. Mark the language explicitly:
`<pre><code class="language-js">`. The server loads highlight.js only when at
least one `language-*` block is present — a page with no marker gets no
highlighter at all. Inside a marked page, unmarked blocks fall back to
highlight.js auto-detection.

### KaTeX math rendering

For mathematical notation (equations, formulas, proofs) in lessons. Write
math with the delimiters below in body text; the server loads KaTeX when it
sees them.

**Delimiters**:

| Syntax | Mode | Example |
|--------|------|---------|
| `$...$` | inline | The energy $E = mc^2$ is famous. |
| `$$...$$` | display | `$$\int_0^\infty e^{-x^2}\,dx = \frac{\sqrt\pi}{2}$$` |
| `\(...\)` | inline | `\(\alpha + \beta\)` |
| `\[...\]` | display | `\[\sum_{n=1}^{\infty} \frac{1}{n^2}\]` |

> **Theming:** KaTeX renders semantic HTML/CSS whose `.katex` root inherits `color` from the container. Fraction bars, radicals, and `\vec` arrows all use `currentColor`. No JS retint needed on theme toggle. Explicit `\color{...}` / `\textcolor{...}` in LaTeX stays fixed across themes by design.

### Vega-Lite charts

For **charts** — quantitative data on axes (bar, line, scatter, histogram, area). Not for diagrams (use the mermaid marker) or equations (katex). The server loads the charting stack for any page that uses the `data-vega` marker.

**Marker convention — pure JSON, zero JS.** Write the chart spec as a JSON object inside a `<script type="application/json" id="my-chart">` tag, then place a `<div class="chart" data-vega="my-chart"></div>` where the chart should appear. The companion auto-discovers the pair, renders via `vegaEmbed` with Nord theming, and re-renders on theme toggle:

```html
<div class="chart" data-vega="accuracy-chart"></div>
<script type="application/json" id="accuracy-chart">
{
  "$schema": "https://vega.github.io/schema/vega-lite/v6.json",
  "width": "container", "height": 220,
  "mark": { "type": "bar", "cornerRadiusEnd": 4, "tooltip": true },
  "encoding": {
    "x": { "field": "topic", "type": "nominal", "title": null },
    "y": { "field": "score", "type": "quantitative", "scale": { "domain": [0, 100] } }
  },
  "data": { "values": [
    { "topic": "Algebra", "score": 86 },
    { "topic": "Calculus", "score": 64 }
  ] }
}
</script>
```

See [references/chart.md](references/chart.md) for the chart authoring recipe — chart-type selection, data limits, and worked specs.

> **Theming:** `vega-theme.js` injects the Nord palette via `vegaEmbed`'s `config` option, read fresh from `data-theme` at each render. Theme switching triggers a clean re-render from the JSON spec — no cached-SVG retint (unlike mermaid, whose colours are baked into per-diagram `<style>`). The spec never needs colour values; they come from the config.

---

## Component Patterns (lessons only — design free)

These are the functional building blocks for interactive lessons. References typically don't need them — they're cheat sheets, not interactive content. Quiz, callout, and source-box styles are pre-seeded in `assets/style.css` — use the classes as shown below, no extra CSS needed.

### Quiz

An inline knowledge check. Structure: a container `.q` with `data-answer` attribute, a question `<p>`, an `.options` wrapper of `<button>` options, and an `.fb` feedback element. On click: disable all buttons, compare clicked text to `data-answer`, mark correct/incorrect, show feedback text.

```html
<div class="q" data-answer="Bar chart">
  <p>Which chart compares quarterly revenue across 4 regions?</p>
  <div class="options">
    <button>Bar chart</button>
    <button>Scatter plot</button>
    <button>Pie chart</button>
  </div>
  <div class="fb"></div>
</div>
```

**Styles are seeded in `assets/style.css`** — `.q`, `.q p`, `.q .options`, `.q button` (incl. `.correct`/`.incorrect`/`:disabled`), and `.q .fb`. Do not author a separate `quiz.css` or per-page `<style>` for the quiz; the question `<p>` goes *inside* `.q`, and buttons go inside `.options`. The binder is injected by the server when it detects `.q` elements — the page ships no JavaScript.

The `.fb` element is hidden by default via `.fb:empty{display:none}` in `style.css` — it only reserves space once text is set on click.

### Callout

A key takeaway or insight. Visually distinct from body paragraphs — uses accent border/background to draw attention. Start with a bold label to signal intent:

```html
<div class="callout">
<strong>Key rule:</strong> Lines imply continuity. Only use a line chart when the x-axis is truly ordered.
</div>
```

### Source box

A recommendation for further reading. Subtle background, distinguishes it from callout. Contains a link:

```html
<div class="source-box">
<strong>Primary resource:</strong> <a href="https://example.com" target="_blank" rel="noopener noreferrer">Example Gallery</a> — browse real specs.
</div>
```

### Tables

Standard data tables with bordered rows, left-aligned headers, muted dividers.

### Diagrams

Interactive diagrams rendered with Mermaid. Wrap diagram text in a `<div class="mermaid">`:

```html
<div class="mermaid">
flowchart TD
  A[Start] --> B{Decision}
  B -->|Yes| C[Result]
  B -->|No| D[Alternate]
</div>
```

`mermaid-theme.js` already sets `fontFamily: 'Inter, sans-serif'` in both light and dark palettes — no extra `themeVariables` needed for font matching.

### Buttons

Used for quiz options and any clickable action. Rounded, filled, hover feedback.

---

## Layout

- `.container` — centered, max-width matches the dashboard's reading column (~56rem), padded
- HTML pages are self-contained — no prev/next nav, the dashboard sidebar handles sequencing
- Content is single-column, stacked vertically

---

## Contextual Links (Iframe Escape)

Links that navigate outside the page (to any dashboard page) must use `target="_top"` with an absolute route. See [references/pharos-cli.md](references/pharos-cli.md) for the complete route table — never guess a URL pattern. Relative links like `../lesson/0002.html` load inside the iframe and lose the dashboard chrome.

---

## Glossary Tooltips

When the workspace has glossary terms, wrap each occurrence of a term in page prose with a `<span class="glossary-term" data-term="TermName">TermName</span>` so the reader gets a hoverable definition preview. This applies to both lessons and references — any HTML page that uses workspace terminology.

**Convention:**

```html
The <span class="glossary-term" data-term="Hypertrophy">Hypertrophy</span>
response drives muscle growth.
```

**Tooltip CSS + JS** — the CSS is seeded in `assets/style.css` at workspace creation. The JS is auto-injected by the server when it detects `glossary-term` classes in the HTML — no manual script tag needed. Just wrap terms with `<span class="glossary-term" data-term="...">` and the server handles the rest.

**Don't wrap every occurrence.** Use judgement: wrap the first occurrence in a section, or where re-reading the definition aids understanding. Over-wrapping makes text noisy and trains readers to ignore tooltips.

---

## Copy Code

Copy buttons are **opt-in per block**: add `data-copy` to a `<pre>` and the server auto-injects the copy-button logic for that page (blocks without it get nothing).

```html
<pre data-copy><code class="language-sql">SELECT * FROM customers;</code></pre>
```

Blocks where typing builds storage strength — skill-phase exercise code — simply omit `data-copy` to preserve desirable difficulty:
```html
<pre><code class="language-go">...</code></pre>
```

---

## Principles

1. **Everything uses CSS variables**, never hardcoded hex values
2. **Dark mode is free** — switching `data-theme` toggles all variable values; using variables makes it work automatically
3. **No dashboard chrome in pages** — the dashboard owns navigation
4. **Reusable components live in `assets/`** — extract shared CSS with `pharos asset create`
5. **Theme and behavior are server-owned** — pages and assets never contain FOUC prevention, postMessage listeners, or quiz binding; `assets/style.css` stays purely presentational
