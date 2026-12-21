import { useEffect, useRef, type ReactNode } from 'react'

/** Popup is a small dialog that says one thing. Every way of closing it calls onClose. */
export function Popup({ title, action, onClose, children }: { title: string; action: string; onClose: () => void; children: ReactNode }) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const d = ref.current
    if (d && !d.open) d.showModal()
  }, [])
  return (
    <dialog ref={ref} className="sheet" aria-labelledby="popup-title" onClose={onClose} onClick={(e) => e.target === e.currentTarget && ref.current?.close()}>
      <div className="sheet-head">
        <h2 id="popup-title">{title}</h2>
      </div>
      <div className="sheet-body">
        {children}
        <p>
          <button type="button" className="btn primary" onClick={() => ref.current?.close()} autoFocus>
            {action}
          </button>
        </p>
      </div>
    </dialog>
  )
}

/** RunStarted is what starting a run answers. */
export type RunStarted = {
  run_id?: string
  out_of_niche?: string[]
  niche_unchecked?: boolean
}

/** needsNotice: the run started, and there is something to say about its niches first. */
export const needsNotice = (r: RunStarted) => !!r.niche_unchecked || (r.out_of_niche?.length ?? 0) > 0

/** NicheNotice says that a run which has already started has topics out of niche, or unchecked ones. */
export function NicheNotice({ run, onClose }: { run: RunStarted; onClose: () => void }) {
  const out = run.out_of_niche ?? []
  return (
    <Popup title={out.length ? 'Out of niche' : 'Niches not checked'} action="See the run" onClose={onClose}>
      {out.length ? (
        <p>
          {out.map((t) => `“${t}”`).join(', ')} {out.length === 1 ? 'is' : 'are'} out of your niches. Iris is searching {out.length === 1 ? 'it' : 'them'} anyway.
        </p>
      ) : (
        <p>The AI model didn't answer, so Iris couldn't check whether this is in your niches. It is searching anyway.</p>
      )}
    </Popup>
  )
}
