import { LayoutGroup, motion } from 'motion/react'
import { useEffect, useState, type ReactNode } from 'react'
import { isTerminal, keyState, word } from '../lib'
import { Link, useLocation } from '../router'
import type { Common, KeyReport, ShownNote, Step } from '../types'
import { Arrow, Icon, Mark } from './icons'
import { CountUp, ease } from './motion'

// ---- theme ----

type Theme = 'light' | 'dark'

const systemTheme = (): Theme => (matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light')

export function initTheme() {
  let t: Theme | null = null
  try {
    t = localStorage.getItem('iris.theme') as Theme | null
  } catch {
    /* no storage */
  }
  document.documentElement.dataset.theme = t ?? systemTheme()
}

function ThemeToggle() {
  const [theme, setTheme] = useState<Theme>(() => (document.documentElement.dataset.theme as Theme) || 'light')
  useEffect(() => {
    // Follow the system until the user picks.
    const m = matchMedia('(prefers-color-scheme: dark)')
    const on = () => {
      try {
        if (localStorage.getItem('iris.theme')) return
      } catch {
        /* no storage */
      }
      const t = systemTheme()
      document.documentElement.dataset.theme = t
      setTheme(t)
    }
    m.addEventListener('change', on)
    return () => m.removeEventListener('change', on)
  }, [])
  const flip = () => {
    const t: Theme = theme === 'dark' ? 'light' : 'dark'
    document.documentElement.dataset.theme = t
    try {
      localStorage.setItem('iris.theme', t)
    } catch {
      /* kept for this page */
    }
    setTheme(t)
  }
  return (
    <motion.button type="button" className="iconbtn" onClick={flip} whileTap={{ scale: 0.9 }} aria-label={theme === 'dark' ? 'Use the light theme' : 'Use the dark theme'} aria-pressed={theme === 'dark'}>
      <motion.span key={theme} initial={{ rotate: -90, opacity: 0, scale: 0.6 }} animate={{ rotate: 0, opacity: 1, scale: 1 }} transition={{ duration: 0.45, ease }} style={{ display: 'grid' }}>
        <Icon name={theme === 'dark' ? 'sun' : 'moon'} />
      </motion.span>
    </motion.button>
  )
}

// ---- header ----

function Nav({ c }: { c: Common | null }) {
  const { path } = useLocation()
  const [hover, setHover] = useState<string | null>(null)
  const tabs = [
    { href: '/', label: 'Find footage', on: path === '/' || path.startsWith('/requests/') },
    ...(c?.ScriptsOn ? [{ href: '/scripts', label: 'From a script', on: path.startsWith('/scripts') }] : []),
    ...(c?.LeadsOn ? [{ href: '/leads', label: 'Leads', on: path.startsWith('/leads') }, { href: '/follow-up', label: 'Follow up', on: path === '/follow-up' }] : []),
  ]
  return (
    <LayoutGroup id="nav">
      <nav className="nav" aria-label="Main" onMouseLeave={() => setHover(null)}>
        {tabs.map((t) => (
          <Link key={t.href} href={t.href} aria-current={t.on ? 'page' : undefined} onMouseEnter={() => setHover(t.href)} onFocus={() => setHover(t.href)} onBlur={() => setHover(null)}>
            {t.on && <motion.span className="pill" layoutId="nav-on" transition={{ type: 'spring', stiffness: 420, damping: 34 }} />}
            {hover === t.href && !t.on && <motion.span className="pill hover" layoutId="nav-hover" initial={{ opacity: 0 }} animate={{ opacity: 0.7 }} exit={{ opacity: 0 }} transition={{ type: 'spring', stiffness: 520, damping: 38 }} />}
            <span className="t">{t.label}</span>
          </Link>
        ))}
      </nav>
    </LayoutGroup>
  )
}

export function Header({ c }: { c: Common | null }) {
  const [scrolled, setScrolled] = useState(false)
  useEffect(() => {
    const on = () => setScrolled(window.scrollY > 8)
    on()
    window.addEventListener('scroll', on, { passive: true })
    return () => window.removeEventListener('scroll', on)
  }, [])
  return (
    <header className={'top' + (scrolled ? ' scrolled' : '')}>
      <div className="wrap">
        <Link href="/" className="brand" aria-label="Iris, find footage">
          <Mark />
          <span>iris</span>
        </Link>
        <Nav c={c} />
        <ThemeToggle />
      </div>
    </header>
  )
}

// ---- footer ----

export function Footer({ c }: { c: Common | null }) {
  const caps = c?.CapsLeft
  return (
    <footer className="foot-site">
      <div className="wrap">
        {caps && caps.length > 0 && (
          <p>
            Left today on this server: {caps.map((x) => `${x.left} of ${x.limit} ${x.noun}`).join(', ')}. The counts reset at 00:00 UTC.
          </p>
        )}
        {c?.NARANotice && <p>{c.NARANotice}</p>}
        <span className="end">
          <span className="dot t-ok" aria-hidden="true" /> Openly licensed footage, credited
        </span>
      </div>
    </footer>
  )
}

// ---- pieces the pages share ----

/** Ticker is the one-line status strip under the header. */
export function Ticker({ label, what, href, go, live }: { label: string; what: ReactNode; href?: string; go?: string; live?: boolean }) {
  const body = (
    <>
      <span className={'dot' + (live ? ' live' : '')} aria-hidden="true" />
      <b>{label}</b>
      <span className="what">{what}</span>
      {go && (
        <span className="go">
          {go} <Arrow />
        </span>
      )}
    </>
  )
  return (
    <div className="wrap">
      {href ? (
        <Link href={href} className="ticker">
          {body}
        </Link>
      ) : (
        <div className="ticker">{body}</div>
      )}
    </div>
  )
}

export function Eyebrow({ children, live, tone }: { children: ReactNode; live?: boolean; tone?: 'ok' | 'err' | 'off' }) {
  return (
    <p className="eyebrow">
      <span className={'dot' + (live ? ' live' : '') + (tone ? ' t-' + tone : '')} aria-hidden="true" />
      {children}
    </p>
  )
}

export function StateBadge({ state, words }: { state: string; words: Record<string, string> }) {
  const cls = !isTerminal(state) ? 'running' : state === 'done' ? 'done' : state === 'failed' ? 'failed' : ''
  return (
    <span className={'state ' + cls}>
      {!isTerminal(state) && <span className="dot live" aria-hidden="true" />}
      {words[state] ?? state}
    </span>
  )
}

/** Route is a page's line of stops; the line fills up to the current one. */
export function Route({ steps, label }: { steps: Step[]; label: string }) {
  return (
    <ol className="route" aria-label={label}>
      {steps.map((s, i) => (
        <li key={s.Name} className={s.State} aria-current={s.State === 'current' ? 'step' : undefined}>
          {s.State === 'done' && (
            <motion.span className="fill" initial={{ scaleX: 0, scaleY: 0 }} animate={{ scaleX: 1, scaleY: 1 }} transition={{ duration: 0.6, ease, delay: 0.15 + i * 0.08 }} aria-hidden="true" />
          )}
          <motion.span className="pin" initial={{ scale: 0 }} animate={{ scale: 1 }} transition={{ type: 'spring', stiffness: 500, damping: 26, delay: 0.1 + i * 0.08 }} aria-hidden="true" />
          {s.State === 'done' && <span className="vh">Done: </span>}
          {s.Name}
          {s.Detail && <span className="d">{s.Detail}</span>}
        </li>
      ))}
    </ol>
  )
}

export function Big({ n, unit }: { n: string | number; unit: string }) {
  const v = typeof n === 'number' ? n : Number(n)
  if (n === '' || Number.isNaN(v)) return <span />
  return (
    <p className="big">
      <CountUp n={v} className="num" />
      <span className="unit">{unit}</span>
    </p>
  )
}

export function Notes({ notes }: { notes: ShownNote[] | null | undefined }) {
  if (!notes?.length) return null
  return (
    <ul className="notes" aria-label="Notes">
      {notes.map((n, i) => (
        <li key={i} className={n.Level}>
          <span>
            {n.Message}
            {n.Count > 1 && <span className="muted"> ({n.Count} times)</span>}
          </span>
        </li>
      ))}
    </ul>
  )
}

export function Banner({ children, info }: { children: ReactNode; info?: boolean }) {
  return (
    <p className={'banner' + (info ? ' info' : '')} role={info ? 'status' : 'alert'}>
      <Icon name={info ? 'queued' : 'warn'} />
      <span>{children}</span>
    </p>
  )
}

export function KeyPanel({ keys }: { keys: KeyReport }) {
  return (
    <>
      <p className="small muted" style={{ marginBottom: 14 }}>
        {keys.origin}.{keys.key_server_token && ` Key server token: ${keys.key_server_token}.`}{' '}
        <a className="ulink" href="/keys/status">
          JSON
        </a>
      </p>
      <div className="scroll-x">
        <table className="keys">
          <thead>
            <tr>
              <th scope="col">Service</th>
              <th scope="col">Slot 1</th>
              <th scope="col">Slot 2</th>
              <th scope="col">Slot 3</th>
            </tr>
          </thead>
          <tbody>
            {keys.services.map((s) => (
              <tr key={s.service}>
                <td>{s.name}</td>
                {[0, 1, 2].map((i) => {
                  const st = s.slots[i]
                  return (
                    <td key={i} className={'slot' + (st ? ' k-' + st.state : '')}>
                      {st ? keyState(st) : ''}
                    </td>
                  )
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </>
  )
}

/** Loading is a page's placeholder while its data is on the way. */
export function Loading() {
  return (
    <div className="wrap" aria-busy="true" style={{ paddingTop: 52 }}>
      <motion.div initial={{ opacity: 0 }} animate={{ opacity: 1 }} transition={{ delay: 0.25 }}>
        <Eyebrow live>Loading</Eyebrow>
        <div className="grid" style={{ marginTop: 32 }}>
          {[0, 1, 2].map((i) => (
            <div key={i} className="card skeleton">
              <div className="media" />
              <div className="body">
                <span className="muted">&nbsp;</span>
              </div>
            </div>
          ))}
        </div>
      </motion.div>
    </div>
  )
}

export function Missing({ what, back, backLabel }: { what: string; back: string; backLabel: string }) {
  return (
    <div className="wrap" style={{ paddingTop: 72 }}>
      <Eyebrow tone="off">Not found</Eyebrow>
      <h1 className="sm">There is no {what} here.</h1>
      <p className="lede">It may have been deleted, or the server removed it after its retention time.</p>
      <p style={{ marginTop: 28 }}>
        <Link href={back} className="arrowlink">
          {backLabel} <Arrow />
        </Link>
      </p>
    </div>
  )
}

export function Offline({ show }: { show: boolean }) {
  if (!show) return null
  return (
    <div className="wrap" style={{ marginTop: 18 }}>
      <Banner>Iris is not answering. This page tries again by itself.</Banner>
    </div>
  )
}

export { word }
