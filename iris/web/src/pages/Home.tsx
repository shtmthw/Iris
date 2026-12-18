import { AnimatePresence, motion } from 'motion/react'
import { useEffect, useRef, useState, type FormEvent } from 'react'
import { usePublish } from '../App'
import { count, errorsOf, isTerminal, send, setTitle, usePage, when, type FieldErrors } from '../lib'
import { Link, navigate, useLocation } from '../router'
import type { HomeData, RequestSummary } from '../types'
import { Arrow, Icon } from '../ui/icons'
import { Disclosure, Hand, InView, Item, Reveal } from '../ui/motion'
import { defaultSettings, MediaRows, settingsErrorKeys, SizeFields, SourceList, summary, toSettings, type SettingsState } from '../ui/settings'
import { Banner, Eyebrow, KeyPanel, Loading, Offline, StateBadge, Ticker } from '../ui/shell'

const mediaWord = (m: string) => (m === 'image' ? 'Images' : 'Video')

export function RequestRows({ rows, words, label }: { rows: RequestSummary[]; words: Record<string, string>; label: string }) {
  const [older, setOlder] = useState(false)
  const shown = older ? rows : rows.slice(0, 10)
  return (
    <>
      <motion.ul className="rows" layout>
        <AnimatePresence initial={false}>
          {shown.map((r, i) => (
            <motion.li key={r.id} layout initial={{ opacity: 0, y: -8 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0 }} transition={{ duration: 0.4 }}>
              <Link href={`/requests/${encodeURIComponent(r.id)}`} className="rowlink">
                <span className="n">{String(i + 1).padStart(2, '0')}</span>
                <span style={{ minWidth: 0 }}>
                  <span className="t" style={{ display: 'block' }}>
                    {r.description}
                  </span>
                  <span className="m">
                    {when(r.created_at)} · {(r.media_types ?? []).map(mediaWord).join(', ')}
                  </span>
                </span>
                <span className="side">
                  <StateBadge state={r.state} words={words} />
                  <Arrow />
                </span>
              </Link>
            </motion.li>
          ))}
        </AnimatePresence>
      </motion.ul>
      {rows.length > 10 && (
        <p className="more-rows">
          <button type="button" className="tlink" aria-expanded={older} onClick={() => setOlder(!older)}>
            {older ? `Hide older ${label}` : `Show ${rows.length - 10} older ${label}`}
          </button>
        </p>
      )}
    </>
  )
}

export function Home() {
  const { search } = useLocation()
  const fromScript = search.get('from_script'),
    topic = search.get('topic')
  const q = fromScript && topic ? `?from_script=${encodeURIComponent(fromScript)}&topic=${encodeURIComponent(topic)}` : ''
  // The request list refreshes while any request is running.
  const page = usePage<HomeData>('/api/ui/home' + q, 4000, (d) => (d.Requests ?? []).some((r) => !isTerminal(r.state)))
  const publish = usePublish()
  const d = page.data
  useEffect(() => {
    if (d) publish(d)
  }, [d, publish])
  useEffect(() => setTitle(''), [])

  if (!d) return page.failed ? <Offline show /> : <Loading />
  const latest = d.Requests?.[0]
  return (
    <>
      {latest ? (
        <Ticker label="Latest request" what={latest.description} href={`/requests/${encodeURIComponent(latest.id)}`} go={isTerminal(latest.state) ? `${d.Words.state[latest.state] ?? latest.state} · ${when(latest.created_at)}` : `${d.Words.state[latest.state] ?? latest.state} now`} live={!isTerminal(latest.state)} />
      ) : (
        <Ticker label="Iris" what="Openly licensed b-roll for a described shot, with the credits ready." />
      )}
      <Offline show={page.failed} />
      <div className="wrap split">
        <RequestForm d={d} />
        <Reveal className="stack" delay={0.25}>
          <Item as="section" id="requests">
            <div className="sh">
              <Eyebrow live={(d.Requests ?? []).some((r) => !isTerminal(r.state))}>Requests</Eyebrow>
              {d.Requests && d.Requests.length > 0 && (
                <span className="end small muted">{count(d.Requests.length, 'request', 'requests')}</span>
              )}
            </div>
            {d.Requests?.length ? (
              <RequestRows rows={d.Requests} words={d.Words.state} label="requests" />
            ) : (
              <p className="empty">No requests yet. Describe a shot and choose Find footage; it shows up here while Iris works on it.</p>
            )}
          </Item>
          {d.Keys && (
            <InView as="section" id="keys">
              <div className="sh">
                <Eyebrow>API keys</Eyebrow>
              </div>
              <KeyPanel keys={d.Keys} />
            </InView>
          )}
          <InView as="section">
            <div className="sh">
              <Eyebrow>How it works</Eyebrow>
            </div>
            <ol className="rows how">
              {[
                ['Search', 'Pexels, Pixabay, Wikimedia Commons, NASA, the Internet Archive and more, all at once.'],
                ['Check', 'Only allowed licences get through. Every item keeps its licence and flags.'],
                ['Score', 'An AI model rates each match against your description.'],
                ['Cut', 'The best videos are cut into short clips, ready to drop into an edit.'],
              ].map(([t, x], i) => (
                <li key={t} className="rowlink" style={{ cursor: 'default' }}>
                  <span className="n">{String(i + 1).padStart(2, '0')}</span>
                  <span>
                    <span className="t" style={{ display: 'block' }}>
                      {t}
                    </span>
                    <span className="m" style={{ whiteSpace: 'normal' }}>
                      {x}
                    </span>
                  </span>
                  <span />
                </li>
              ))}
            </ol>
          </InView>
        </Reveal>
      </div>
    </>
  )
}

function RequestForm({ d }: { d: HomeData }) {
  const [desc, setDesc] = useState(d.Prefill?.Description ?? '')
  const [terms, setTerms] = useState(d.Prefill?.SearchTerms ?? '')
  const [st, setSt] = useState<SettingsState>(() => defaultSettings(d.Defaults, d.Sources))
  const [open, setOpen] = useState(false)
  const [errors, setErrors] = useState<FieldErrors>({})
  const [busy, setBusy] = useState(false)
  const box = useRef<HTMLTextAreaElement>(null)

  useEffect(() => {
    if (d.Prefill) box.current?.focus()
  }, [d.Prefill])

  async function submit(e?: FormEvent) {
    e?.preventDefault()
    if (busy || !d.Available) return
    setErrors({})
    setBusy(true)
    const s = toSettings(st, d.Sources)
    const r = await send<{ request_id?: string }>('POST', '/api/requests', { description: desc, search_terms: terms, ...s })
    if (r.ok && r.body.request_id) {
      navigate(`/requests/${encodeURIComponent(r.body.request_id)}`)
      return
    }
    setBusy(false)
    const errs = errorsOf(r, 'Iris could not start this request. Try again; if it keeps failing, check that Iris is running.')
    setErrors(errs)
    if (Object.keys(errs).some((k) => settingsErrorKeys.includes(k))) setOpen(true)
    if (errs.description) box.current?.focus()
    requestAnimationFrame(() => document.querySelector('.err:not(:empty)')?.scrollIntoView({ block: 'center', behavior: 'smooth' }))
  }

  return (
    <Reveal>
      <Item>
        <Eyebrow live={d.Available} tone={d.Available ? undefined : 'err'}>
          Openly licensed b-roll
        </Eyebrow>
      </Item>
      <Item as="h1">
        Describe the shot.
        <br />
        <Hand>We'll find it.</Hand>
      </Item>
      <Item as="p" className="lede">
        Iris searches the free libraries at once, keeps only footage you may use, scores every match against your words and cuts the best moments into clips. Each one comes with its licence and a credit line.
      </Item>
      {!d.Available && (
        <Item className="" as="div">
          <div style={{ marginTop: 24 }}>
            <Banner>{d.Why}</Banner>
          </div>
        </Item>
      )}
      {d.Prefill && (
        <Item>
          <p className="origin">
            <Icon name="doc" />
            <span>
              From script{' '}
              <Link className="ulink" href={`/scripts/${encodeURIComponent(d.Prefill.ScriptID)}`}>
                {d.Prefill.Title}
              </Link>
              : {d.Prefill.Label}. Change anything, then choose Find footage; this starts a normal request.
            </span>
          </p>
        </Item>
      )}
      <Item>
        <form className="ask" onSubmit={submit} noValidate aria-label="New request">
          <label htmlFor="description" className="vh">
            What shot do you need?
          </label>
          <textarea
            id="description"
            ref={box}
            maxLength={1000}
            rows={3}
            value={desc}
            placeholder="Drone shot over rice fields at sunrise"
            aria-invalid={!!errors.description || undefined}
            aria-describedby="err-description"
            onChange={(e) => setDesc(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
                e.preventDefault()
                submit()
              }
            }}
          />
          <div className="bar">
            <span className="hint">
              <span className="kbd">↵</span> to search · <span className="kbd">⇧ ↵</span> new line
            </span>
            <motion.button type="submit" className="btn primary" disabled={busy || !d.Available} whileTap={{ scale: 0.96 }}>
              {busy ? 'Starting…' : 'Find footage'} <Arrow />
            </motion.button>
          </div>
        </form>
        <p className="err" id="err-description" role="alert" style={{ marginTop: 10 }}>
          {errors.description}
        </p>
      </Item>
      <Item>
        <div style={{ marginTop: 34 }}>
          <MediaRows st={st} set={setSt} errors={errors} />
          <SourceList st={st} set={setSt} sources={d.Sources} errors={errors} />
        </div>
      </Item>
      <Item>
        <div style={{ marginTop: 24 }}>
          <Disclosure title="Settings" summary={summary(st, terms)} open={open} onOpen={setOpen}>
            <div className="field">
              <label htmlFor="search_terms">
                Search terms <span className="opt">(optional; made from the description if empty)</span>
              </label>
              <input id="search_terms" className="input" type="text" maxLength={200} value={terms} onChange={(e) => setTerms(e.target.value)} aria-invalid={!!errors.search_terms || undefined} />
              <p className="err">{errors.search_terms}</p>
            </div>
            <SizeFields st={st} set={setSt} errors={errors} />
          </Disclosure>
        </div>
        <p className="err" role="alert" style={{ marginTop: 12 }}>
          {errors.form}
        </p>
      </Item>
    </Reveal>
  )
}
