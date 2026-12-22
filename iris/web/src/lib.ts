import { useCallback, useEffect, useRef, useState } from 'react'
import type { Common, SlotStatus } from './types'

// ---- talking to Iris ----

export type FieldErrors = Record<string, string>

export interface Sent<T = Record<string, unknown>> {
  ok: boolean
  status: number // 0 when Iris did not answer
  body: T & { errors?: FieldErrors; error?: string }
}

/** send POSTs or DELETEs to Iris. It never throws: a network failure is status 0. */
export async function send<T = Record<string, unknown>>(
  method: 'POST' | 'DELETE',
  url: string,
  body?: unknown,
): Promise<Sent<T>> {
  const init: RequestInit = { method, headers: {} }
  if (body instanceof FormData) init.body = body
  else if (body !== undefined) {
    init.body = JSON.stringify(body)
    init.headers = { 'Content-Type': 'application/json' }
  }
  try {
    const r = await fetch(url, init)
    const j = await r.json().catch(() => ({}))
    return { ok: r.ok, status: r.status, body: j as Sent<T>['body'] }
  } catch {
    return { ok: false, status: 0, body: {} as Sent<T>['body'] }
  }
}

/** errorsOf turns a failed send into field errors, with Iris's own words when it gave some. */
export function errorsOf(r: Sent, fallback: string): FieldErrors {
  if (r.body.errors && Object.keys(r.body.errors).length) return r.body.errors
  if (r.body.error) return { form: r.body.error }
  return { form: r.status ? fallback : 'Iris is not answering. Check that it is running, then try again.' }
}

export interface PageState<T> {
  data: T | null
  missing: boolean // 404: no such request, script or run
  failed: boolean // Iris did not answer the last read
  reload: () => Promise<void>
}

/**
 * usePage reads a page's data, and again every `every` ms while `live`
 * says the page is still changing. New data replaces the old in place, so
 * a video that is playing keeps playing.
 */
export function usePage<T>(url: string, every: number, live: (d: T) => boolean): PageState<T> {
  const [data, setData] = useState<T | null>(null)
  const [missing, setMissing] = useState(false)
  const [failed, setFailed] = useState(false)
  const liveRef = useRef(live)
  liveRef.current = live
  const urlRef = useRef(url)
  urlRef.current = url

  const reload = useCallback(async () => {
    const at = urlRef.current
    try {
      const r = await fetch(at, { headers: { Accept: 'application/json' } })
      if (at !== urlRef.current) return
      if (r.status === 404) {
        setMissing(true)
        return
      }
      if (!r.ok) throw new Error(String(r.status))
      const j = (await r.json()) as T
      if (at !== urlRef.current) return
      setData(j)
      setMissing(false)
      setFailed(false)
    } catch {
      setFailed(true)
    }
  }, [])

  useEffect(() => {
    setData(null)
    setMissing(false)
    reload()
  }, [url, reload])

  useEffect(() => {
    if (!data || !liveRef.current(data)) return
    const t = window.setTimeout(reload, every)
    return () => window.clearTimeout(t)
  }, [data, every, reload])

  // Keep polling after a failed read, more slowly, so the page recovers
  // when Iris comes back.
  useEffect(() => {
    if (!failed) return
    const t = window.setTimeout(reload, Math.max(every, 5000))
    return () => window.clearTimeout(t)
  }, [failed, every, reload])

  return { data, missing, failed, reload }
}

// ---- words ----

const terminal = new Set(['done', 'failed', 'cancelled'])

/** isTerminal: a request, script, run or file that has stopped changing. */
export const isTerminal = (state: string) => terminal.has(state)

export const plural = (n: number, one: string, many: string) => (n === 1 ? one : many)

export const count = (n: number, one: string, many: string) => `${n} ${plural(n, one, many)}`

export function word(c: Common, kind: keyof Common['Words'], key: string): string {
  return c.Words[kind]?.[key] ?? key.replaceAll('_', ' ')
}

/** sourceName is a source as editors read it, as credits.SourceName does. */
export function sourceName(c: Common, s: string): string {
  if (c.SourceNames[s]) return c.SourceNames[s]
  if (!s) return 'unknown source'
  return s
    .replaceAll('_', ' ')
    .split(/\s+/)
    .map((w) => w.charAt(0).toUpperCase() + w.slice(1))
    .join(' ')
}

export const kindWord = (k: string) => k.charAt(0).toUpperCase() + k.slice(1)

const dateFmt = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false })
const timeFmt = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit', hour12: false })
const dayFmt = new Intl.DateTimeFormat(undefined, { month: 'short', day: 'numeric', year: 'numeric' })

/** when is "Dec 18, 21:47" in the viewer's own time zone. */
export const when = (iso: string) => (iso ? dateFmt.format(new Date(iso)) : '')
export const day = (iso: string) => (iso ? dayFmt.format(new Date(iso)) : '')

/** clock is a subtitle time as m:ss or h:mm:ss. */
export function clock(sec?: number): string {
  if (sec === undefined || sec === null) return ''
  const s = Math.floor(sec)
  const mm = String(Math.floor(s / 60) % 60).padStart(2, '0')
  const ss = String(s % 60).padStart(2, '0')
  return s >= 3600 ? `${Math.floor(s / 3600)}:${mm}:${ss}` : `${Math.floor(s / 60)}:${ss}`
}

export const sec = (n: number) => (Math.round(n * 10) / 10).toFixed(1)

export function bytes(n: number): string {
  if (n < 1024) return `${n} bytes`
  if (n < 1048576) return `${Math.round(n / 1024)} KB`
  return `${(n / 1048576).toFixed(1)} MB`
}

/** keyState is one key slot as the panel shows it, never any of the key. */
export function keyState(st: SlotStatus): string {
  const at = (iso?: string) => {
    if (!iso) return ''
    const t = new Date(iso)
    return t.getTime() - Date.now() > 20 * 3600e3 ? dateFmt.format(t) : timeFmt.format(t)
  }
  const last = st.last_ok ? `, last OK ${at(st.last_ok)}` : ''
  switch (st.state) {
    case 'empty':
      return 'empty'
    case 'in_use':
      return 'in use' + last
    case 'ready':
      return 'ready' + last
    case 'cooling':
      return 'cooling until ' + at(st.until)
    case 'used_up':
      return 'used up until ' + at(st.until)
    case 'out_of_credits':
      return 'out of credits'
    case 'rejected':
      return 'rejected'
  }
  return st.state.replaceAll('_', ' ')
}

/** subs is a subscriber count as "620K subscribers". */
export function subs(hidden: boolean, n: number): string {
  if (hidden) return 'subscribers hidden'
  if (n < 1000) return `${n} subscribers`
  const f = (x: number) => String(Math.round(x * 10) / 10).replace(/\.0$/, '')
  return n < 1e6 ? `${f(n / 1000)}K subscribers` : `${f(n / 1e6)}M subscribers`
}

/** linkText is a link as shown: no scheme, "www.", query or trailing slash. */
export function linkText(raw: string): string {
  let t = raw.replace(/^https:\/\//, '').replace(/^www\./, '')
  const i = t.search(/[?#]/)
  if (i >= 0) t = t.slice(0, i)
  t = t.replace(/\/$/, '')
  return t || raw
}

/**
 * safeHref lets through only links the page means to make: https and
 * http addresses, and Iris's own paths. Anything else (javascript:, data:)
 * becomes undefined, so the element renders without a link.
 */
export function safeHref(u?: string | null): string | undefined {
  if (!u) return undefined
  if (u.startsWith('/') && !u.startsWith('//')) return u
  try {
    const p = new URL(u)
    return p.protocol === 'https:' || p.protocol === 'http:' ? p.href : undefined
  } catch {
    return undefined
  }
}

/** ownFile accepts only Iris's own file URLs, for media and downloads. */
export const ownFile = (u?: string | null) => (u && /^\/files\/[A-Za-z0-9_-]+\/[A-Za-z0-9_./-]+$/.test(u) && !u.includes('..') ? u : undefined)

export async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text)
    return true
  } catch {
    const t = document.createElement('textarea')
    t.value = text
    t.setAttribute('readonly', '')
    t.className = 'vh'
    document.body.appendChild(t)
    t.select()
    const ok = document.execCommand('copy')
    t.remove()
    return ok
  }
}

/** useTyping reports whether the user is typing in a field, so a refresh can wait. */
export function typing(): boolean {
  const a = document.activeElement as HTMLInputElement | null
  if (!a) return false
  return a.tagName === 'TEXTAREA' || (a.tagName === 'INPUT' && ['text', 'search', 'number'].includes(a.type))
}

/** useStored is state kept in localStorage under key. */
export function useStored<T>(key: string, initial: T): [T, (v: T) => void] {
  const [v, setV] = useState<T>(() => {
    try {
      const s = localStorage.getItem(key)
      return s ? (JSON.parse(s) as T) : initial
    } catch {
      return initial
    }
  })
  const set = useCallback(
    (x: T) => {
      setV(x)
      try {
        localStorage.setItem(key, JSON.stringify(x))
      } catch {
        /* private mode: kept for this page only */
      }
    },
    [key],
  )
  return [v, set]
}

/** useArmed is a two-step confirm: the first press arms it for ms, the second acts. */
export function useArmed(ms = 5000): [boolean, () => boolean, () => void] {
  const [armed, setArmed] = useState(false)
  const t = useRef<number | undefined>(undefined)
  const disarm = useCallback(() => {
    window.clearTimeout(t.current)
    setArmed(false)
  }, [])
  const press = useCallback(() => {
    if (armed) {
      disarm()
      return true
    }
    setArmed(true)
    t.current = window.setTimeout(() => setArmed(false), ms)
    return false
  }, [armed, disarm, ms])
  useEffect(() => () => window.clearTimeout(t.current), [])
  return [armed, press, disarm]
}

export function setTitle(t: string) {
  document.title = t ? `${t} · Iris` : 'Iris'
}

// ---- mail ----

/** MailApp is where a Mail button opens a draft. */
export type MailApp = 'gmail' | 'app'

/** mailBatch is how many addresses one draft takes: longer addresses are cut by some browsers and mail apps. */
export const mailBatch = 40

/**
 * openDraft opens a new email in the viewer's own mail. Several addresses go
 * in BCC, so nobody sees the others. Iris sends nothing, and no page of it
 * holds an address in a link: the draft's address is made on the click.
 */
export function openDraft(app: MailApp, to: string[]) {
  const list = to.map(encodeURIComponent).join(',')
  const field = to.length > 1 ? 'bcc' : 'to'
  if (app === 'gmail') window.open(`https://mail.google.com/mail/?view=cm&fs=1&${field}=${list}`, '_blank', 'noopener,noreferrer')
  else {
    const plain = list.replaceAll('%40', '@') // some mail apps don't decode it
    location.href = to.length > 1 ? `mailto:?bcc=${plain}` : `mailto:${plain}`
  }
}
