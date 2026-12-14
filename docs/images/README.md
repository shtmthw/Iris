# README images

Screenshots of the Iris dashboard, used by the READMEs. Most were taken on 2026-12-14 from Iris v0.4.0; the `script-*` shots were taken on 2026-12-15 from v0.5.0. All were taken running with its own clean data folders, so no real team requests appear in them. The demo requests searched only NASA and DVIDS, so every photo and video frame in them is NASA media (see [Media credits](#media-credits)).

| File | Shows |
|---|---|
| `banner.png` | The README banner, drawn in the dashboard's own sign style |
| `form-light.webp`, `form-dark.webp` | The request form (`/`), with the request list and the API-key panel |
| `progress-light.webp`, `progress-dark.webp` | A running request at the cut stage |
| `results-light.webp`, `results-dark.webp` | A finished request: cut clips and images, each with its licence badge |
| `images-light.webp`, `images-dark.webp` | The image grid with View and Download |
| `viewer.webp` | The full-window image viewer |
| `credits-light.webp`, `credits-dark.webp` | The credits section with "Copy all credits" |
| `script-new-light.webp`, `script-new-dark.webp` | The From a script page (`/scripts`): upload box and script list |
| `script-topics-light.webp`, `script-topics-dark.webp` | A script's topics, the first searched, with footage thumbnails |
| `phone-form.webp`, `phone-results.webp` | The form and a results page at phone width (390 px) |

The `-light` and `-dark` pairs are shown through `<picture>`, so GitHub picks the one matching the reader's theme.

## Making them again

1. Start Iris with a config whose `input_root`, `output_root` and `data_root` point at empty folders, so the request list holds only the demo requests.
2. Capture each page with a browser at 1280 px wide and a device scale factor of 2 (390 px and 3 for the phone shots).
3. Open `src/frame.html?img=SHOT.png&url=127.0.0.1:47812/PATH` (add `&w=390&phone=1` for a phone shot) and screenshot `#stage` with a transparent background. `src/banner.html` renders the banner the same way (screenshot `#banner`). Both pages load the dashboard's Fira Sans from `iris/internal/web/fonts`, so serve them from the repo root, for example `python3 -m http.server`.
4. Resize to 1800 px wide (720 px for phone shots) and save as WebP at quality 90.

Pick requests whose sources are public domain or otherwise free to reproduce, and update the credits below.

## Media credits

These are the credit lines Iris wrote for the media that appears in the screenshots.

**Spacewalk request** (`results-*`, `phone-results`)

- "Celebrating 20 Years of International Space Station Spacewalks" by NASA, via NASA (https://images.nasa.gov/details/jsc2021m000187_Celebrating_20_Years_of_Space_Station_Spacewalks). Licence: NASA Images and Media Guidelines (https://www.nasa.gov/nasa-brand-center/images-and-media/). Trimmed: 02:15.235 to 02:23.877.
- "ASTRONAUTS PREPARE STATION FOR SOLAR ARRAY UPGRADES" by NASA, via NASA (https://images.nasa.gov/details/jsc2023m000113-U.S._Spacewalk_86_Animation_April_28_2023). Licence: NASA Images and Media Guidelines. Trimmed: 02:12.000 to 02:24.000.
- "NASA astronaut Chris Williams smiles at the camera during a spacewalk" by NASA, via NASA (https://images.nasa.gov/details/iss074e0402922). Licence: NASA Images and Media Guidelines.
- "iss064e027903" by NASA, via NASA (https://images.nasa.gov/details/iss064e027903). Licence: NASA Images and Media Guidelines.
- "iss066e173933" by NASA, via NASA (https://images.nasa.gov/details/iss066e173933). Licence: NASA Images and Media Guidelines.
- "iss064e042059" by NASA, via NASA (https://images.nasa.gov/details/iss064e042059). Licence: NASA Images and Media Guidelines.

**Launch request** (`images-*`, `viewer`, `credits-*`)

- "Space Shuttle Columbia OV (101) launching from pad 39A begining STS-2" by NASA, via NASA (https://images.nasa.gov/details/S81-39551). Licence: NASA Images and Media Guidelines (https://www.nasa.gov/nasa-brand-center/images-and-media/).
- "Roman Space Telescope Broadcast Launch VAB Roof" by NASA/Kim Shiflett, via NASA (https://images.nasa.gov/details/KSC-20260830-PH-KLS01_0148, `_0121`, `_0138`). Licence: NASA Images and Media Guidelines.

**Script demo** (`script-*`): the script is a short made-up voiceover ("Orbit, episode 1") written for the screenshot. The visible thumbnails come from its rocket-launch topic. The first line below is corrected by hand: Iris cut the title short and wrote the creator as `NASA\ Tony Gray`.

- "Delta II rocket carrying NASA's Dawn spacecraft launches from Pad 17-B" by NASA/Tony Gray, via NASA (https://images.nasa.gov/details/KSC-07PD-2590). Licence: NASA Images and Media Guidelines (https://www.nasa.gov/nasa-brand-center/images-and-media/).
- "KSC-07pd2592", "KSC-07pd2591", "KSC-07pd2590", "KSC-07pd2589" by NASA, via NASA (https://images.nasa.gov/details/KSC-07pd2592 and the neighbouring ids). Licence: NASA Images and Media Guidelines.

NASA media is generally not subject to copyright in the United States. Its use here does not imply NASA endorsement of Iris.
