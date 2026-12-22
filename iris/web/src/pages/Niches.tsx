import { motion } from 'motion/react'
import { useEffect, useState, type FormEvent } from 'react'
import { usePublish } from '../App'
import { errorsOf, send, setTitle, useArmed, usePage, word, type FieldErrors } from '../lib'
import { navigate } from '../router'
import type { NicheData } from '../types'
import { Arrow } from '../ui/icons'
import { InView, Item, Reveal } from '../ui/motion'
import { NicheNotice, needsNotice, type RunStarted } from '../ui/popup'
import { Big, Eyebrow, Loading, Missing, Notes, Offline, Route, Ticker } from '../ui/shell'

export function Niches({ id }: { id: string }) {
  const page = usePage<NicheData>(`/api/ui/leads/niches/${encodeURIComponent(id)}`, 3000, (d) => !d.Terminal)
  const publish = usePublish()
  const d = page.data
  useEffect(() => {
    if (d) publish(d)
  }, [d, publish])
  useEffect(() => {
    if (d) setTitle(`${d.St.title} · Leads`)
  }, [d])
  if (page.missing) return <Missing what="niche file" back="/leads" backLabel="Leads" />
  if (!d) return page.failed ? <Offline show /> : <Loading />
  return <NichePage key={d.St.state} d={d} reload={page.reload} failed={page.failed} />
}

function NichePage({ d, reload, failed }: { d: NicheData; reload: () => Promise<void>; failed: boolean }) {
  const St = d.St
  const niches = d.F.niches ?? []
  const closed = St.state === 'failed' || St.state === 'cancelled'
  const base = `/api/leads/niches/${encodeURIComponent(St.id)}`
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const [queries, setQueries] = useState<Record<string, string[]>>(() => Object.fromEntries(niches.map((n) => [n.id, [...(n.queries ?? []), ...((n.queries ?? []).length < 3 ? [''] : [])]])))
  const [errors, setErrors] = useState<FieldErrors>({})
  const [busy, setBusy] = useState(false)
  const [started, setStarted] = useState<RunStarted | null>(null)
  const on = niches.filter((n) => picked.has(n.id))
  // A niche with one query is searched twice: 4 to 20 minute videos, and longer ones.
  const q = on.reduce((s, n) => s + Math.max(2, (queries[n.id] ?? []).filter((x) => x.trim()).length), 0)
  const calls = q * d.PagesPerQuery

  async function run(e: FormEvent) {
    e.preventDefault()
    if (!on.length || on.length > d.MaxNiches) return
    setBusy(true)
    setErrors({})
    const body = { niches: on.map((n) => ({ label: n.label, about: n.about, queries: (queries[n.id] ?? []).map((x) => x.trim()).filter(Boolean) })), niche_file_id: St.id }
    const r = await send<RunStarted>('POST', '/api/leads/runs', body)
    if (r.ok && r.body.run_id && needsNotice(r.body)) return setStarted(r.body)
    if (r.ok && r.body.run_id) return navigate(`/leads/runs/${encodeURIComponent(r.body.run_id)}`)
    setBusy(false)
    const es = errorsOf(r, 'Iris could not start the run. Try again.')
    setErrors({ form: Object.values(es).join(' ') })
  }

  return (
    <>
      {started && <NicheNotice run={started} onClose={() => navigate(`/leads/runs/${encodeURIComponent(started.run_id!)}`)} />}
      <Ticker label="Niche file" what={`${St.file_name ? St.file_name + ' · ' : ''}${St.format}${St.focus ? ` · Note for the AI: “${St.focus}”` : ''}`} live={!d.Terminal} />
      <Offline show={failed} />
      <div className="wrap">
        <Reveal className={'hero' + (closed ? ' closed' : '')}>
          <div>
            <Item>
              <Eyebrow live={!d.Terminal} tone={closed ? 'err' : undefined}>
                {word(d, 'file', St.state)}
              </Eyebrow>
            </Item>
            <Item as="h1" className="sm">
              {St.title}
            </Item>
            <Item as="p" className="detail">
              {St.state === 'done'
                ? niches.length
                  ? 'Niches found: tick the ones to search YouTube for'
                  : 'No niches found'
                : St.state === 'finding_niches'
                  ? St.progress.total > 1
                    ? `The AI is finding niches: ${St.progress.done} of ${St.progress.total} parts done…`
                    : 'The AI is finding niches…'
                  : word(d, 'file', St.state)}
            </Item>
          </div>
          <Item>{St.state === 'done' ? <Big n={niches.length} unit={niches.length === 1 ? 'niche' : 'niches'} /> : <span />}</Item>
        </Reveal>
        <Route
          label="From niches to leads"
          steps={['Niches', 'Search YouTube', 'Qualify', 'Score', 'Contacts', 'Review'].map((n, i) => ({ Name: n, Detail: i === 0 && St.state === 'done' ? `${niches.length} found` : '', State: i === 0 ? 'current' : 'todo' }))}
        />
        <div className="meta">
          <span>
            {St.file_name && `${St.file_name} · `}
            {St.format} · State: <strong>{word(d, 'file', St.state)}</strong>
          </span>
          {d.Busy && (
            <span className="acts">
              <button
                type="button"
                className="btn sm ghost"
                onClick={async () => {
                  await send('POST', base + '/cancel')
                  reload()
                }}
              >
                Cancel
              </button>
            </span>
          )}
        </div>
        {!d.Terminal && (
          <p className="muted" aria-live="polite" style={{ paddingTop: 18 }}>
            Working… This page updates by itself.
          </p>
        )}
        {(d.Notes?.length ?? 0) > 0 && (
          <div style={{ paddingTop: 22 }}>
            <Notes notes={d.Notes} />
          </div>
        )}

        {niches.length > 0 ? (
          <form onSubmit={run} noValidate className="sec" aria-label="Choose niches to run">
            <ul className="topics" style={{ marginTop: 0 }}>
              {niches.map((n, i) => {
                const pid = `p-${n.id}`
                return (
                  <InView as="li" key={n.id} className={'topic' + (picked.has(n.id) ? ' picked' : '')} delay={Math.min(i, 6) * 0.04}>
                    <input type="checkbox" className="box" id={pid} checked={picked.has(n.id)} aria-label={`Run ${n.label}`} style={{ marginTop: 3 }} onChange={() => setPicked((p) => (p.has(n.id) ? (p.delete(n.id), new Set(p)) : new Set(p.add(n.id))))} />
                    <div style={{ minWidth: 0, gridColumn: '2 / -1' }}>
                      <label className="name" htmlFor={pid}>
                        {n.label}
                      </label>
                      {n.about && <p className="desc">{n.about}</p>}
                      <div className="niche-q">
                        {(queries[n.id] ?? []).map((v, j) => (
                          <input
                            key={j}
                            type="text"
                            className="input"
                            maxLength={100}
                            value={v}
                            placeholder={j >= (n.queries ?? []).length ? 'Another query (optional)' : undefined}
                            aria-label={j >= (n.queries ?? []).length ? `Another search query for ${n.label}` : `Search query ${j + 1} for ${n.label}`}
                            onChange={(e) => setQueries((qs) => ({ ...qs, [n.id]: qs[n.id].map((x, k) => (k === j ? e.target.value : x)) }))}
                          />
                        ))}
                      </div>
                    </div>
                  </InView>
                )
              })}
            </ul>
            <div className="dock">
              <span className="sel" aria-live="polite">
                {on.length ? `${on.length} ticked` : 'None ticked'}
              </span>
              <motion.button type="submit" className="btn primary" disabled={busy || !on.length || on.length > d.MaxNiches} whileTap={{ scale: 0.96 }}>
                {on.length ? `Run ${on.length} ${on.length === 1 ? 'niche' : 'niches'}` : 'Run selected'} <Arrow />
              </motion.button>
              <span className="msg">
                {on.length
                  ? `At most ${calls} search calls${d.SearchLeft >= 0 ? ` of the ${d.SearchLeft} left today` : ''}${d.SearchLeft >= 0 && calls > d.SearchLeft ? '; the run waits for the reset at midnight Pacific and goes on by itself.' : '.'}${on.length > d.MaxNiches ? ` Tick at most ${d.MaxNiches}.` : ''}`
                  : `Tick up to ${d.MaxNiches} niches. Each query uses ${d.PagesPerQuery} of YouTube's 100 daily search calls${d.SearchLeft >= 0 ? `; ${d.SearchLeft} are left today` : ''}.`}
              </span>
              {errors.form && (
                <span className="msg err" role="alert">
                  {errors.form}
                </span>
              )}
            </div>
          </form>
        ) : (
          d.Terminal && (
            <p className="empty">
              {St.state === 'done' ? 'The AI found no niches in this document. Try Find niches again with a note, or type niches on the Leads page.' : 'No niches yet.'}
            </p>
          )
        )}

        {d.Terminal && <FileTools d={d} base={base} reload={reload} />}
      </div>
    </>
  )
}

function FileTools({ d, base, reload }: { d: NicheData; base: string; reload: () => Promise<void> }) {
  const [focus, setFocus] = useState(d.St.focus)
  const [errors, setErrors] = useState<FieldErrors>({})
  const [armed, press] = useArmed()
  const [msg, setMsg] = useState('')

  async function again(e: FormEvent) {
    e.preventDefault()
    setErrors({})
    const r = await send('POST', base + '/rerun', { focus })
    if (r.ok) return reload()
    setErrors(errorsOf(r, 'That did not work. Try again.'))
  }
  async function del() {
    if (!press()) {
      setMsg('Delete this file? Leads it found keep their niche names.')
      return
    }
    const r = await send('DELETE', base)
    if (r.ok) return navigate('/leads')
    setMsg(errorsOf(r, 'The file could not be deleted.').form ?? 'The file could not be deleted.')
  }
  return (
    <InView as="section" className="sec">
      <div className="sh">
        <Eyebrow>This file</Eyebrow>
      </div>
      <form onSubmit={again} noValidate className="form-stack" style={{ marginTop: 0, maxWidth: 640 }}>
        <div className="field">
          <label htmlFor="nfocus">
            Find niches again <span className="opt">(optional new note for the AI)</span>
          </label>
          <textarea id="nfocus" className="input" rows={2} maxLength={500} value={focus} onChange={(e) => setFocus(e.target.value)} />
          <p className="err">{errors.focus}</p>
        </div>
        <p className="err" role="alert">
          {errors.form}
        </p>
        <p className="btns">
          <button type="submit" className="btn sm" disabled={!d.LLMOK}>
            Find niches again
          </button>
          <button type="button" className={'btn sm ' + (armed ? 'danger' : 'ghost')} onClick={del}>
            {armed ? 'Yes, delete it' : 'Delete this file'}
          </button>
          <span className="small muted" role="status">
            {msg || 'Leads it found keep their niche names.'}
          </span>
        </p>
      </form>
    </InView>
  )
}
