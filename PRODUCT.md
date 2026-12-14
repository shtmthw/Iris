# Product

<!-- impeccable:product-schema 1 -->

## Platform

web

## Users

Video editors and producers on Matt's small remote, US-based team. They are partway through an edit and need b-roll clips and stills that match a shot description. They describe the shot, wait while Iris searches and cuts, then review what came back and drop the downloads and credit lines into their editing project. Matt runs the setup and the key server.

## Product Purpose

Iris finds openly licensed video clips and images for a described shot. It searches free sources (Pexels, Pixabay, Wikimedia Commons, NASA, Internet Archive, Europeana, Coverr, Unsplash), filters by an allowlist of licences, scores candidates with an LLM, downloads the best ones and cuts short clips from source videos with `clipcut`. YouTube Creative Commons videos are listed as links only. Success is usable, legally safe footage with a ready credit line in minutes, without the editor hunting across sites.

## Positioning

One request searches many free libraries at once, an LLM judges each candidate against the shot description, and video comes back already cut to clip length. Every result carries a licence badge and credit line, and anything with an unsafe licence never reaches the results.

## Operating Context

- Runs locally on each teammate's machine as a background service, dashboard at http://127.0.0.1:47812 (installers for Windows, macOS, Linux). Files land in `~/Iris`.
- Two pages: the request form with the request list and API-key panel (`/`), and a per-request results page (`/requests/{id}`) that polls every 3 s while the pipeline runs.
- Pipeline stages a request goes through: search, normalise, licence filter, filters, score, select, download, cut (video) or finish (image). Counts per stage are shown on results.
- Used alongside a video editor (NLE): the output is downloaded clips, images and a CREDITS.md to paste.

## Capabilities and Constraints

- Request fields: description (required), search terms (optional, derived if empty), media types (video, images, or both), sources, orientation, min short side per media type, clip length range, clips per source video (1–5), max results per media type (1–50).
- Results: exact clips with video player, licence badge, share-alike flag, duration, label, credit, download; fast-cut previews; source video table with score, outcome and flags; YouTube discovery links; images with dimensions, licence, flags, credit; "copy all credits"; dropped items by reason; cancel while running.
- API-key panel shows slot states (empty, in use, ready, cooling, used up, out of credits, rejected), never key characters.
- Pages use a nonce-based CSP with inline style and script, no `/static` route, no external assets (fonts or scripts from CDNs are not available unless that changes). Standard library Go templates.
- Required attribution lines for Pexels, Coverr, Unsplash and Openverse must stay on the results page.

## Brand Commitments

Name: Iris. No logo. The README banner and the dashboard screenshots are in `docs/images/` (sources and credits in `docs/images/README.md`).

## Evidence on Hand

Real request data exists in `~/Iris` and the repo's `req_*` folders. No testimonials, metrics or user research; do not invent any.

## Product Principles

1. Describe the shot and go: the description is the request; every other setting has a sensible default and stays out of the way.
2. Review is the main job: clips and images are judged by watching and looking, so media leads and metadata supports.
3. Show the pipeline working: a running request always says which stage it is in and what it has found so far.
4. Licence and credit travel with every item; nothing unsafe is shown as usable.
