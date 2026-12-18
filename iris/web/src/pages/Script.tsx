import { AnimatePresence, motion } from 'motion/react'
import { useEffect, useMemo, useState } from 'react'
import { usePublish } from '../App'
import { clock, count, errorsOf, kindWord, ownFile, plural, send, setTitle, useArmed, usePage, useStored, when, word, type FieldErrors } from '../lib'
import { Link, navigate } from '../router'
import type { Excerpt, ScriptData, Settings, TopicRow } from '../types'
import { Arrow, Icon } from '../ui/icons'
import { Disclosure, InView, Item, Reveal } from '../ui/motion'
import { defaultSettings, fromSettings, MediaRows, settingsErrorKeys, SizeFields, SourceList, toSettings, type SettingsState } from '../ui/settings'
import { Banner, Big, Eyebrow, Loading, Missing, Offline, Route, Ticker } from '../ui/shell'


export function Script({ id }: { id: string }) {
  // While the script is read, poll every 3 s; afterwards every 5 s while a
  // search from it, or a search of a whole category, is running.
  const page = usePage<ScriptData>(`/api/ui/scripts/${encodeURIComponent(id)}`, 3000, (d) => !d.Terminal || d.BatchOn || (d.Topics ?? []).concat(d.Hidden ?? []).some((t) => (t.Runs ?? []).some((r) => r.Running)))
  const publish = usePublish()
  const d = page.data
  useEffect(() => {
    if (d) publish(d)
  }, [d, publish])
  useEffect(() => {
    if (d) setTitle(d.S.title)
  }, [d])
  if (page.missing) return <Missing what="script" back="/scripts" backLabel="All scripts" />
  if (!d) return page.failed ? <Offline show /> : <Loading />
  return <ScriptPage d={d} reload={page.reload} failed={page.failed} />
}

function ScriptPage({ d, reload, failed }: { d: ScriptData; reload: () => Promise<void>; failed: boolean }) {
  const S = d.S,
    St = d.St
  const topics = d.Topics ?? []
  const hidden = d.Hidden ?? []
  const api = `/api/scripts/${encodeURIComponent(S.id)}`
  const detail =
    St.state === 'done'
      ? !d.D.topics
        ? 'No topics yet'
        : d.Searched
          ? `${d.Searched} of ${topics.length} topics searched · ${count(d.Clips, 'clip', 'clips')}, ${count(d.Images, 'image', 'images')} so far`
          : 'Topics found: tick the ones you want footage for'
      : St.state === 'extracting'
        ? 'Reading the file…'
        : St.state === 'finding_topics'
          ? St.progress.total > 1
            ? `The AI is finding topics: ${St.progress.done} of ${St.progress.total} parts done…`
            : 'The AI is finding topics…'
          : word(d, 'script', St.state)
  const next = St.state === 'done' && topics.length ? (!d.Searched ? 'Tick topics and search' : d.Running ? 'Footage lands on each topic' : 'Open a search to review it') : ''

  // Settings for every search from this page, remembered per script.
  const base = useMemo(() => defaultSettings(d.Defaults, d.Sources), [d.Defaults, d.Sources])
  const [stored, store] = useStored<Partial<Settings> | null>(`iris.script.${S.id}.settings`, null)
  const st = useMemo(() => fromSettings(base, stored), [base, stored])
  const setSt = (x: SettingsState) => store(toSettings(x, d.Sources))
  const [settingsOpen, setSettingsOpen] = useState(false)

  // Filters change only what is shown.
  const [kinds, setKinds] = useState<string[]>([])
  const [lit, setLit] = useState(false)
  const [fresh, setFresh] = useState(false)
  const [minImp, setMinImp] = useState(1)
  const [order, setOrder] = useState<'script' | 'imp'>('script')
  const [q, setQ] = useState('')
  const [picked, setPicked] = useState<Set<string>>(new Set())
  const [errors, setErrors] = useState<FieldErrors>({})
  const [msg, setMsg] = useState('')
  const [busy, setBusy] = useState(false)

  const shown = useMemo(() => {
    const ql = q.trim().toLowerCase()
    const out = topics.filter((t) => (!kinds.length || kinds.includes(t.kind)) && (!lit || t.literal) && (!fresh || !t.Searched) && t.importance >= minImp && (!ql || t.label.toLowerCase().includes(ql)))
    return order === 'imp' ? [...out].sort((a, b) => b.importance - a.importance) : out
  }, [topics, kinds, lit, fresh, minImp, order, q])
  const pickedN = picked.size
  const allShownPicked = shown.length > 0 && shown.every((t) => picked.has(t.id))
  const someShownPicked = shown.some((t) => picked.has(t.id))
  const toggle = (id: string) => setPicked((p) => (p.has(id) ? (p.delete(id), new Set(p)) : new Set(p.add(id))))

  const searchAllTopics = kinds.length ? topics.filter((t) => kinds.includes(t.kind) && !t.Searched) : []
  const [allArmed, pressAll, disarmAll] = useArmed(6000)

  function showErrs(errs: FieldErrors) {
    setErrors(errs)
    if (Object.keys(errs).some((k) => settingsErrorKeys.includes(k) || ['media_types', 'sources', 'max_results'].includes(k))) setSettingsOpen(true)
  }

  async function search(ids: string[]) {
    setErrors({})
    setBusy(true)
    setMsg(`Starting ${count(ids.length, 'search', 'searches')}…`)
    const r = await send<{ request_ids?: string[] }>('POST', api + '/search', { topic_ids: ids, settings: toSettings(st, d.Sources) })
    setBusy(false)
    setMsg('')
    if (r.ok) {
      setPicked((p) => new Set([...p].filter((x) => !ids.includes(x))))
      reload()
      return
    }
    showErrs(errorsOf(r, 'The search could not start.'))
    if (r.body.request_ids?.length) reload()
  }

  async function searchAll() {
    if (!pressAll()) {
      setMsg(`Start ${searchAllTopics.length} searches, ${d.MaxBatch} at a time, each batch after the last has finished? Topics already searched are skipped. Choose again to start.`)
      return
    }
    setErrors({})
    setBusy(true)
    setMsg('Starting…')
    const r = await send('POST', api + '/search_all', { kinds, settings: toSettings(st, d.Sources) })
    setBusy(false)
    setMsg('')
    if (r.ok) return reload()
    showErrs(errorsOf(r, 'The searches could not start.'))
  }
  useEffect(() => {
    if (!allArmed) setMsg((m) => (m.startsWith('Start ') ? '' : m))
  }, [allArmed])

  const hint =
    pickedN > d.MaxBatch ? `Choose at most ${d.MaxBatch} topics at a time.` : pickedN || kinds.length ? '' : 'Tick topics to search them, or pick a category above to search all of it.'
  const allLabel = d.BatchOn
    ? 'Searching a category…'
    : !kinds.length
      ? 'Search all in a category'
      : !searchAllTopics.length
        ? 'Every chosen topic has been searched'
        : allArmed
          ? `Yes, search ${searchAllTopics.length}`
          : `Search all ${searchAllTopics.length} ${kinds.map(kindWord).join(', ')} ${plural(searchAllTopics.length, 'topic', 'topics')}${searchAllTopics.length > d.MaxBatch ? ` (${Math.ceil(searchAllTopics.length / d.MaxBatch)} batches)` : ''}`

  return (
    <>
      <Ticker label="Script" what={`${S.file_name ? S.file_name + ' · ' : ''}${S.format}${d.D.segments ? ` · ${count(d.D.segments, 'part', 'parts')}` : ''}${S.focus ? ` · Note for the AI: “${S.focus}”` : ''}`} live={!d.Terminal} />
      <Offline show={failed} />
      <div className="wrap">
        <Reveal className={'hero' + (d.Closed ? ' closed' : '')}>
          <div>
            <Item>
              <Eyebrow live={!d.Terminal || d.Running > 0} tone={d.Closed ? 'err' : undefined}>
                {word(d, 'script', St.state)}
              </Eyebrow>
            </Item>
            <Item as="h1" className="sm">
              {S.title}
            </Item>
            <Item as="p" className="detail">
              {detail}
            </Item>
            {next && (
              <Item>
                <p className="muted" style={{ marginTop: 18 }}>
                  Then: <b style={{ color: 'var(--text)', fontWeight: 550 }}>{next}</b>
                </p>
              </Item>
            )}
          </div>
          <Item>{d.D.topics ? <Big n={topics.length} unit={plural(topics.length, 'topic', 'topics')} /> : <span />}</Item>
        </Reveal>
        <Route steps={d.Route} label="From script to footage" />

        <div className="meta">
          <span>
            {S.file_name && `${S.file_name} · `}
            {S.format} · added {when(S.created_at)}
          </span>
          {!d.Terminal && <CancelScript api={api} reload={reload} />}
        </div>
        {!d.Terminal && (
          <p className="muted" aria-live="polite" style={{ paddingTop: 18 }}>
            {St.state === 'queued' ? 'Waiting for its turn…' : detail} This page updates by itself.
          </p>
        )}
        {(St.notes?.length ?? 0) > 0 && (
          <ul className="notes" aria-label="Notes" style={{ paddingTop: 18 }}>
            {St.notes!.map((n, i) => (
              <li key={i} className={n.level}>
                {n.message}
              </li>
            ))}
          </ul>
        )}
        {d.Batch && <BatchStrip d={d} api={api} reload={reload} />}
        {!d.Available && (
          <div style={{ marginTop: 22 }}>
            <Banner>{d.Why}</Banner>
          </div>
        )}

        {d.D.topics && (
          <>
            <InView as="div" className="panel" style={{ marginTop: 32 }}>
              <Disclosure title="Search settings" summary={settingsLine(st, d)} open={settingsOpen} onOpen={setSettingsOpen} className="disc">
                <MediaRows st={st} set={setSt} per=" per topic" errors={errors} />
                <SourceList st={st} set={setSt} sources={d.Sources} errors={errors} />
                <SizeFields st={st} set={setSt} errors={errors} />
                <p>
                  <button type="button" className="btn sm ghost" onClick={() => store(null)}>
                    Back to the defaults
                  </button>
                </p>
              </Disclosure>
            </InView>

            <section className="sec" id="topics" aria-labelledby="h-topics">
              <div className="sh">
                <Eyebrow>Topics</Eyebrow>
                <span className="end small muted">
                  {topics.length} found{d.Searched ? ` · ${d.Searched} searched` : ''}
                  {hidden.length ? ` · ${hidden.length} more below` : ''}
                </span>
              </div>
              <h2 id="h-topics" className="vh">
                Topics
              </h2>
              {topics.length > 0 ? (
                <>
                  <div role="group" aria-label="Filter and sort topics">
                    <div className="toolbar">
                      {(d.Kinds ?? []).map((k) => (
                        <motion.button key={k} type="button" className="chip" aria-pressed={kinds.includes(k)} whileTap={{ scale: 0.94 }} onClick={() => (disarmAll(), setKinds((ks) => (ks.includes(k) ? ks.filter((x) => x !== k) : [...ks, k])))}>
                          {kindWord(k)}
                          <span className="n">{topics.filter((t) => t.kind === k).length}</span>
                        </motion.button>
                      ))}
                    </div>
                    <div className="toolbar">
                      <label className="inl">
                        <input
                          type="checkbox"
                          className="box"
                          checked={allShownPicked}
                          ref={(el) => {
                            if (el) el.indeterminate = someShownPicked && !allShownPicked
                          }}
                          onChange={(e) => setPicked((p) => {
                            const n = new Set(p)
                            shown.forEach((t) => (e.target.checked ? n.add(t.id) : n.delete(t.id)))
                            return n
                          })}
                        />
                        Tick all shown
                      </label>
                      <span className="sep" aria-hidden="true" />
                      <label className="inl">
                        <input type="checkbox" className="box" checked={fresh} onChange={(e) => setFresh(e.target.checked)} />
                        Not searched yet
                      </label>
                      <label className="inl">
                        <input type="checkbox" className="box" checked={lit} onChange={(e) => setLit(e.target.checked)} />
                        Literal only
                      </label>
                      <label className="vh" htmlFor="min-imp">
                        Minimum importance
                      </label>
                      <select id="min-imp" className="input" value={minImp} onChange={(e) => setMinImp(Number(e.target.value))}>
                        <option value={1}>Any importance</option>
                        <option value={2}>2 dots and up</option>
                        <option value={3}>3 dots and up</option>
                        <option value={4}>4 dots and up</option>
                        <option value={5}>5 dots</option>
                      </select>
                      <label className="vh" htmlFor="order">
                        Order
                      </label>
                      <select id="order" className="input" value={order} onChange={(e) => setOrder(e.target.value as 'script' | 'imp')}>
                        <option value="script">Script order</option>
                        <option value="imp">Most important first</option>
                      </select>
                      <label className="vh" htmlFor="q">
                        Filter topics by name
                      </label>
                      <input id="q" className="input search" type="search" placeholder="Filter by name" value={q} onChange={(e) => setQ(e.target.value)} />
                      <span className="muted small" aria-live="polite">
                        {shown.length === topics.length ? '' : `${shown.length} of ${topics.length} shown`}
                      </span>
                    </div>
                  </div>
                  <motion.ul className="topics" layout>
                    <AnimatePresence initial={false}>
                      {shown.map((t) => (
                        <Topic key={t.id} t={t} d={d} api={api} picked={picked.has(t.id)} toggle={toggle} search={search} busy={busy} />
                      ))}
                    </AnimatePresence>
                  </motion.ul>
                  {shown.length === 0 && <p className="empty">No topic matches these filters.</p>}
                </>
              ) : (
                <p className="empty">{hidden.length ? 'Every topic is below the importance cut; see More topics.' : 'The AI found no topics that can be searched for as footage. Try Find topics again, below, with a note.'}</p>
              )}
              {hidden.length > 0 && (
                <div style={{ marginTop: 28 }}>
                  <Disclosure title={`More topics (${hidden.length})`} summary="the AI rated these less important">
                    <ul className="topics" style={{ marginTop: 0 }}>
                      {hidden.map((t) => (
                        <Topic key={t.id} t={t} d={d} api={api} picked={picked.has(t.id)} toggle={toggle} search={search} busy={busy} />
                      ))}
                    </ul>
                  </Disclosure>
                </div>
              )}

              {d.Terminal && (
                <div className="dock" role="region" aria-label="Search the ticked topics">
                  <span className="sel" aria-live="polite">
                    {pickedN ? `${pickedN} ticked` : 'No topics ticked'}
                  </span>
                  <motion.button type="button" className="btn primary" disabled={busy || pickedN === 0 || pickedN > d.MaxBatch} whileTap={{ scale: 0.96 }} onClick={() => search([...picked])}>
                    <Icon name="search" />
                    {pickedN ? `Search ${count(pickedN, 'topic', 'topics')}` : 'Search selected'}
                  </motion.button>
                  <motion.button type="button" className={'btn ' + (allArmed ? 'primary' : 'ghost')} disabled={busy || d.BatchOn || searchAllTopics.length === 0} whileTap={{ scale: 0.96 }} onClick={searchAll}>
                    <Icon name="search" />
                    {allLabel}
                  </motion.button>
                  <span className="msg" role="status">
                    {msg || hint}
                  </span>
                  {(errors.topic_ids || errors.kinds || errors.form || errors.media_types || errors.sources) && (
                    <span className="msg err" role="alert">
                      {[errors.topic_ids, errors.kinds, errors.form, errors.media_types, errors.sources].filter(Boolean).join(' ')}
                    </span>
                  )}
                </div>
              )}
            </section>
          </>
        )}

        {d.Terminal && <ScriptTools d={d} api={api} reload={reload} />}
      </div>
    </>
  )
}

function settingsLine(st: SettingsState, d: ScriptData): string {
  const parts: string[] = []
  if (st.video) parts.push(`up to ${st.maxVideo} videos`)
  if (st.image) parts.push(`up to ${st.maxImage} images`)
  if (!st.video && !st.image) parts.push('no media chosen')
  const n = toSettings(st, d.Sources).sources.length
  parts.push(count(n, 'source', 'sources'))
  parts.push(st.orientation === 'any' ? 'any orientation' : st.orientation)
  if (st.video) parts.push(`clips ${st.clipMin}–${st.clipMax} s`)
  return parts.join(' · ') + ', per topic'
}

function Topic({ t, d, api, picked, toggle, search, busy }: { t: TopicRow; d: ScriptData; api: string; picked: boolean; toggle: (id: string) => void; search: (ids: string[]) => void; busy: boolean }) {
  const [open, setOpen] = useState(false)
  const [all, setAll] = useState<Excerpt[] | null>(null)
  const [loading, setLoading] = useState(false)
  const segs = t.segments ?? []
  const excerpts = all ?? t.Excerpts ?? []
  const pid = `pick-${t.id}`

  async function showAll() {
    setLoading(true)
    const out: Excerpt[] = []
    for (let i = 0; i < segs.length; i += 20) {
      try {
        const r = await fetch(`${api}/segments?ids=${segs.slice(i, i + 20).join(',')}`)
        if (!r.ok) break
        out.push(...((await r.json()).segments as Excerpt[]))
      } catch {
        break
      }
    }
    setLoading(false)
    if (out.length) setAll(out)
  }

  return (
    <motion.li layout className={'topic' + (picked ? ' picked' : '')} initial={{ opacity: 0, y: 10 }} animate={{ opacity: 1, y: 0 }} exit={{ opacity: 0, scale: 0.98 }} transition={{ duration: 0.35 }}>
      <input type="checkbox" className="box" id={pid} checked={picked} onChange={() => toggle(t.id)} aria-label={`Choose ${t.label}`} style={{ marginTop: 3 }} />
      <div style={{ minWidth: 0 }}>
        <div className="head">
          <label className="name" htmlFor={pid}>
            {t.label}
          </label>
          <span className="lic">{kindWord(t.kind)}</span>
          {!t.literal && (
            <span className="lic flag" title="The footage would illustrate an idea, not show something the script names">
              Illustrative
            </span>
          )}
          <span className="imp" role="img" aria-label={`Importance ${t.importance} of 5`} title={`Importance ${t.importance} of 5`}>
            {[0, 1, 2, 3, 4].map((i) => (
              <i key={i} className={i < t.importance ? 'on' : ''} />
            ))}
          </span>
        </div>
        <p className="desc">{t.description}</p>
        <p className="terms">Search terms: {t.search_terms}</p>
        {excerpts.length > 0 ? (
          <div className="where">
            <button type="button" aria-expanded={open} onClick={() => setOpen(!open)}>
              Where in the script <span className="muted">{count(segs.length, 'place', 'places')}</span>
              <Icon name="chevron" />
            </button>
            <AnimatePresence initial={false}>
              {open && (
                <motion.div initial={{ height: 0, opacity: 0 }} animate={{ height: 'auto', opacity: 1 }} exit={{ height: 0, opacity: 0 }} style={{ overflow: 'hidden' }}>
                  {excerpts.map((x) => (
                    <blockquote key={x.id}>
                      {x.time !== undefined && <span className="t">{clock(x.time)}</span>}
                      {x.text}
                    </blockquote>
                  ))}
                  {!all && t.More > 0 && (
                    <p style={{ marginTop: 10 }}>
                      <button type="button" className="btn sm ghost" disabled={loading} onClick={showAll}>
                        {loading ? 'Loading…' : `Show all ${segs.length} places`}
                      </button>
                    </p>
                  )}
                </motion.div>
              )}
            </AnimatePresence>
          </div>
        ) : (
          <p className="where muted small">No location in the script.</p>
        )}
      </div>
      <div className="acts">
        <motion.button type="button" className={'btn sm ' + (t.Searched ? 'ghost' : 'primary')} disabled={busy || !d.Terminal} whileTap={{ scale: 0.95 }} onClick={() => search([t.id])}>
          <Icon name="search" />
          {t.Searched ? 'Search again' : 'Search'}
        </motion.button>
        <Link className="btn sm ghost" href={`/?from_script=${encodeURIComponent(t.ScriptID)}&topic=${encodeURIComponent(t.id)}`}>
          Edit first
        </Link>
      </div>
      {(t.Runs?.length ?? 0) > 0 && (
        <ul className="runs full" aria-label="Searches from this topic">
          {t.Runs!.map((r) => (
            <li key={r.request_id}>
              {r.state === 'deleted' ? (
                <span className="run">
                  <span className="state">Deleted</span>
                  <span className="muted">This search was deleted.</span>
                </span>
              ) : (
                <Link className="run" href={`/requests/${encodeURIComponent(r.request_id)}`}>
                  <span className="thumbs">
                    {(r.Thumbs ?? []).map(ownFile).filter(Boolean).length ? (
                      (r.Thumbs ?? [])
                        .map(ownFile)
                        .filter((u): u is string => !!u)
                        .map((u) => <img key={u} src={u} alt="" loading="lazy" />)
                    ) : (
                      <span className="no">
                        <Icon name={r.Running ? 'search' : 'finish'} />
                      </span>
                    )}
                  </span>
                  <span className="info">
                    <span className={'state ' + (r.Running ? 'running' : r.state === 'done' ? 'done' : r.state === 'failed' ? 'failed' : '')}>
                      {r.Running && <span className="dot live" aria-hidden="true" />}
                      {word(d, 'state', r.state)}
                    </span>
                    <span>
                      {r.clips || r.images
                        ? [r.clips ? count(r.clips, 'clip', 'clips') : '', r.images ? count(r.images, 'image', 'images') : ''].filter(Boolean).join(' · ')
                        : r.Running
                          ? 'Nothing yet'
                          : 'Nothing usable'}
                    </span>
                    <span className="muted">{when(r.created_at)}</span>
                  </span>
                  <span className="open">
                    {r.Running ? 'Watch it run' : r.clips || r.images ? 'Review footage' : 'See why'} <Arrow />
                  </span>
                </Link>
              )}
            </li>
          ))}
        </ul>
      )}
    </motion.li>
  )
}

function BatchStrip({ d, api, reload }: { d: ScriptData; api: string; reload: () => Promise<void> }) {
  const b = d.Batch!
  const kinds = b.kinds.map(kindWord).join(', ')
  const [busy, setBusy] = useState(false)
  const title = d.BatchOn ? `Searching every ${kinds} topic` : b.state === 'done' ? `Searched every ${kinds} topic` : `Search of every ${kinds} topic ${b.state === 'cancelled' ? 'cancelled' : 'stopped'}`
  const batchNo = (b.current?.length ?? 0) > 0 || b.batch_no >= b.batches ? b.batch_no : b.batch_no + 1
  return (
    <motion.div className={'batch' + (d.BatchOn ? ' on' : '')} role="status" layout initial={{ opacity: 0 }} animate={{ opacity: 1 }}>
      <span className={'dot' + (d.BatchOn ? ' live' : b.state === 'done' ? ' t-ok' : ' t-off')} aria-hidden="true" />
      <span>
        <b>{title}</b>
        <span className="muted small" style={{ display: 'block' }}>
          {b.started} of {b.total} searches started
          {d.BatchOn && ` · batch ${batchNo} of ${b.batches}, ${b.batch_size} at a time; the next batch starts when this one has finished`}
          {b.message && ` · ${b.message}`}
        </span>
      </span>
      {d.BatchOn && (
        <button
          type="button"
          className="btn sm ghost"
          disabled={busy}
          onClick={async () => {
            setBusy(true)
            await send('POST', api + '/search_all/cancel')
            setBusy(false)
            reload()
          }}
        >
          Stop after this batch
        </button>
      )}
    </motion.div>
  )
}

function CancelScript({ api, reload }: { api: string; reload: () => Promise<void> }) {
  const [msg, setMsg] = useState('')
  return (
    <span className="acts">
      <span className="small muted" role="status">
        {msg}
      </span>
      <button
        type="button"
        className="btn sm ghost"
        disabled={!!msg}
        onClick={async () => {
          setMsg('Cancelling…')
          await send('POST', api + '/cancel')
          reload()
        }}
      >
        Cancel
      </button>
    </span>
  )
}

function ScriptTools({ d, api, reload }: { d: ScriptData; api: string; reload: () => Promise<void> }) {
  const [focus, setFocus] = useState(d.S.focus)
  const [errors, setErrors] = useState<FieldErrors>({})
  const [busy, setBusy] = useState(false)
  const [armed, press] = useArmed()
  const [delMsg, setDelMsg] = useState('')

  async function rerun() {
    setBusy(true)
    setErrors({})
    const r = await send('POST', api + '/topics/rerun', { focus })
    setBusy(false)
    if (r.ok) {
      window.scrollTo({ top: 0, behavior: 'smooth' })
      return reload()
    }
    setErrors(errorsOf(r, 'Could not start.'))
  }
  async function del() {
    if (!press()) {
      setDelMsg('Delete this script and its topics? Searches already started are kept.')
      return
    }
    setBusy(true)
    const r = await send('DELETE', api)
    if (r.ok) return navigate('/scripts')
    setBusy(false)
    setDelMsg(r.body.error || (r.status === 409 ? 'Cancel the script first.' : 'The script could not be deleted.'))
  }
  useEffect(() => {
    if (!armed) setDelMsg((m) => (m.startsWith('Delete this') ? '' : m))
  }, [armed])

  return (
    <InView as="section" className="sec" aria-labelledby="h-tools">
      <div className="sh">
        <Eyebrow>This script</Eyebrow>
      </div>
      <h2 id="h-tools" className="vh">
        This script
      </h2>
      {d.HasText && (
        <Disclosure title="Find topics again" summary="with a different note for the AI">
          <div className="field">
            <label htmlFor="refocus">
              Note for the AI <span className="opt">(optional)</span>
            </label>
            <textarea id="refocus" className="input" rows={2} maxLength={500} value={focus} onChange={(e) => setFocus(e.target.value)} />
            <p className="err">{errors.focus}</p>
          </div>
          <p className="err" role="alert">
            {errors.form}
          </p>
          <p className="btns">
            <button type="button" className="btn sm" disabled={busy} onClick={rerun}>
              Find topics again
            </button>
            <span className="muted small">Searches already started are kept.</span>
          </p>
        </Disclosure>
      )}
      <div className="disc" style={{ paddingTop: 18 }}>
        <p className="btns">
          <button type="button" className={'btn sm ' + (armed ? 'danger' : 'ghost')} disabled={busy} onClick={del}>
            {armed ? 'Yes, delete it' : 'Delete script'}
          </button>
          <span className="small muted" role="status">
            {delMsg}
          </span>
        </p>
      </div>
    </InView>
  )
}
