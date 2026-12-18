import { animate, AnimatePresence, motion, useInView, useMotionValue, useReducedMotion, useTransform, type Variants } from 'motion/react'
import { useEffect, useId, useRef, useState, type ReactNode } from 'react'
import { Icon } from './icons'

// The motion language: things arrive from slightly below, unblur and
// settle with a long ease-out; lists stagger by 60 ms; controls answer a
// press with a small spring. With reduced motion on, MotionConfig in App
// turns movement off and leaves the fades.

export const ease = [0.16, 1, 0.3, 1] as const

export const rise: Variants = {
  hidden: { opacity: 0, y: 14, filter: 'blur(6px)' },
  show: { opacity: 1, y: 0, filter: 'blur(0px)', transition: { duration: 0.7, ease } },
}

const stagger = (gap = 0.06, delay = 0): Variants => ({
  hidden: {},
  show: { transition: { staggerChildren: gap, delayChildren: delay } },
})

/** Reveal staggers its Item children in when it mounts. */
export function Reveal({ children, className, gap, delay, as = 'div' }: { children: ReactNode; className?: string; gap?: number; delay?: number; as?: 'div' | 'section' | 'ul' | 'header' }) {
  const M = motion[as]
  return (
    <M className={className} variants={stagger(gap, delay)} initial="hidden" animate="show">
      {children}
    </M>
  )
}

export function Item({ children, className, as = 'div', id }: { children: ReactNode; className?: string; as?: 'div' | 'p' | 'li' | 'section' | 'h1'; id?: string }) {
  const M = motion[as]
  return (
    <M className={className} variants={rise} id={id}>
      {children}
    </M>
  )
}

/** InView rises into place the first time it scrolls into view. */
export function InView({ children, className, as = 'section', id, delay = 0, ...rest }: { children: ReactNode; className?: string; as?: 'section' | 'div' | 'li' | 'article'; id?: string; delay?: number } & Record<string, unknown>) {
  const M = motion[as]
  return (
    <M
      className={className}
      id={id}
      initial="hidden"
      whileInView="show"
      viewport={{ once: true, margin: '0px 0px -8% 0px' }}
      variants={{ hidden: rise.hidden, show: { ...(rise.show as object), transition: { duration: 0.7, ease, delay } } }}
      {...rest}
    >
      {children}
    </M>
  )
}

/** Hand is the handwritten accent: it is written in from left to right. */
export function Hand({ children, delay = 0.45 }: { children: ReactNode; delay?: number }) {
  return (
    <motion.span
      className="hand"
      initial={{ clipPath: 'inset(-20% 100% -20% 0)', opacity: 0.2 }}
      animate={{ clipPath: 'inset(-20% -6% -20% 0)', opacity: 1 }}
      transition={{ duration: 0.9, ease: [0.65, 0, 0.35, 1], delay }}
    >
      {children}
    </motion.span>
  )
}

/** CountUp counts to n when it first shows, and to each new value after. */
export function CountUp({ n, className }: { n: number; className?: string }) {
  const reduce = useReducedMotion()
  const ref = useRef<HTMLSpanElement>(null)
  const inView = useInView(ref, { once: true })
  const v = useMotionValue(0)
  const text = useTransform(v, (x) => Math.round(x).toLocaleString())
  const [shown, setShown] = useState('0')
  useEffect(() => text.on('change', setShown), [text])
  useEffect(() => {
    if (!inView) return
    if (reduce) {
      v.set(n)
      setShown(n.toLocaleString())
      return
    }
    const c = animate(v, n, { duration: 1.1, ease })
    return () => c.stop()
  }, [n, inView, reduce, v])
  return (
    <span ref={ref} className={className} aria-label={n.toLocaleString()}>
      <span aria-hidden="true">{shown}</span>
    </span>
  )
}

/** Disclosure is a details panel whose body opens with a height spring. */
export function Disclosure({
  title,
  summary,
  children,
  open,
  onOpen,
  id,
  className = 'disc',
}: {
  title: ReactNode
  summary?: ReactNode
  children: ReactNode
  open?: boolean
  onOpen?: (o: boolean) => void
  id?: string
  className?: string
}) {
  const [own, setOwn] = useState(false)
  const isOpen = open ?? own
  const set = (o: boolean) => (onOpen ? onOpen(o) : setOwn(o))
  const bodyId = useId()
  return (
    <div className={className} id={id}>
      <button type="button" aria-expanded={isOpen} aria-controls={bodyId} onClick={() => set(!isOpen)}>
        <b>{title}</b>
        {summary !== undefined && <span className="sum">{summary}</span>}
        <span className="chev" aria-hidden="true">
          <Icon name="chevron" />
        </span>
      </button>
      <AnimatePresence initial={false}>
        {isOpen && (
          <motion.div
            id={bodyId}
            className="body"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: 'auto', opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={{ height: { duration: 0.45, ease }, opacity: { duration: 0.25 } }}
          >
            <div className="inner">{children}</div>
          </motion.div>
        )}
      </AnimatePresence>
    </div>
  )
}

export { motion, AnimatePresence }
