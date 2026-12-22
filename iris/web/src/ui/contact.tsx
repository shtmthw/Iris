import { AnimatePresence, motion } from 'motion/react'
import { useState } from 'react'
import { copyText } from '../lib'
import { Icon } from './icons'

// The pieces that show an email, on a lead's card and in Follow up.

/** CopyChip copies text; label is what the button says before. */
export function CopyChip({ text, label = 'Copy', what = 'Copy email' }: { text: string; label?: string; what?: string }) {
  const [done, setDone] = useState(false)
  return (
    <motion.button
      type="button"
      className="chip"
      aria-label={what}
      whileTap={{ scale: 0.92 }}
      onClick={async () => {
        if (await copyText(text)) {
          setDone(true)
          setTimeout(() => setDone(false), 1500)
        }
      }}
    >
      <AnimatePresence mode="wait" initial={false}>
        <motion.span key={String(done)} initial={{ opacity: 0, y: 4 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, y: -4 }} transition={{ duration: 0.15 }}>
          {done ? 'Copied' : label}
        </motion.span>
      </AnimatePresence>
    </motion.button>
  )
}

/** Address is an email that breaks before its @ when it needs two lines. */
export function Address({ a }: { a: string }) {
  const at = a.lastIndexOf('@')
  return (
    <code title={a}>
      {a.slice(0, at)}
      <wbr />
      {a.slice(at)}
    </code>
  )
}

/** foundOn is the website an email came from, '' for one from YouTube. */
export const foundOn = (from: string) => (from?.startsWith('site:') ? from.slice(5) : '')

/** CopyIcon is CopyChip as an icon, for a row that is short of room. */
export function CopyIcon({ text, what }: { text: string; what: string }) {
  const [done, setDone] = useState(false)
  return (
    <button
      type="button"
      className="fu-btn"
      aria-label={done ? 'Copied' : what}
      title={done ? 'Copied' : what}
      onClick={async () => {
        if (await copyText(text)) {
          setDone(true)
          setTimeout(() => setDone(false), 1500)
        }
      }}
    >
      <Icon name={done ? 'done' : 'copy'} />
    </button>
  )
}
