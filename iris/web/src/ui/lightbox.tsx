import { AnimatePresence, motion, type PanInfo } from 'motion/react'
import { useCallback, useEffect, useRef, useState } from 'react'
import { ownFile } from '../lib'
import { Icon } from './icons'
import { ease } from './motion'

export interface Shot {
  full: string
  thumb?: string
  alt: string
  title: string
  meta: string
  n: number
}

/**
 * Lightbox is the full-window image viewer. It is a modal <dialog>, so
 * focus stays inside and Escape closes it; the back button closes it too.
 * Arrows, arrow keys and side swipes step; a swipe down closes.
 */
export function Lightbox({ shots, at, total, onClose, onStep }: { shots: Shot[]; at: number | null; total: number; onClose: () => void; onStep: (i: number) => void }) {
  const ref = useRef<HTMLDialogElement>(null)
  const [src, setSrc] = useState<string | undefined>()
  const [dir, setDir] = useState(0)
  const shot = at === null ? null : shots[at]
  const open = shot !== null

  // Open and close the dialog with the state, with a history entry while open.
  useEffect(() => {
    const d = ref.current
    if (!d) return
    if (open && !d.open) {
      d.showModal()
      document.documentElement.classList.add('noscroll')
      history.pushState({ lb: 1 }, '')
    } else if (!open && d.open) d.close()
  }, [open])
  useEffect(() => {
    const d = ref.current
    if (!d) return
    const closed = () => {
      document.documentElement.classList.remove('noscroll')
      if (history.state?.lb) history.back()
      onClose()
    }
    const pop = () => {
      if (d.open) d.close()
    }
    d.addEventListener('close', closed)
    window.addEventListener('popstate', pop)
    return () => {
      d.removeEventListener('close', closed)
      window.removeEventListener('popstate', pop)
    }
  }, [onClose])

  // The thumbnail shows at once; the full image replaces it when loaded.
  useEffect(() => {
    if (!shot) return setSrc(undefined)
    const full = ownFile(shot.full)
    setSrc(ownFile(shot.thumb) ?? full)
    if (!full || !shot.thumb) return
    const pre = new Image()
    let live = true
    pre.onload = () => live && setSrc(full)
    pre.src = full
    return () => {
      live = false
    }
  }, [shot])

  const step = useCallback(
    (d: number) => {
      if (at === null || shots.length < 2) return
      setDir(d)
      onStep((at + d + shots.length) % shots.length)
    },
    [at, shots.length, onStep],
  )

  const onKey = (e: React.KeyboardEvent) => {
    if (e.key === 'ArrowLeft') {
      e.preventDefault()
      step(-1)
    } else if (e.key === 'ArrowRight') {
      e.preventDefault()
      step(1)
    }
  }
  const onDragEnd = (_: unknown, info: PanInfo) => {
    const { x, y } = info.offset
    if (Math.abs(x) > 60 && Math.abs(x) > 1.4 * Math.abs(y)) step(x < 0 ? 1 : -1)
    else if (y > 90 && y > 1.4 * Math.abs(x)) ref.current?.close()
  }

  return (
    <dialog ref={ref} className="lb" aria-label="Image viewer" onKeyDown={onKey} onClick={(e) => e.target === e.currentTarget && ref.current?.close()}>
      {shot && (
        <>
          <div className="lb-bar">
            <p className="count" aria-live="polite">
              Image {shot.n} of {total}
            </p>
            <a className="lb-btn" href={ownFile(shot.full)} download>
              <Icon name="download" />
              <span>Download</span>
            </a>
            <button type="button" className="lb-btn" onClick={() => ref.current?.close()} autoFocus>
              <Icon name="close" />
              <span>Close</span>
            </button>
          </div>
          <figure className="lb-fig" onClick={(e) => e.target === e.currentTarget && ref.current?.close()}>
            <AnimatePresence mode="popLayout" initial={false} custom={dir}>
              <motion.img
                key={shot.full}
                src={src}
                alt={shot.alt}
                custom={dir}
                initial={{ opacity: 0, x: dir * 60, scale: 0.98 }}
                animate={{ opacity: 1, x: 0, scale: 1 }}
                exit={{ opacity: 0, x: dir * -60 }}
                transition={{ duration: 0.4, ease }}
                drag
                dragSnapToOrigin
                dragElastic={0.6}
                dragMomentum={false}
                onDragEnd={onDragEnd}
              />
            </AnimatePresence>
            <figcaption>
              <b>{shot.title}</b> {shot.meta}
            </figcaption>
          </figure>
          {shots.length > 1 && (
            <>
              <button type="button" className="lb-nav lb-prev" aria-label="Previous image" onClick={() => step(-1)}>
                <Icon name="chevron-left" />
              </button>
              <button type="button" className="lb-nav lb-next" aria-label="Next image" onClick={() => step(1)}>
                <Icon name="chevron-right" />
              </button>
            </>
          )}
        </>
      )}
    </dialog>
  )
}
