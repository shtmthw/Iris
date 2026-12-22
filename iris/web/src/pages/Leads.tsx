import { motion } from 'motion/react'
import { useEffect, useMemo, useState, type FormEvent } from 'react'
import { usePublish } from '../App'
import { errorsOf, isTerminal, send, setTitle, typing, usePage, when, word, type FieldErrors } from '../lib'
import { Link, navigate } from '../router'
import type { LeadRun, LeadsData } from '../types'
import { Arrow } from '../ui/icons'
import { Hand, InView, Item, Reveal } from '../ui/motion'
import { Banner, Big, Eyebrow, Loading, Offline, Route, StateBadge, Ticker } from '../ui/shell'
import { NicheNotice, needsNotice, type RunStarted } from '../ui/popup'
import { Stepper } from '../ui/settings'
import { FilePick, ModeToggle } from '../ui/upload'

export const runName = (r: LeadRun) => {
  const ns = r.niches ?? []
  return ns.slice(0, 3).map((n) => n.label).join(', ') + (ns.length > 3 ? ` and ${ns.length - 3} more` : '')
}

export function Leads() {
  const page = usePage<LeadsData>('/api/ui/leads', 5000, (d) => d.Active && !typing())
  const publish = usePublish()
  const d = page.data
  useEffect(() => {
    if (d) publish(d)
  }, [d, publish])
  useEffect(() => setTitle('Leads'), [])
  if (!d) return page.failed ? <Offline show /> : <Loading />
  const latest = d.Runs?.[0]
  return (
    <>
      {latest ? (
        <Ticker label="Latest run" what={runName(latest)} href={`/leads/runs/${encodeURIComponent(latest.id)}`} go={word(d, 'run', latest.state)} live={!isTerminal(latest.state)} />
      ) : (
        <Ticker label="Leads" what="YouTube creators in your niches, with the contacts they publish." />
      )}
      <Offline show={page.failed} />
      <div className="wrap split">
        <Reveal>
          <Item>
            <Eyebrow live={d.Active}>YouTube leads</Eyebrow>
          </Item>
          <Item as="h1">
            Name the niche.
            <br />
            <Hand>Meet the creators.</Hand>
          </Item>
          <Item as="p" className="lede">
            Type the niches you work in. Iris finds YouTube creators in them and lists the emails and social links they publish.
          </Item>
          <Item>
            <Route
              label="How it works"
              steps={['Niches', 'Search YouTube', 'Qualify', 'Score', 'Watch', 'Contacts', 'Review'].map((n, i) => ({ Name: n, Detail: '', State: i === 0 ? 'current' : 'todo' }))}
            />
          </Item>
          {!d.LLMOK && (
            <Item>
              <div style={{ marginTop: 22 }}>
                <Banner info>{d.LLMWhy} Runs still search YouTube, and scoring waits for the AI model.</Banner>
              </div>
            </Item>
          )}
          <Item>
            <StartForm d={d} />
          </Item>
        </Reveal>
        <Reveal className="stack" delay={0.25}>
          <Item as="section">
            <div className="sh">
              <Eyebrow live={d.Active}>Runs</Eyebrow>
              <span className="end">
                <Big n={d.Total} unit={d.Total === 1 ? 'lead' : 'leads'} />
              </span>
            </div>
            {d.Runs?.length ? <RunRows d={d} /> : <p className="empty">No runs yet.</p>}
          </Item>
          {(d.Files?.length ?? 0) > 0 && (
            <InView>
              <div className="sh">
                <Eyebrow>Niche files</Eyebrow>
              </div>
              <ul className="rows">
                {d.Files!.slice(0, 10).map((f, i) => (
                  <li key={f.id}>
                    <Link href={`/leads/niches/${encodeURIComponent(f.id)}`} className="rowlink">
                      <span className="n">{String(i + 1).padStart(2, '0')}</span>
                      <span style={{ minWidth: 0 }}>
                        <span className="t" style={{ display: 'block' }}>
                          {f.title}
                        </span>
                        <span className="m">
                          {when(f.created_at)} · {f.format}
                        </span>
                      </span>
                      <span className="side">
                        <StateBadge state={f.state} words={d.Words.file} />
                        <Arrow />
                      </span>
                    </Link>
                  </li>
                ))}
              </ul>
            </InView>
          )}
        </Reveal>
      </div>
    </>
  )
}

function RunRows({ d }: { d: LeadsData }) {
  const [older, setOlder] = useState(false)
  const rows = d.Runs ?? []
  return (
    <>
      <ul className="rows">
        {(older ? rows : rows.slice(0, 10)).map((r, i) => (
          <motion.li key={r.id} layout>
            <Link href={`/leads/runs/${encodeURIComponent(r.id)}`} className="rowlink">
              <span className="n">{String(i + 1).padStart(2, '0')}</span>
              <span style={{ minWidth: 0 }}>
                <span className="t" style={{ display: 'block' }}>
                  {runName(r)}
                </span>
                <span className="m">
                  {when(r.created_at)} · {r.Queries} {r.Queries === 1 ? 'query' : 'queries'}
                  {r.counts.channels_found > 0 && ` · ${r.counts.channels_found} channels`}
                  {r.state === 'done' && ` · ${r.counts.channels_new} new`}
                </span>
              </span>
              <span className="side">
                <StateBadge state={r.state} words={d.Words.run} />
                <Arrow />
              </span>
            </Link>
          </motion.li>
        ))}
      </ul>
      {rows.length > 10 && (
        <p className="more-rows">
          <button type="button" className="tlink" aria-expanded={older} onClick={() => setOlder(!older)}>
            {older ? 'Hide older runs' : `Show ${rows.length - 10} older runs`}
          </button>
        </p>
      )}
    </>
  )
}

function StartForm({ d }: { d: LeadsData }) {
  const [mode, setMode] = useState<'type' | 'any' | 'file'>('type')
  const [niches, setNiches] = useState('')
  const [file, setFile] = useState<File | null>(null)
  const [title, setTitleField] = useState('')
  const [focus, setFocus] = useState('')
  const [errors, setErrors] = useState<FieldErrors>({})
  const [busy, setBusy] = useState(false)
  const [channels, setChannels] = useState(d.AnyChannels)
  const [want, setWant] = useState(d.WantEmails)
  const [started, setStarted] = useState<RunStarted | null>(null)
  const lines = useMemo(() => niches.split('\n').map((s) => s.trim()).filter(Boolean), [niches])
  const n = new Set(lines.map((s) => s.toLowerCase())).size
  const queries = mode === 'any' ? d.AnyQueries : (d.Searches[Math.min(n, d.MaxNiches)] ?? 0)
  const page = queries * d.PagesPerQuery
  const emails = Number.isFinite(want) ? want : d.WantEmails
  // A run that looks for emails goes on to the next pages until it has enough.
  const calls = emails > 0 && page > 0 ? page * Math.max(1, Math.floor(d.EmailSearchCalls / page)) : page

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (busy) return
    setErrors({})
    let r
    if (mode === 'type') {
      if (!lines.length) return setErrors({ niches: 'Type at least one niche.' })
      if (lines.length > d.MaxNiches) return setErrors({ niches: `Type at most ${d.MaxNiches} niches.` })
      setBusy(true)
      r = await send<RunStarted>('POST', '/api/leads/runs', { niches: lines.map((l) => ({ label: l, queries: [l], about: '' })), want_emails: emails })
      if (r.ok && r.body.run_id && needsNotice(r.body)) return setStarted(r.body)
      if (r.ok && r.body.run_id) return navigate(`/leads/runs/${encodeURIComponent(r.body.run_id)}`)
    } else if (mode === 'any') {
      setBusy(true)
      r = await send<{ run_id?: string }>('POST', '/api/leads/runs', { any: true, max_channels: Number.isFinite(channels) ? channels : d.AnyChannels, want_emails: emails })
      if (r.ok && r.body.run_id) return navigate(`/leads/runs/${encodeURIComponent(r.body.run_id)}`)
    } else {
      if (!file) return setErrors({ file: 'Choose a file.' })
      const fd = new FormData()
      fd.append('file', file, file.name)
      fd.append('title', title)
      fd.append('focus', focus)
      setBusy(true)
      r = await send<{ file_id?: string }>('POST', '/api/leads/niches', fd)
      if (r.ok && r.body.file_id) return navigate(`/leads/niches/${encodeURIComponent(r.body.file_id)}`)
    }
    setBusy(false)
    setErrors(errorsOf(r, 'Iris could not start this. Try again.'))
  }

  return (
    <form className="form-stack" onSubmit={submit} noValidate aria-label="New run">
      <ModeToggle
        value={mode}
        set={setMode}
        label="How to give niches"
        options={[
          ['type', 'Type niches'],
          ['any', 'Search any'],
          ['file', 'Upload a file'],
        ]}
      />
      {mode !== 'file' ? (
        <>
          {mode === 'any' ? (
            <div>
              <p>Nothing to type: Iris searches all {d.Kinds.length} of your niches, looks through a video from each channel and keeps the faceless ones that make your kind of video.</p>
              <p className="hint">{d.Kinds.join(' · ')}</p>
              <div className="field" style={{ marginTop: 18 }}>
                <span className="label">
                  Channels to check <span className="opt">(shared out over your niches; the rest wait for Search for more)</span>
                </span>
                <div>
                  <Stepper value={channels} onChange={setChannels} label="channels" max={d.AnyChannelsMax} />
                </div>
                <p className="err" role="alert">
                  {errors.max_channels}
                </p>
              </div>
            </div>
          ) : (
            <div className="field">
              <label htmlFor="niches">
                Niches <span className="opt">(one per line, up to {d.MaxNiches}; each line is searched as written, and with “explained” and “documentary” added)</span>
              </label>
              <textarea id="niches" className="input" rows={7} placeholder={'car youtubers corolla bmw\nfall of empires explained'} value={niches} onChange={(e) => setNiches(e.target.value)} aria-describedby="kinds quota" aria-invalid={!!errors.niches || undefined} />
              <p className="err" role="alert">
                {errors.niches}
              </p>
              <p className="hint" id="kinds">
                Your niches: {d.Kinds.join(', ')}. Other topics are searched too, and Iris tells you.
              </p>
            </div>
          )}
          <div className="field">
            <span className="label">
              Emails to find <span className="opt">(channels with no public email are skipped before the AI is used; 0 lists every channel)</span>
            </span>
            <div>
              <Stepper value={want} onChange={setWant} label="emails" min={0} max={d.WantEmailsMax} />
            </div>
            <p className="err" role="alert">
              {errors.want_emails}
            </p>
          </div>
          <p className="hint" id="quota" aria-live="polite">
            This run uses at most <b>{calls}</b> YouTube search calls: {queries} searches{calls > queries ? `, and up to ${calls / queries} pages of each` : ''}{emails > 0 && calls > page ? ` until it has ${emails} ${emails === 1 ? 'email' : 'emails'}` : ''}.
            {d.SearchLeft >= 0 && ` This install has ${d.SearchLeft} of 100 left today; the count resets at midnight Pacific.`} Footage searches share the same YouTube quota.
          </p>
          {d.SearchLeft >= 0 && calls > d.SearchLeft && <p className="hint">That is more search calls than are left today: the run will wait for the reset and go on by itself.</p>}
        </>
      ) : (
        <>
          <FilePick file={file} setFile={setFile} accept={d.Accept} title="Drop a document about the agency here, or choose a file" fmt={`Services, past clients or a niche list: ${d.Exts}; up to ${d.MaxMB} MB`} error={errors.file} />
          <div className="field">
            <label htmlFor="ltitle">
              Title <span className="opt">(optional)</span>
            </label>
            <input id="ltitle" className="input" type="text" maxLength={120} value={title} onChange={(e) => setTitleField(e.target.value)} />
            <p className="err">{errors.title}</p>
          </div>
          <div className="field">
            <label htmlFor="lfocus">
              Note for the AI <span className="opt">(optional, for example “only gaming and tech”)</span>
            </label>
            <textarea id="lfocus" className="input" rows={2} maxLength={500} value={focus} onChange={(e) => setFocus(e.target.value)} />
            <p className="err">{errors.focus}</p>
          </div>
          <p className="privacy">The text is sent to the AI model set up for this tool.</p>
        </>
      )}
      <p className="err" role="alert">
        {errors.form}
      </p>
      <p>
        <motion.button type="submit" className="btn primary" disabled={busy} whileTap={{ scale: 0.96 }}>
          {busy ? (mode === 'type' ? 'Checking niches…' : 'Starting…') : mode === 'file' ? 'Find niches' : 'Find leads'} <Arrow />
        </motion.button>
      </p>
      <p className="privacy">A rough budget: a page of results takes {d.Searches[1]} search calls for 1 niche and {d.Searches[Math.min(6, d.MaxNiches)]} for 6; about 600 new channels use 12 + 1,200 of the 10,000 daily units.</p>
      {started && <NicheNotice run={started} onClose={() => navigate(`/leads/runs/${encodeURIComponent(started.run_id!)}`)} />}
    </form>
  )
}
