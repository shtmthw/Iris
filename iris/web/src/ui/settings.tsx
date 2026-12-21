import { motion } from 'motion/react'
import { useId } from 'react'
import type { FieldErrors } from '../lib'
import type { Defaults, MediaType, Settings, SourceRow } from '../types'
import { Icon } from './icons'

// The search settings shared by the request form and a script's page:
// media and counts, sources, orientation, sizes and clip length.

export interface SettingsState {
  video: boolean
  image: boolean
  maxVideo: number
  maxImage: number
  picked: Record<string, boolean> // the editor's ticks; a source that can't serve the media shows unticked
  orientation: string
  minVideo: number
  minImage: number
  clipMin: number
  clipMax: number
  clipsPer: number
}

export function defaultSettings(d: Defaults, sources: SourceRow[] | null): SettingsState {
  const picked: Record<string, boolean> = {}
  for (const s of sources ?? []) picked[s.Name] = s.Enabled
  return {
    video: true,
    image: false,
    maxVideo: d.MaxResults.video ?? 10,
    maxImage: d.MaxResults.image ?? 20,
    picked,
    orientation: d.Orientation || 'any',
    minVideo: d.MinShortSide.video ?? 720,
    minImage: d.MinShortSide.image ?? 1280,
    clipMin: d.ClipLength.min,
    clipMax: d.ClipLength.max,
    clipsPer: d.ClipsPerAsset,
  }
}

/** usable says whether a source can be ticked for the chosen media. */
export function usable(s: SourceRow, st: SettingsState): boolean {
  return s.Enabled && ((st.video && s.Video) || (st.image && s.Image))
}

export function mediaOf(st: SettingsState): MediaType[] {
  return [...(st.video ? ['video' as const] : []), ...(st.image ? ['image' as const] : [])]
}

/** toSettings is the API's settings object for the current choices. */
export function toSettings(st: SettingsState, sources: SourceRow[] | null): Settings {
  const mts = mediaOf(st)
  const out: Settings = {
    media_types: mts,
    sources: (sources ?? []).filter((s) => usable(s, st) && st.picked[s.Name]).map((s) => s.Name),
    orientation: st.orientation,
    min_short_side: {},
    max_results: {},
  }
  if (st.video) {
    out.min_short_side.video = st.minVideo
    out.max_results.video = st.maxVideo
    out.clip_length = { min: st.clipMin, max: st.clipMax }
    out.clips_per_asset = st.clipsPer
  }
  if (st.image) {
    out.min_short_side.image = st.minImage
    out.max_results.image = st.maxImage
  }
  return out
}

/** fromSettings restores stored settings over the defaults. */
export function fromSettings(base: SettingsState, s: Partial<Settings> | null): SettingsState {
  if (!s) return base
  const st = { ...base, picked: { ...base.picked } }
  if (s.media_types) {
    st.video = s.media_types.includes('video')
    st.image = s.media_types.includes('image')
  }
  if (s.sources) for (const k of Object.keys(st.picked)) st.picked[k] = st.picked[k] && s.sources.includes(k)
  if (s.orientation) st.orientation = s.orientation
  const n = (x: unknown, d: number) => (typeof x === 'number' && Number.isFinite(x) ? x : d)
  st.minVideo = n(s.min_short_side?.video, st.minVideo)
  st.minImage = n(s.min_short_side?.image, st.minImage)
  st.maxVideo = n(s.max_results?.video, st.maxVideo)
  st.maxImage = n(s.max_results?.image, st.maxImage)
  st.clipMin = n(s.clip_length?.min, st.clipMin)
  st.clipMax = n(s.clip_length?.max, st.clipMax)
  st.clipsPer = n(s.clips_per_asset, st.clipsPer)
  return st
}

const orientations = [
  ['any', 'Any'],
  ['landscape', 'Landscape'],
  ['portrait', 'Portrait'],
  ['square', 'Square'],
]

/** summary is the closed panel's one line: what a search will do. */
export function summary(st: SettingsState, terms = ''): string {
  const parts: string[] = []
  if (terms.trim()) parts.push(`terms “${terms.trim()}”`)
  parts.push(st.orientation === 'any' ? 'any orientation' : st.orientation)
  if (st.video) parts.push(`clips ${st.clipMin}–${st.clipMax} s`, `${st.clipsPer} per video`)
  if (st.image) parts.push(`images ${st.minImage} px and up`)
  return parts.join(' · ')
}

export function Stepper({ value, onChange, label, disabled, min = 1, max = 50 }: { value: number; onChange: (n: number) => void; label: string; disabled?: boolean; min?: number; max?: number }) {
  const clamp = (n: number) => Math.min(max, Math.max(min, Math.round(n)))
  return (
    <span className="stepper">
      <motion.button type="button" whileTap={{ scale: 0.85 }} aria-label={`Fewer ${label}`} disabled={disabled || value <= min} onClick={() => onChange(clamp(value - 1))}>
        −
      </motion.button>
      <input
        type="number"
        inputMode="numeric"
        min={min}
        max={max}
        aria-label={`Number of ${label}`}
        value={Number.isFinite(value) ? value : ''}
        disabled={disabled}
        onChange={(e) => onChange(e.target.value === '' ? NaN : Number(e.target.value))}
        onBlur={() => onChange(Number.isFinite(value) ? clamp(value) : min)}
      />
      <motion.button type="button" whileTap={{ scale: 0.85 }} aria-label={`More ${label}`} disabled={disabled || value >= max} onClick={() => onChange(clamp(value + 1))}>
        +
      </motion.button>
    </span>
  )
}

export function MediaRows({ st, set, per = '', errors }: { st: SettingsState; set: (s: SettingsState) => void; per?: string; errors: FieldErrors }) {
  return (
    <div role="group" aria-label="Media" className="group">
      <span className="label">Media</span>
      <div className={'mrow' + (st.video ? '' : ' off')}>
        <label className="tog">
          <input type="checkbox" checked={st.video} onChange={(e) => set({ ...st, video: e.target.checked })} aria-describedby="err-media_types" />
          <span>
            <Icon name="done" />
            Video
          </span>
        </label>
        <span className="count">
          <span className="muted">up to</span>
          <Stepper value={st.maxVideo} onChange={(n) => set({ ...st, maxVideo: n })} label="videos" disabled={!st.video} />
          <span className="muted">videos{per}</span>
        </span>
      </div>
      <div className={'mrow' + (st.image ? '' : ' off')}>
        <label className="tog">
          <input type="checkbox" checked={st.image} onChange={(e) => set({ ...st, image: e.target.checked })} />
          <span>
            <Icon name="done" />
            Images
          </span>
        </label>
        <span className="count">
          <span className="muted">up to</span>
          <Stepper value={st.maxImage} onChange={(n) => set({ ...st, maxImage: n })} label="images" disabled={!st.image} />
          <span className="muted">images{per}</span>
        </span>
      </div>
      <p className="err" id="err-media_types" role="alert">
        {errors.media_types}
      </p>
      <p className="err">{errors.max_results}</p>
    </div>
  )
}

export function SourceList({ st, set, sources, errors }: { st: SettingsState; set: (s: SettingsState) => void; sources: SourceRow[] | null; errors: FieldErrors }) {
  const id = useId()
  const rows = [...(sources ?? [])].sort((a, b) => Number(b.Enabled) - Number(a.Enabled))
  const pixabay = sources?.find((s) => s.Name === 'pixabay')
  const showPixabay = st.image && pixabay && usable(pixabay, st) && st.picked.pixabay
  return (
    <div role="group" aria-labelledby={id} className="group">
      <span className="label" id={id}>
        Sources
      </span>
      <div className="sources">
        {rows.map((s) => {
          const ok = usable(s, st)
          const why = !s.Enabled ? s.Reason : ok ? '' : st.image && !s.Image ? 'has no images' : 'not for this media type'
          return (
            <div key={s.Name} className={'check' + (ok ? '' : ' off')}>
              <input type="checkbox" id={`${id}-${s.Name}`} checked={ok && !!st.picked[s.Name]} disabled={!ok} onChange={(e) => set({ ...st, picked: { ...st.picked, [s.Name]: e.target.checked } })} />
              <label htmlFor={`${id}-${s.Name}`}>
                {s.Display}
                {why && <span className="why">{why}</span>}
              </label>
            </div>
          )
        })}
      </div>
      {showPixabay && (
        <p className="hint" style={{ marginTop: 8 }}>
          Pixabay images come at most 1280 px on the long side, so with the default 1280 px minimum short side only square Pixabay images get through. Lower the image minimum to include them.
        </p>
      )}
      <p className="err" role="alert">
        {errors.sources}
      </p>
      <p className="err">{errors.include_discovery}</p>
    </div>
  )
}

export function SizeFields({ st, set, errors }: { st: SettingsState; set: (s: SettingsState) => void; errors: FieldErrors }) {
  const id = useId()
  const num = (v: string) => (v === '' ? NaN : Number(v))
  return (
    <>
      <div className="row">
        <div className="field">
          <label htmlFor={id + 'o'}>Orientation</label>
          <select id={id + 'o'} className="input" value={st.orientation} onChange={(e) => set({ ...st, orientation: e.target.value })} aria-invalid={!!errors.orientation || undefined}>
            {orientations.map(([v, l]) => (
              <option key={v} value={v}>
                {l}
              </option>
            ))}
          </select>
          <p className="err">{errors.orientation}</p>
        </div>
        <div className="field">
          <label htmlFor={id + 'mv'}>Video minimum short side (px)</label>
          <input id={id + 'mv'} className="input" type="number" min={0} value={Number.isFinite(st.minVideo) ? st.minVideo : ''} onChange={(e) => set({ ...st, minVideo: num(e.target.value) })} aria-invalid={!!errors.min_short_side || undefined} />
        </div>
        <div className="field">
          <label htmlFor={id + 'mi'}>Image minimum short side (px)</label>
          <input id={id + 'mi'} className="input" type="number" min={0} value={Number.isFinite(st.minImage) ? st.minImage : ''} onChange={(e) => set({ ...st, minImage: num(e.target.value) })} />
        </div>
      </div>
      <p className="err">{errors.min_short_side}</p>
      <div className="row">
        <div className="field">
          <label htmlFor={id + 'cmin'}>Shortest clip (s)</label>
          <input id={id + 'cmin'} className="input" type="number" step={0.5} value={Number.isFinite(st.clipMin) ? st.clipMin : ''} onChange={(e) => set({ ...st, clipMin: num(e.target.value) })} aria-invalid={!!errors.clip_length || undefined} />
        </div>
        <div className="field">
          <label htmlFor={id + 'cmax'}>Longest clip (s)</label>
          <input id={id + 'cmax'} className="input" type="number" step={0.5} value={Number.isFinite(st.clipMax) ? st.clipMax : ''} onChange={(e) => set({ ...st, clipMax: num(e.target.value) })} />
        </div>
        <div className="field">
          <label htmlFor={id + 'cp'}>Clips per source video</label>
          <input id={id + 'cp'} className="input" type="number" min={1} max={5} value={Number.isFinite(st.clipsPer) ? st.clipsPer : ''} onChange={(e) => set({ ...st, clipsPer: num(e.target.value) })} aria-invalid={!!errors.clips_per_asset || undefined} />
        </div>
      </div>
      <p className="err">{errors.clip_length}</p>
      <p className="err">{errors.clips_per_asset}</p>
    </>
  )
}

/** settingsErrorKeys are the errors that belong inside the settings panel. */
export const settingsErrorKeys = ['search_terms', 'orientation', 'min_short_side', 'clip_length', 'clips_per_asset']
