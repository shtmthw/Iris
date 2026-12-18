# README images

Screenshots of the Iris dashboard, used by the READMEs. The dashboard shots were taken on 2026-12-18 from Iris v0.7.0 (the React dashboard), on the hosted instance, from a request that searched Pixabay and Coverr (see [Media credits](#media-credits)). Nothing in them shows a key, a secret path or a team member's request.

| File | Shows |
|---|---|
| `banner.png` | The README banner |
| `results-light.webp`, `results-dark.webp` | A finished request (`/requests/<id>`): clip count, stage line and the first clips |
| `form-light.webp`, `form-dark.webp` | The request form (`/`), with the request list and the API-key panel |
| `progress-light.webp`, `progress-dark.webp` | The stage line of a request, from search to finish |
| `clips-light.webp`, `clips-dark.webp` | The clip grid, each clip with its licence badge and Download |
| `credits-light.webp`, `credits-dark.webp` | The credits section with "Copy all credits" |
| `script-new-light.webp`, `script-new-dark.webp` | The From a script page (`/scripts`): route, upload box and script list |
| `phone-form.webp`, `phone-results.webp` | The form (dark) and a results page (light) at phone width |

The `-light` and `-dark` pairs are shown through `<picture>`, so GitHub picks the one matching the reader's theme.

## Making them again

1. Open the dashboard in a browser 1440 px wide (500 px for the phone shots) and wait for each page's fade-in and counters to finish.
2. Capture the viewport, then switch the theme with the moon/sun button and capture again. Scroll with Page Down for the clip grid, and bring "Dropped items" into view for the credits shot.
3. Trim the scrollbar off the right edge, crop the progress and credits shots to their section, and save as WebP at quality 90.

Pick a request whose media is free to reproduce, keep the API-key panel's token line and anything private out of frame, and update the credits below. `src/banner.html` renders the banner (screenshot `#banner`); `src/frame.html` is the older framing page for the classic dashboard.

## Media credits

These are the credit lines Iris wrote for the media that appears in the screenshots.

**Seabird request** ("bird flying over sea": `results-*`, `clips-*`, `credits-*`)

- "seagull, bird, flock, flight" by Engin_Akyurt, via Pixabay (https://pixabay.com/videos/id-241011/). Licence: Pixabay Content License (https://pixabay.com/service/terms/). Trimmed: 00:00.000 to 00:10.000 and 00:20.000 to 00:30.000.
- "seagull, bird, flight, flying" by Engin_Akyurt, via Pixabay (https://pixabay.com/videos/id-95182/). Licence: Pixabay Content License. Trimmed: 00:00.000 to 00:10.000 and 00:40.000 to 00:55.000.
- "seagull, gull, seabird, bird" by Engin_Akyurt, via Pixabay (https://pixabay.com/videos/id-95481/). Licence: Pixabay Content License. Trimmed: 00:03.000 to 00:15.000 and 00:30.000 to 00:45.000.
