# Iris dashboard

The pages of the Iris dashboard: a single-page app in TypeScript, React 19 and
[Motion](https://motion.dev), built with Vite. `npm run build` writes it to
`../internal/web/ui/dist`, which the Go binary embeds and serves. That build is
committed, so building Iris needs no Node; rebuild and commit it whenever
something here changes (CI checks that they match, and `scripts/release.sh`
refuses a stale one).

```sh
npm ci
npm run dev        # http://localhost:5173, with /api, /files and /keys sent to Iris
npm run build      # typecheck, then write ../internal/web/ui/dist
```

`npm run dev` needs Iris running (`iris serve`, default `127.0.0.1:8787`;
set `IRIS_DEV_URL` for another address). The dev server sends Iris's own Origin
on what it passes on, since Iris refuses a POST from any other origin.

## How it fits together

- Every page is also a server route (`/`, `/requests/{id}`, `/scripts`,
  `/scripts/{id}`, `/leads`, `/leads/runs/{id}`, `/leads/niches/{id}`). The
  server answers each with `index.html`; `src/router.tsx` picks the page.
- A page reads its data from `/api/ui/...`, the same data the classic template
  gets (`src/types.ts`), and polls it while work runs (`usePage` in
  `src/lib.ts`). Actions use the existing JSON API.
- The page CSP allows scripts, styles and fonts only as files from Iris, so
  nothing may be inlined (`vite.config.ts` sets `assetsInlineLimit: 0`).
  Styles set from script (React's `style`, Motion) are fine.
- Motion respects the system's reduce-motion setting (`MotionConfig` in
  `src/App.tsx`, and a CSS media query for the rest).
- Links read from sources, channels or YouTube go through `safeHref`
  (http and https only); media and downloads through `ownFile` (`/files/` only).

## Design

Light and dark themes (the system's by default; the round button switches),
Inter for text and one handwritten Caveat accent per page. Fonts are bundled
files under the SIL Open Font License (`licenses/`).
