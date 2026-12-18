import { AnimatePresence, motion } from 'motion/react'
import { useState } from 'react'
import { bytes } from '../lib'
import { Icon } from './icons'

/** FilePick is a drop zone that becomes the chosen file's name. */
export function FilePick({ file, setFile, accept, title, fmt, error }: { file: File | null; setFile: (f: File | null) => void; accept: string; title: string; fmt: string; error?: string }) {
  const [over, setOver] = useState(false)
  return (
    <div>
      <AnimatePresence mode="wait" initial={false}>
        {file ? (
          <motion.div key="picked" className="picked-file" initial={{ opacity: 0, scale: 0.97 }} animate={{ opacity: 1, scale: 1 }} exit={{ opacity: 0, scale: 0.97 }}>
            <Icon name="doc" />
            <span style={{ minWidth: 0, overflowWrap: 'anywhere' }}>
              <b style={{ fontWeight: 560 }}>{file.name}</b> <span className="muted small">{bytes(file.size)}</span>
            </span>
            <button type="button" className="btn sm ghost" onClick={() => setFile(null)}>
              Choose another
            </button>
          </motion.div>
        ) : (
          <motion.label
            key="drop"
            className={'drop' + (over ? ' over' : '')}
            initial={{ opacity: 0 }}
            animate={{ opacity: 1 }}
            exit={{ opacity: 0 }}
            onDragEnter={(e) => (e.preventDefault(), setOver(true))}
            onDragOver={(e) => (e.preventDefault(), setOver(true))}
            onDragLeave={() => setOver(false)}
            onDrop={(e) => {
              e.preventDefault()
              setOver(false)
              const f = e.dataTransfer.files[0]
              if (f) setFile(f)
            }}
          >
            <input type="file" accept={accept} aria-describedby="file-fmt file-err" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
            <span className="di">
              <Icon name="upload" />
            </span>
            <b style={{ fontWeight: 560 }}>{title}</b>
            <span className="fmt" id="file-fmt">
              {fmt}
            </span>
          </motion.label>
        )}
      </AnimatePresence>
      <p className="err" id="file-err" role="alert" style={{ marginTop: 8 }}>
        {error}
      </p>
    </div>
  )
}

/** ModeToggle is a pair of pill radios. */
export function ModeToggle<T extends string>({ value, set, options, label }: { value: T; set: (v: T) => void; options: [T, string][]; label: string }) {
  return (
    <div className="toggles" role="radiogroup" aria-label={label}>
      {options.map(([v, l]) => (
        <label key={v} className="tog">
          <input type="radio" name={label} value={v} checked={value === v} onChange={() => set(v)} />
          <span>
            <Icon name="done" />
            {l}
          </span>
        </label>
      ))}
    </div>
  )
}
