---
name: Iris
description: Openly licensed b-roll for a described shot, signed like a terminal concourse.
colors:
  sign-yellow: "#ffcc00"
  sign-black: "#0b0b0b"
  sign-error: "#7a1410"
  frame: "#1a1a1a"
  frame-ink: "#d9d9d4"
  frame-dim: "#a3a39d"
  concourse-ground: "#e4e4e2"
  card: "#ffffff"
  line: "#cfcfcb"
  field-line: "#7d7d77"
  ink: "#0b0b0b"
  muted: "#55554f"
  ok: "#1d6b3a"
  warn: "#8a5300"
  err: "#a3231f"
  concourse-ground-dark: "#151514"
  card-dark: "#212120"
  line-dark: "#353532"
  field-line-dark: "#77776f"
  ink-dark: "#ededea"
  muted-dark: "#a6a69f"
  ok-dark: "#74cf98"
  warn-dark: "#ff9266"
  err-dark: "#ff7f8a"
typography:
  display:
    fontFamily: "Fira Sans, Segoe UI, system-ui, sans-serif"
    fontSize: "88px"
    fontWeight: 700
    lineHeight: 0.9
    letterSpacing: "-0.02em"
    fontFeature: "tnum"
  headline:
    fontFamily: "Fira Sans, Segoe UI, system-ui, sans-serif"
    fontSize: "34px"
    fontWeight: 600
    lineHeight: 1.15
    letterSpacing: "-0.005em"
  title:
    fontFamily: "Fira Sans, Segoe UI, system-ui, sans-serif"
    fontSize: "22px"
    fontWeight: 600
    lineHeight: 1.25
  body:
    fontFamily: "Fira Sans, Segoe UI, system-ui, sans-serif"
    fontSize: "15px"
    fontWeight: 400
    lineHeight: 1.5
    fontFeature: "tnum"
  label:
    fontFamily: "Fira Sans, Segoe UI, system-ui, sans-serif"
    fontSize: "13px"
    fontWeight: 600
    lineHeight: 1.45
  small:
    fontFamily: "Fira Sans, Segoe UI, system-ui, sans-serif"
    fontSize: "13px"
    fontWeight: 400
    lineHeight: 1.45
rounded:
  chip: "3px"
  control: "4px"
  card: "6px"
spacing:
  hair: "4px"
  tight: "8px"
  gap: "16px"
  card: "20px 22px"
  gutter: "32px"
  gutter-phone: "16px"
  section: "40px"
components:
  button-primary:
    backgroundColor: "{colors.ink}"
    textColor: "{colors.card}"
    rounded: "{rounded.control}"
    padding: "0 18px"
    height: "42px"
  button-primary-dark:
    backgroundColor: "{colors.ink-dark}"
    textColor: "{colors.sign-black}"
  button-secondary:
    backgroundColor: "transparent"
    textColor: "{colors.ink}"
    rounded: "{rounded.control}"
    padding: "0 18px"
    height: "42px"
  button-secondary-hover:
    backgroundColor: "{colors.ink}"
    textColor: "{colors.card}"
  button-small:
    typography: "{typography.label}"
    padding: "0 12px"
    height: "34px"
  button-sign:
    backgroundColor: "{colors.sign-black}"
    textColor: "{colors.card}"
    rounded: "{rounded.control}"
    padding: "0 26px"
    height: "58px"
  input:
    backgroundColor: "{colors.card}"
    textColor: "{colors.ink}"
    rounded: "{rounded.control}"
    padding: "0 12px"
    height: "42px"
  input-sign:
    backgroundColor: "{colors.card}"
    textColor: "{colors.sign-black}"
    rounded: "{rounded.control}"
    padding: "14px 16px"
    height: "58px"
  toggle:
    backgroundColor: "transparent"
    textColor: "{colors.ink}"
    rounded: "{rounded.control}"
    padding: "0 16px"
    height: "42px"
  toggle-checked:
    backgroundColor: "{colors.ink}"
    textColor: "{colors.card}"
  card:
    backgroundColor: "{colors.card}"
    rounded: "{rounded.card}"
    padding: "{spacing.card}"
  sign-band:
    backgroundColor: "{colors.sign-yellow}"
    textColor: "{colors.sign-black}"
    typography: "{typography.headline}"
  sign-band-closed:
    backgroundColor: "{colors.frame}"
    textColor: "{colors.sign-yellow}"
  pictogram-inset:
    backgroundColor: "{colors.sign-black}"
    textColor: "{colors.card}"
    rounded: "{rounded.control}"
    size: "84px"
  route-strip:
    backgroundColor: "{colors.frame}"
    textColor: "{colors.frame-ink}"
  route-stop-current:
    backgroundColor: "{colors.sign-yellow}"
    textColor: "{colors.sign-black}"
    padding: "10px 14px"
  state-chip-running:
    backgroundColor: "{colors.sign-yellow}"
    textColor: "{colors.sign-black}"
    typography: "{typography.label}"
    rounded: "{rounded.chip}"
    padding: "2px 8px"
  licence-badge:
    backgroundColor: "transparent"
    textColor: "{colors.ink}"
    rounded: "{rounded.chip}"
    padding: "1px 7px"
  number-tag:
    backgroundColor: "{colors.sign-black}"
    textColor: "{colors.card}"
    padding: "8px 10px"
---

# Design System: Iris

## Overview

**Creative North Star: "The Terminal Concourse"**

A running request is a destination in a terminal. One yellow overhead sign always says where the request is, how far it has got, and what happens next; a black route strip under it lists every stage with ticks and counts; everything below is a quiet concourse of grey ground and plain cards where the editor reviews media. The system is wayfinding signage (the catalog challenger "terminal yellow wayfinding", chosen by the user), fused with the facts Iris actually has: stage, counts, licences, credits.

Density is operational, not decorative. The sign carries one message per line in sentence case, a monumental tabular numeral, and a black arrow inset naming the next step. The concourse follows the operating system's colour scheme: light grey ground with white cards, or graphite ground with charcoal cards for editors working beside a dark NLE in a dim room. Sign colours never change with the theme; only the concourse does.

Motion is nearly absent. The signature interaction is the sign updating in place as polling reloads the page with the new stage. Transitions are 150 ms colour changes on buttons only, and `prefers-reduced-motion` removes them.

**Key Characteristics:**
- One overhead sign per page, always the first thing under the top bar.
- Sign yellow is scarce: sign band, current route stage, running-state chips, dark-mode focus ring, text selection.
- Black square insets carry white line pictograms and arrows.
- Fira Sans throughout, self-hosted; numerals tabular everywhere.
- Flat surfaces, hairline borders, small radii (3, 4, 6 px).
- Media leads each result card; licence and credit sit on the card.

## Colors

Signal yellow and sign black against a neutral, theme-following concourse; status colours are text-only.

### Primary
- **Sign Yellow** (sign-yellow): the overhead sign band, the current stop on the route strip, the running-state chip in the requests table, the top-bar underline for the current page, ticks on done route stops, the dark-mode focus ring, and `::selection`. On a closed (failed or cancelled) sign it becomes the text and rule colour on a black frame.
- **Sign Black** (sign-black): everything printed on the sign (title, numeral, rules), pictogram and arrow insets, number tags on result cards, the top bar.

### Secondary
- **Sign Error Red** (sign-error): validation text inside the yellow sign only, where the concourse error red would fail contrast.

### Neutral
- **Frame** (frame): the route strip, the closed sign, the unavailable banner, and the 6 px rule under the sign. Darkens to sign black in dark mode.
- **Frame Ink / Frame Dim** (frame-ink, frame-dim): route strip text for reached and not-yet-reached stops.
- **Concourse Grey** (concourse-ground / concourse-ground-dark): page ground.
- **Card White / Charcoal** (card / card-dark): cards, result items, fields in light mode.
- **Hairline** (line / line-dark): card borders, table row rules, group dividers.
- **Field Stroke** (field-line / field-line-dark): 1.5 px input and select borders.
- **Ink / Muted** (ink, muted and their dark pairs): text and secondary text. Ink is also the primary button fill and the checked toggle fill.
- **Status** (ok, warn, err and their dark pairs): text colour only, for key-slot states, notes, hints and the licence warning badge. Never a fill.

### Named Rules
**The One Sign Rule.** Sign yellow appears only on the sign band, the current route stop, running-state chips, the dark-mode focus ring and selection. It is never a button, a card, a link colour or a decoration. Its rarity is how the eye finds "where am I".

**The Fixed Sign Rule.** Sign colours (sign-yellow, sign-black, sign-error, frame) are declared once and never redefined in the dark scheme; only the concourse tokens flip.

## Typography

**Display Font:** Fira Sans (with Segoe UI, system-ui, sans-serif)
**Body Font:** Fira Sans, same stack
**Weights shipped:** 400, 500, 600, 700, served only from `/fonts/` (OFL)

**Character:** A transit-signage humanist sans, legible at a distance and compact in tables. One family, ranked by size and weight, never by a second face.

### Hierarchy
- **Display** (700, 88px, 0.9): the monumental count on the sign ("4"), with its unit in a 28px/500 small beside it. 56px on phones.
- **Headline** (600, 34px, 1.15, balanced wrap): the sign title and the form's "What shot do you need?" label. 24px on phones.
- **Title** (600, 22px, 1.25): concourse section headings, with a muted 15px count line on the same baseline. 20px on phones.
- **Body** (400, 15px, 1.5): everything else; 17px for the sign detail line, 18px inside the sign's request box.
- **Label** (600, 13px): table headers, state chips, licence badges (500).
- **Small** (400, 13px, 1.45): notes, source reasons, credit lines on cards.
- **Secondary steps** (set in `style.html`, outside the six roles above): 19px/700 wordmark; 14px for the top-bar key source, route strip, tables, small buttons, field errors, hints and the credits list; 16px group headings (h3) and route icons; 17px sign detail line; 18px request box text and number tags; 20px "Then" next step; 28px numeral unit (22px on phones); 24px sign title on phones; 56px numeral on phones; 48px and 32px pictograms inside the sign insets.

### Named Rules
**The Tabular Rule.** `font-variant-numeric: tabular-nums` is set on the body, so every count, score, duration and time aligns.

**The Sentence Case Rule.** Sentence case everywhere, one message per line; no uppercase labels and no letter-spaced captions.

## Layout

A single centred column, 1320px max, with 32px side gutters (16px at 720px and below). Full-bleed bands stack in a fixed order: black top bar (52px), yellow sign, black route strip, then the concourse with 28px top and 56px bottom padding.

The sign is a four-column grid: pictogram inset, title block, numeral, next-step inset (separated by a 2px sign-black rule). At 1080px the next-step drops under the title; at 720px the numeral and next step take full rows and the pictogram shrinks to 56px. On the form page the request box (textarea plus Find footage button) sits inside the sign beside the pictogram.

The form concourse is two columns (fluid form card, 380px side column for requests and API keys), collapsing to one at 1080px. Result grids are `auto-fill` at a 280px minimum with 16px gaps. Sections are separated by 40px above each title.

Results order is fixed: clips, images, YouTube links, then all credits together at the end under a 2px ink rule. Notes sit near the top as small muted text, not as banners.

The page scrollbar is hidden (`scrollbar-width: none` and `::-webkit-scrollbar` hidden on the root); scrolling remains by wheel, touch and keyboard. Horizontal overflow is clipped on html and body.

At 720px the route strip becomes a two-column grid and wide tables stack into labelled rows (`data-label` captions).

## Elevation & Depth

Flat. There are no drop shadows. Depth is conveyed by band colour (black bar, yellow sign, black strip, grey concourse) and by hairline-bordered cards on the ground. The only `box-shadow` is an inset 3px sign-yellow underline marking the current page in the top bar, which is a rule, not elevation.

### Named Rules
**The Painted Sign Rule.** Surfaces are painted panels, not lifted objects. Separate with colour bands and 1px hairlines; never with shadow.

## Shapes

Square-shouldered and small-radiused: 3px for chips and badges, 4px for buttons, inputs, toggles and pictogram insets, 6px for cards, result items, the empty state and the banner. Borders are structural: 1px hairlines for cards and rows, 1.5px for fields, chips and badges, 2px for buttons, toggles and the sign's request box. The sign carries a 6px frame-coloured bottom rule. Result media is clipped to 16:9 inside the card.

Pictograms are drawn on a 24-unit grid with one stroke weight (2.25, round caps and joins) in `currentColor`, inlined as SVG from one template set: search, licence, score, download, cut, finish, done, failed, cancelled, queued, arrow, arrow-down, copy, link, key, close, expand, chevron-left, chevron-right, upload, doc.

## Components

### Buttons
Solid, square-cornered and plain.
- **Shape:** gently squared (4px), 42px tall, 2px border.
- **Primary:** ink fill, card-coloured text, 600 weight, optional 18px pictogram on the left.
- **Secondary:** transparent with ink border and text; hover fills with ink.
- **Small:** 34px tall, 14px text, used for Download, Cancel and Copy all credits.
- **On the sign:** the Find footage button is a 58px sign-black slab with white text and a trailing arrow; secondary buttons on the sign use sign-black outlines and fill black with yellow text on hover.
- **Disabled:** 45% opacity, not-allowed cursor.

### Chips
- **State chip:** 13px/600, 1.5px currentColor outline, 3px radius. Running states fill sign yellow; failed is err text; cancelled is muted; done is a plain ink outline.
- **Licence badge:** 13px/500 outline in ink; the warning variant uses the warn colour for both border and text. Share-alike is a plain badge.

### Cards / Containers
- **Corner Style:** 6px.
- **Background:** card token on the concourse ground.
- **Shadow Strategy:** none (see Elevation & Depth).
- **Border:** 1px hairline.
- **Internal Padding:** 20px 22px (16px on phones); result items use 12px 14px under the media.
- **Empty state:** 2px dashed hairline, 28px padding, centred muted text.

### Inputs / Fields
- **Style:** 42px tall, 1.5px field-stroke border, 4px radius, field background (white in light, ground in dark).
- **Focus:** a 3px solid outline offset 2px in the focus colour: ink in light mode, sign yellow in dark mode; sign black inside the yellow sign; sign yellow on the black bar and strip.
- **Error:** 14px err text under the field, collapsing to nothing when empty. Inside the sign, sign-error red at 500 weight.
- **Media toggles:** real checkboxes drawn as 118px sign panels with a 2px ink border; checked fills ink and shows a tick pictogram.
- **Checkboxes:** native, 18px, `accent-color` ink.

### Navigation
- **Top bar:** sign black, 52px, bold "Iris" wordmark (19px/700), one link, Find footage, in light grey turning white (white with a 3px sign-yellow underline on the form page). Requests and API keys are not in the bar: they live in the form page's right column. The API-key origin sits right-aligned and hides on phones.
- **Route strip:** frame band, 14px text. Done stops are white with a sign-yellow tick; future stops are frame-dim with no count; the current stop is a sign-yellow cell with sign-black 600 text. Stops are separated by 1px dark rules.

### Overhead Sign (signature)
The page's single status object. Pictogram inset (84px sign-black square, white 48px pictogram), headline title quoting the request, optional detail line, the display numeral with its unit, and a "Then / next step" block with a 56px sign-black arrow inset carrying a yellow arrow. When the next step is on the page (Copy the credits) the block is a link with a down arrow. A failed or cancelled request closes the sign: frame background, yellow text and bottom rule, yellow pictogram inset.

### Result Item
Media first: 16:9 video or image on black, a sign-black number tag (18px/700) in the top-left corner squared to the media, then title (600), muted meta line, licence badges, and a right-aligned small Download button. Image items put a small secondary View button (expand pictogram) before Download, and their thumbnail is a zoom-in link to the same viewer. YouTube items carry a warn-coloured "Can't be downloaded or cut here." line instead.

### Image Viewer
A modal `<dialog>` that fills the window in sign black; the page behind does not scroll. A 60px bar holds the count ("Image 3 of 12", 18px/700) on the left and two 44px buttons on the right: Download (2px white outline, fills white on hover) and Close (white fill, sign-black text, focused on open). The picture is centred with `object-fit: contain`; the thumbnail shows at once and the full file replaces it when loaded. The title (600, white) and meta line (frame ink) sit centred under it. Previous and next are 48 by 64 translucent black panels with chevrons at mid-height on each side (40 by 56 on phones), shown only when there are two or more images. Under 420px the bar buttons show only their pictograms and keep their names for screen readers. Close, Escape, the browser's back button, a tap on the black beside the picture or a swipe down closes it; arrow keys and side swipes step through, wrapping at the ends. No yellow and no motion. While it is open the results page does not reload itself; a pending reload waits until it closes.

### Script Pages
The upload page and each script page use the same sign and route strip as a request. On the upload page the strip is a static "how it works" route (Add a script, Choose topics, Search, Review footage). On a script page it is live: Read the script, Find topics, Choose topics, Search, Review footage, with counts, and the sign is yellow unless the script failed or was cancelled.
- **Upload:** two media-toggle panels choose Upload a file or Paste text; only the chosen one is sent. The file target is a 2px dashed field-stroke box with a 56px sign-black upload inset; once a file is chosen it becomes a 1.5px ink-outlined row with the name, size and Choose another.
- **Topic card:** checkbox, label (17px/600), kind and Illustrative badges, importance dots; description, search terms (13px muted), and "Where in the script" collapsed with its place count. Search and Edit first sit top-right (under the text on phones); Search turns secondary "Search again" once a topic has a search. A ticked card gets an ink border and a 1px ink outline inside it.
- **Run row:** inside the topic, a 4px ground-coloured row per search: up to 2 thumbnails (64 by 36, 3px radius), the state chip, the counts or "Nothing usable", the time, and "Review footage" or "See why" with an arrow. A search with no thumbnail shows a 1.5px dashed placeholder, never a black panel.
- **Search bar:** sticky at the bottom of the window under a 2px ink rule: the ticked count, Search N topics, Search all in a category, and one muted line saying what to do next. On phones the count and hint drop out. Find topics again and Delete script live in a "This script" section at the end of the page.
- **Batch status:** a card with a 40px sign-black inset; the pictogram is sign yellow while the batch runs.

### Credits
A section at the end of results under a 2px ink rule: title with Copy all credits buttons on the right, then a list of 72px bold labels ("Clip 1", "Image 2") beside each credit line, separated by hairlines, then the required source attributions in muted 14px text.

## Do's and Don'ts

### Do:
- **Do** keep exactly one overhead sign per page, directly under the top bar, with the route strip right below it.
- **Do** restrict sign yellow (#ffcc00) to the sign, the current route stop, running-state chips, the dark-mode focus ring and selection.
- **Do** put text on yellow in sign black (#0b0b0b), and error text on yellow in sign-error (#7a1410).
- **Do** draw new pictograms on the 24-unit grid at stroke 2.25 in `currentColor`, inside black square insets on the sign.
- **Do** keep numerals tabular, and make the sign's count the largest type on the page.
- **Do** let the concourse follow `prefers-color-scheme` while sign colours stay fixed.
- **Do** keep notes as small muted text, and keep the results order: clips, images, YouTube links, credits last.
- **Do** keep the page scrollbar hidden while scrolling stays available by wheel, touch and keyboard.
- **Do** serve every asset from the app: fonts only from `/fonts/`, styles and scripts in nonce-tagged blocks.

### Don't:
- **Don't** use inline `style` attributes or external assets; the nonce CSP blocks them.
- **Don't** add drop shadows or lifted cards; separate with bands and hairlines.
- **Don't** use yellow for buttons, links, cards or decoration.
- **Don't** fill with status colours; ok, warn and err are text and outline colours only.
- **Don't** add uppercase or letter-spaced labels above headings.
- **Don't** introduce a second typeface or a system display face.
