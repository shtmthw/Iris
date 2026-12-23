import { motion } from 'motion/react'
import { createContext, useContext, useEffect, useMemo, useRef, useState } from 'react'
import { usePublish } from '../App'
import { day, errorsOf, linkText, safeHref, send, setTitle, subs, typing, usePage, when, word } from '../lib'
import type { LeadRow, LeadRunData } from '../types'
import { Link } from '../router'
import { Address, CopyChip, foundOn } from '../ui/contact'
import { Arrow, Icon } from '../ui/icons'
import { InView, Item, Reveal } from '../ui/motion'
import { Big, Eyebrow, Loading, Missing, Notes, Offline, Route, Ticker } from '../ui/shell'
import { runName } from './Leads'

export function LeadRun({ id }: { id: string }) {
  const page = usePage<LeadRunData>(`/api/ui/leads/runs/${encodeURIComponent(id)}`, 5000, (d) => !d.Terminal && !typing())
  const publish = usePublish()
  const d = page.data
  useEffect(() => {
    if (d) publish(d)
  }, [d, publish])
  // No niche or email in the title: the title is "Lead run" (LEADA.md).
  useEffect(() => setTitle('Lead run'), [])
  if (page.missing) return <Missing what="lead run" back="/leads" backLabel="All runs" />
  if (!d) return page.failed ? <Offline show /> : <Loading />
  return <RunPage d={d} reload={page.reload} failed={page.failed} />
}

/** Follow is what is saved to Follow up, and the way to change it. */
interface Follow {
  has: (channel: string, value: string) => boolean
  set: (picks: { channel_id: string; value: string }[], on: boolean) => void
}
const FollowCtx = createContext<Follow>({ has: () => false, set: () => {} })

/** SaveButton saves one email or link to Follow up, or takes it off. */
function SaveButton({ r, value, what }: { r: LeadRow; value: string; what: string }) {
  const f = useContext(FollowCtx)
  const on = f.has(r.channel_id, value)
  const label = on ? `Take this ${what} off Follow up` : `Save this ${what} to Follow up`
  return (
    <motion.button type="button" className="savebtn" aria-pressed={on} aria-label={label} title={label} whileTap={{ scale: 0.85 }} onClick={() => f.set([{ channel_id: r.channel_id, value }], !on)}>
      <Icon name={on ? 'done' : 'plus'} />
    </motion.button>
  )
}

function LeadCard({ r, i, onAll }: { r: LeadRow; i: number; onAll: (r: LeadRow) => void }) {
  const mail = r.emails?.[0]
  return (
    <InView as="article" className="lc" delay={Math.min(i, 8) * 0.04}>
      <div className="lc-top">
        {r.Scored ? (
          <p className="lc-fit" title="How clearly the channel is about the topic, 0 to 100">
            <b>{r.fit}</b>
            <small>topic</small>
          </p>
        ) : (
          <p className="lc-fit lc-unscored" title="Not scored: the AI step failed for this channel. Its next run scores it.">
            <b>–</b>
            <small>not scored</small>
          </p>
        )}
        <div className="lc-name">
          <h3>
            {safeHref(r.URL) ? (
              <a href={safeHref(r.URL)} target="_blank" rel="noopener noreferrer" title={r.title}>
                {r.title}
              </a>
            ) : (
              r.title
            )}
          </h3>
          <p className="muted">
            {r.custom_url && `${r.custom_url} · `}
            {subs(r.subscribers_hidden, r.subscribers)}
            {r.country && ` · ${r.country}`}
          </p>
        </div>
        {r.Mailed && (
          <span className="mailed" title="Mailed from Follow up. New runs leave this channel out.">
            Mailed
          </span>
        )}
      </div>
      <p className="lc-style" title={r.style || undefined}>
        {r.style || <span className="muted">No style given</span>}
      </p>
      {r.verdict && (
        <p className={'lc-verdict ' + r.verdict}>
          <b>{r.verdict === 'match' ? 'Match' : 'Unsure'}</b> {r.kind}
          {(r.unconfirmed?.length ?? 0) > 0 ? ` · check: ${r.unconfirmed!.join(', ')}` : r.watched ? ` · nobody on camera in ${r.watched} watched ${r.watched === 1 ? 'video' : 'videos'}` : ''}
        </p>
      )}
      {mail ? (
        <div>
          <p className="lc-mail">
            <Address a={mail.address} />
            <CopyChip text={mail.address} />
            <SaveButton r={r} value={mail.address} what="email" />
          </p>
          {foundOn(mail.from) && <p className="lc-src">Found on {foundOn(mail.from)}</p>}
        </div>
      ) : (
        <p className="lc-mail none">No email found</p>
      )}
      <ul className="lc-links">
        {(r.Shown ?? []).filter((l) => safeHref(l.URL)).length ? (
          (r.Shown ?? [])
            .filter((l) => safeHref(l.URL))
            .map((l) => (
              <li key={l.URL}>
                <b>{l.Name}</b>
                <a href={safeHref(l.URL)} target="_blank" rel="noopener noreferrer nofollow" title={l.URL} className="ulink">
                  {l.Text}
                </a>
                <SaveButton r={r} value={l.URL} what="link" />
              </li>
            ))
        ) : (
          <li className="hint">{!mail ? "Nothing in the channel's descriptions. YouTube may show a business email on the About page." : 'No links in the descriptions.'}</li>
        )}
      </ul>
      <div className="lc-foot">
        {safeHref(r.About) && (
          <a href={safeHref(r.About)} target="_blank" rel="noopener noreferrer">
            About page <Icon name="link" />
          </a>
        )}
        {r.Hidden > 0 && (
          <button type="button" className="chip" onClick={() => onAll(r)}>
            Show all · {r.Hidden} more
          </button>
        )}
      </div>
    </InView>
  )
}

/** confirmed channels passed every check; the others are listed after them. */
const confirmed = (r: LeadRow) => r.Scored && r.verdict !== 'unsure'

function Cards({ rows, onAll }: { rows: LeadRow[]; onAll: (r: LeadRow) => void }) {
  if (!rows.length) return null
  return (
    <div className="lgrid">
      {rows.map((r, i) => (
        <LeadCard key={r.channel_id} r={r} i={i} onAll={onAll} />
      ))}
    </div>
  )
}

/** Contacts is the "Show all" sheet: every email and link of one channel. */
function Contacts({ r, onClose }: { r: LeadRow | null; onClose: () => void }) {
  const ref = useRef<HTMLDialogElement>(null)
  useEffect(() => {
    const d = ref.current
    if (!d) return
    if (r && !d.open) {
      d.showModal()
      document.documentElement.classList.add('noscroll')
      d.scrollTop = 0
    } else if (!r && d.open) d.close()
  }, [r])
  useEffect(() => {
    const d = ref.current
    if (!d) return
    const closed = () => {
      document.documentElement.classList.remove('noscroll')
      onClose()
    }
    d.addEventListener('close', closed)
    return () => d.removeEventListener('close', closed)
  }, [onClose])
  return (
    <dialog ref={ref} className="sheet" aria-labelledby="cx-title" onClick={(e) => e.target === e.currentTarget && ref.current?.close()}>
      {r && (
        <motion.div initial={{ opacity: 0, y: 16 }} animate={{ opacity: 1, y: 0 }} transition={{ duration: 0.35 }}>
          <div className="sheet-head">
            <h2 id="cx-title">{r.title}</h2>
            <button type="button" className="chip" onClick={() => ref.current?.close()} autoFocus>
              Close
            </button>
          </div>
          <div className="sheet-body">
            {(r.emails ?? []).map((e) => (
              <div key={e.address}>
                <p className="lc-mail">
                  <Address a={e.address} />
                  <CopyChip text={e.address} />
                  <SaveButton r={r} value={e.address} what="email" />
                </p>
                {foundOn(e.from) && <p className="lc-src">Found on {foundOn(e.from)}</p>}
              </div>
            ))}
            {(r.Groups ?? []).map((g) => (
              <div key={g.Kind} className="cx-lk">
                <b>{g.Name}</b>
                <span>
                  {[...(g.Links ?? []), ...(g.More ?? [])]
                    .filter((l) => safeHref(l.url))
                    .map((l) => (
                      <span key={l.url} className="cx-one">
                        <a href={safeHref(l.url)} target="_blank" rel="noopener noreferrer nofollow" className="ulink">
                          {linkText(l.url)}
                        </a>
                        <SaveButton r={r} value={l.url} what="link" />
                      </span>
                    ))}
                </span>
              </div>
            ))}
          </div>
        </motion.div>
      )}
    </dialog>
  )
}

function RunPage({ d, reload, failed }: { d: LeadRunData; reload: () => Promise<void>; failed: boolean }) {
  const R = d.R
  const closed = R.state === 'failed' || R.state === 'cancelled'
  const [filter, setFilter] = useState('')
  const [all, setAll] = useState<LeadRow | null>(null)
  const [moreErr, setMoreErr] = useState('')
  const [busy, setBusy] = useState(false)
  const [stopMsg, setStopMsg] = useState('')
  const p = R.progress
  const detail =
    word(d, 'run', R.state) +
    (R.state === 'searching' && p.total ? `: query ${p.done + 1} of ${p.total}` : R.state === 'qualifying' && p.total ? `: ${p.done} of ${p.total} channels read` : R.state === 'scoring' && p.total ? `: ${p.done} of ${p.total} channels scored` : R.state === 'watching' && p.total ? `: ${p.done} of ${p.total} channels watched` : '') +
    (R.want_emails && !d.Terminal ? ` · ${R.counts.with_email} of ${R.want_emails} emails found` : '') +
    (R.message ? ` · ${R.message}` : '')
  const batches = (d.Batches ?? []).map((b) => ({ ...b, rows: (b.Rows ?? []).filter((r) => !filter || r.Class === filter) })).filter((b) => b.rows.length)
  const cls = d.Classes ?? {}

  // ---- Follow up ----
  // What was pressed here wins over the page's data, which may be older.
  const [pressed, setPressed] = useState<Record<string, boolean>>({})
  const [saveErr, setSaveErr] = useState('')
  const key = (channel: string, value: string) => channel + ' ' + value
  const stored = useMemo(() => new Set((d.Batches ?? []).flatMap((b) => (b.Rows ?? []).flatMap((r) => (r.follow ?? []).map((f) => key(r.channel_id, f.value))))), [d])
  const follow: Follow = {
    has: (c, v) => pressed[key(c, v)] ?? stored.has(key(c, v)),
    set: async (picks, on) => {
      setSaveErr('')
      const mark = (to: boolean) => setPressed((p) => ({ ...p, ...Object.fromEntries(picks.map((x) => [key(x.channel_id, x.value), to])) }))
      mark(on)
      const r = await send('POST', '/api/leads/follow', { picks, on })
      if (r.ok) return
      mark(!on)
      setSaveErr(errorsOf(r, 'Iris could not save this. Try again.').form ?? 'Iris could not save this. Try again.')
    },
  }
  // The email each confirmed channel's card shows, when it isn't saved yet.
  const unsaved = batches.flatMap((b) => b.rows.filter(confirmed)).flatMap((r) => (r.emails?.[0] && !r.Mailed && !follow.has(r.channel_id, r.emails[0].address) ? [{ channel_id: r.channel_id, value: r.emails[0].address }] : []))

  async function stop() {
    if (!window.confirm('Stop this run? The leads found so far are kept.')) return
    setStopMsg('Stopping…')
    await send('POST', `/api/leads/runs/${encodeURIComponent(R.id)}/cancel`)
    reload()
  }
  async function more() {
    setMoreErr('')
    setBusy(true)
    const r = await send('POST', `/api/leads/runs/${encodeURIComponent(R.id)}/more`)
    setBusy(false)
    if (r.ok) return reload()
    setMoreErr(errorsOf(r, 'Iris could not start this. Try again.').form ?? 'Iris could not start this. Try again.')
  }

  return (
    <FollowCtx.Provider value={follow}>
      <Ticker label="Lead run" what={`Started ${when(R.created_at)} · ${R.Queries} ${R.Queries === 1 ? 'query' : 'queries'}`} live={!d.Terminal} />
      <Offline show={failed} />
      <div className="wrap">
        <Reveal className={'hero' + (closed ? ' closed' : '')}>
          <div>
            <Item>
              <Eyebrow live={!d.Terminal} tone={R.state === 'done' ? 'ok' : closed ? 'err' : undefined}>
                {word(d, 'run', R.state)}
              </Eyebrow>
            </Item>
            <Item as="h1" className="sm">
              {runName(R)}
            </Item>
            <Item as="p" className="detail">
              {detail}
            </Item>
            <Item>
              <p style={{ marginTop: 18 }}>
                {R.state === 'done' ? (
                  <a href="#h-leads" className="arrowlink" onClick={(e) => (e.preventDefault(), document.getElementById('h-leads')?.scrollIntoView({ behavior: 'smooth' }))}>
                    See the emails and links <Arrow down />
                  </a>
                ) : !d.Terminal ? (
                  <span className="muted">Then: {(R.batch ?? 1) > 1 ? 'New leads are added below' : 'Leads appear below as they are found'}</span>
                ) : null}
              </p>
            </Item>
          </div>
          <Item>{R.state === 'done' ? <Big n={R.counts.channels_new} unit={R.counts.channels_new === 1 ? 'new lead' : 'new leads'} /> : <Big n={R.counts.channels_found} unit={R.counts.channels_found === 1 ? 'channel' : 'channels'} />}</Item>
        </Reveal>
        <Route steps={d.Route} label="From niches to leads" />
        {!d.Terminal && (
          <div className="meta">
            <span aria-live="polite">{R.message || 'Working…'} This page updates by itself.</span>
            <span className="acts">
              <span className="small muted" role="status">
                {stopMsg}
              </span>
              <button type="button" className="btn sm ghost" onClick={stop} disabled={!!stopMsg}>
                Stop
              </button>
            </span>
          </div>
        )}
        {(d.Notes?.length ?? 0) > 0 && (
          <div style={{ paddingTop: 22 }}>
            <Notes notes={d.Notes} />
          </div>
        )}

        <section className="sec" aria-labelledby="h-leads">
          <div className="sh" style={{ flexWrap: 'wrap' }}>
            <Eyebrow>Channels · {d.Total}</Eyebrow>
            <h2 id="h-leads" className="vh">
              Channels
            </h2>
            {d.Total > 0 && (
              <span className="end toolbar" role="group" aria-label="Show channels">
                {[
                  ['', 'All', d.Total],
                  ['email', 'With email', cls.email ?? 0],
                  ['links', 'Links only', cls.links ?? 0],
                  ['nothing', 'Nothing found', cls.nothing ?? 0],
                ].map(([k, l, n]) => (
                  <motion.button key={String(k)} type="button" className="chip" aria-pressed={filter === k} whileTap={{ scale: 0.94 }} onClick={() => setFilter(String(k))}>
                    {l} <span className="n">{n}</span>
                  </motion.button>
                ))}
              </span>
            )}
          </div>
          {d.Total > 0 && (
            <div className="savebar">
              <p className="muted small">
                Press <Icon name="plus" /> to save an email or link to <Link href="/follow-up">Follow up</Link>.
              </p>
              {unsaved.length > 0 && (
                <button type="button" className="chip" onClick={() => follow.set(unsaved, true)} title="The email on every confirmed channel shown">
                  Save all emails <span className="n">{unsaved.length}</span>
                </button>
              )}
              <p className="err" role="alert">
                {saveErr}
              </p>
            </div>
          )}
          {batches.map((b) => (
            <div key={b.N}>
              {b.N > 1 && (
                <h3 className="batchhead">
                  Search {b.N} <span className="muted">· {b.rows.length} more {b.rows.length === 1 ? 'channel' : 'channels'}</span>
                </h3>
              )}
              <Cards rows={b.rows.filter(confirmed)} onAll={setAll} />
              {b.rows.some((r) => !confirmed(r)) && (
                <h3 className="batchhead">
                  Not confirmed <span className="muted">· {b.rows.filter((r) => !confirmed(r)).length} to check by hand</span>
                </h3>
              )}
              <Cards rows={b.rows.filter((r) => !confirmed(r))} onAll={setAll} />
            </div>
          ))}
          {!(d.Batches ?? []).length && <p className="empty">{d.Terminal ? 'This run added no channels.' : 'Channels appear here as they are found.'}</p>}
          {(d.Batches ?? []).length > 0 && !batches.length && <p className="empty">No channel matches this filter.</p>}
          {d.CanMore ? (
            <InView as="div" className="panel" style={{ marginTop: 32 }}>
              <p className="btns">
                <motion.button type="button" className="btn primary" disabled={busy} onClick={more} whileTap={{ scale: 0.96 }}>
                  {busy ? 'Starting…' : 'Search for more'} <Arrow />
                </motion.button>
              </p>
              <p className="muted small" style={{ marginTop: 12 }}>
                {d.MorePending > 0 ? (
                  `Checks the next ${d.MorePending} of the ${R.pending} channels this run already found and adds the ones that pass below. Uses no YouTube search calls.`
                ) : (
                  <>
                    Reads the next page of YouTube results for each query and adds the channels this run doesn't have yet below. Uses at most {d.MoreCalls} YouTube search {d.MoreCalls === 1 ? 'call' : 'calls'}
                    {d.SearchLeft >= 0 && `; ${d.SearchLeft} of 100 are left today`}.
                  </>
                )}
              </p>
              <p className="err" role="alert" style={{ marginTop: 8 }}>
                {moreErr}
              </p>
            </InView>
          ) : (
            R.state === 'done' && (
              <p className="muted" style={{ marginTop: 26 }}>
                YouTube has no more results for these searches.
              </p>
            )
          )}
        </section>

        <section className="sec">
          <div className="sh">
            <Eyebrow>Run details</Eyebrow>
          </div>
          <p className="muted" style={{ marginBottom: 18 }}>
            Started {when(R.created_at)} · {R.Queries} {R.Queries === 1 ? 'query' : 'queries'}, at most {R.max_search_calls} search calls · videos published since {day(R.published_after)}
            {(R.batch ?? 1) > 1 && ` · ${R.batch} searches`} · {word(d, 'run', R.state)}
          </p>
          <div className="scroll-x">
            <table className="tbl stack counts-tbl">
              <thead>
                <tr>
                  {['Queries searched', 'Videos found', 'Channels found', 'New to the list', 'Left out', 'Scored', 'Watched', 'With email', 'Links only', 'Nothing'].map((h) => (
                    <th key={h}>{h}</th>
                  ))}
                </tr>
              </thead>
              <tbody>
                <tr>
                  <td data-label="Queries searched">{R.counts.queries_searched}</td>
                  <td data-label="Videos found">{R.counts.videos_found}</td>
                  <td data-label="Channels found">{R.counts.channels_found}</td>
                  <td data-label="New to the list">{R.counts.channels_new}</td>
                  <td data-label="Left out">{d.Dropped?.length ? d.Dropped.join(', ') : 0}</td>
                  <td data-label="Scored">{R.counts.scored}</td>
                  <td data-label="Watched">{R.counts.watched ?? 0}</td>
                  <td data-label="With email">{R.counts.with_email}</td>
                  <td data-label="Links only">{R.counts.links_only}</td>
                  <td data-label="Nothing">{R.counts.nothing}</td>
                </tr>
              </tbody>
            </table>
          </div>
          <h3 style={{ margin: '28px 0 12px' }}>Niches</h3>
          <ul className="rows">
            {(R.niches ?? []).map((n, i) => (
              <li key={i} style={{ padding: '12px 0' }}>
                <b style={{ fontWeight: 560 }}>{n.label}</b>
                {n.about && <span className="muted"> · {n.about}</span>}
                <span className="muted small" style={{ display: 'block' }}>
                  Searched: {(n.queries ?? []).join('; ')}
                </span>
              </li>
            ))}
          </ul>
        </section>
      </div>
      <Contacts r={all} onClose={() => setAll(null)} />
    </FollowCtx.Provider>
  )
}
