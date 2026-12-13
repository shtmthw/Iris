---
version: 1
slug: "iris-internal-web-templates-form-html"
primary_target: "iris/internal/web/templates/form.html"
related_targets: ["iris/internal/web/templates/results.html","iris/internal/web/templates/style.html"]
---

## Scope

Iris dashboard: form page (`/`, form.html) and results page (`/requests/{id}`, results.html), shared tokens in style.html. Visitor mode: Operate. Audience: video editors and producers on Matt's team, beside a dark NLE, often in a dim room. Job: describe a shot fast, watch the pipeline run, review clips and images, download them with credits. Constraints: nonce CSP with inline style and script, fonts from the `/fonts/` route only, no external assets, every existing field, count, note, credit and attribution line stays.

## Direction contract

THESIS: A running request is a destination in a terminal. One yellow overhead sign always says where the request is and what happens next; everything else is a quiet concourse. Refuses the category's admin-card dashboard with a stepper and a grey form.

OWN-WORLD: Sign yellow #FFCC00 used only on the overhead sign, the current stage on the route strip, and focus rings. Sign black panels and square black insets carrying white line pictograms and arrows. Concourse: light grey ground with white cards (light) or graphite ground with charcoal cards (OS dark). Fira Sans, sentence case, one message per line, numerals monumental and tabular.

STORY: The editor sees the sign, knows the stage and the count, types the next shot in one box, and downloads ranked clips whose licence and credit sit on each card.

FIRST VIEWPORT: Black top bar (Iris, Find footage, API keys status; Requests and API keys live in the form page's right column, so the bar does not repeat them, per the user 2026-12-14). Form page: sign band reads "What shot do you need?" with the description box and Find footage arrow button inside the sign; route strip lists the last request's state; below, settings in a collapsible line, sources, requests table, key panel. Results page: sign band with stage pictogram, "Cutting clips for 'rainy days'", monumental "4 of 5", and a black arrow inset naming the next step; route strip with ticks for done stages and the current stage in yellow; ranked clip cards with a black number tag, licence badge, credit and Download.

FORM: Wayfinding sign system (catalog challenger, chosen by the user), fused with Iris facts; ordered position: dealt challenger 1. seed:69d9003991abf339. Signature interaction: the sign updates in place as polling reloads the page with the new stage. Motion grammar: none beyond 150 ms state transitions; reduced motion honoured.

FINISH: unreviewed and undocumented is unfinished; this build ends with the finish review, the verdict, DESIGN.md, and every shipping raster carrying its provenance
