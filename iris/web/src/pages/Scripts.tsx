import { motion } from 'motion/react'
import { useEffect, useState, type FormEvent } from 'react'
import { usePublish } from '../App'
import { errorsOf, isTerminal, send, setTitle, usePage, when, type FieldErrors } from '../lib'
import { Link, navigate } from '../router'
import type { ScriptsData } from '../types'
import { Arrow } from '../ui/icons'
import { Hand, InView, Item, Reveal } from '../ui/motion'
import { Banner, Eyebrow, Loading, Offline, Route, StateBadge, Ticker } from '../ui/shell'
import { FilePick, ModeToggle } from '../ui/upload'

export function Scripts() {
  const page = usePage<ScriptsData>('/api/ui/scripts', 4000, (d) => (d.Scripts ?? []).some((s) => !isTerminal(s.state)))
  const publish = usePublish()
  const d = page.data
  useEffect(() => {
    if (d) publish(d)
  }, [d, publish])
  useEffect(() => setTitle('From a script'), [])
  if (page.missing) return <Offline show />
  if (!d) return page.failed ? <Offline show /> : <Loading />
  const latest = d.Scripts?.[0]
  return (
    <>
      {latest ? (
        <Ticker label="Latest script" what={latest.title} href={`/scripts/${encodeURIComponent(latest.id)}`} go={d.Words.script[latest.state] ?? latest.state} live={!isTerminal(latest.state)} />
      ) : (
        <Ticker label="From a script" what="Turn a script or notes into footage searches." />
      )}
      <Offline show={page.failed} />
      <div className="wrap split">
        <Reveal>
          <Item>
            <Eyebrow live={d.Available}>From a script</Eyebrow>
          </Item>
          <Item as="h1">
            Bring the script.
            <br />
            <Hand>We'll read it.</Hand>
          </Item>
          <Item as="p" className="lede">
            Give Iris a script or notes. The AI picks what is worth searching for, and each topic you tick becomes a footage search.
          </Item>
          <Item>
            <Route
              label="How it works"
              steps={[
                { Name: 'Add a script', Detail: '', State: 'current' },
                { Name: 'Choose topics', Detail: '', State: 'todo' },
                { Name: 'Search', Detail: '', State: 'todo' },
                { Name: 'Review footage', Detail: '', State: 'todo' },
              ]}
            />
          </Item>
          <Item>
            <UploadForm d={d} />
          </Item>
        </Reveal>
        <Reveal className="stack" delay={0.25}>
          <Item as="section">
            <div className="sh">
              <Eyebrow live={(d.Scripts ?? []).some((s) => !isTerminal(s.state))}>Scripts</Eyebrow>
            </div>
            {d.Scripts?.length ? (
              <ScriptRows d={d} />
            ) : (
              <p className="empty">No scripts yet. Your scripts and their topics will be listed here.</p>
            )}
          </Item>
          <InView>
            <div className="sh">
              <Eyebrow>Formats</Eyebrow>
            </div>
            <p className="muted">
              {d.Exts}; up to {d.MaxMB} MB. Subtitles keep their times, so every topic says where in the video it comes up.
            </p>
          </InView>
        </Reveal>
      </div>
    </>
  )
}

function ScriptRows({ d }: { d: ScriptsData }) {
  const [older, setOlder] = useState(false)
  const rows = d.Scripts ?? []
  return (
    <>
      <ul className="rows">
        {(older ? rows : rows.slice(0, 10)).map((s, i) => (
          <motion.li key={s.id} layout>
            <Link href={`/scripts/${encodeURIComponent(s.id)}`} className="rowlink">
              <span className="n">{String(i + 1).padStart(2, '0')}</span>
              <span style={{ minWidth: 0 }}>
                <span className="t" style={{ display: 'block' }}>
                  {s.title}
                </span>
                <span className="m">
                  {when(s.created_at)} · {s.format}
                  {s.state === 'done' && ` · ${s.topic_count} topics`}
                </span>
              </span>
              <span className="side">
                <StateBadge state={s.state} words={d.Words.script} />
                <Arrow />
              </span>
            </Link>
          </motion.li>
        ))}
      </ul>
      {rows.length > 10 && (
        <p className="more-rows">
          <button type="button" className="tlink" aria-expanded={older} onClick={() => setOlder(!older)}>
            {older ? 'Hide older scripts' : `Show ${rows.length - 10} older scripts`}
          </button>
        </p>
      )}
    </>
  )
}

function UploadForm({ d }: { d: ScriptsData }) {
  const [mode, setMode] = useState<'file' | 'text'>('file')
  const [file, setFile] = useState<File | null>(null)
  const [text, setText] = useState('')
  const [title, setTitleField] = useState('')
  const [focus, setFocus] = useState('')
  const [errors, setErrors] = useState<FieldErrors>({})
  const [busy, setBusy] = useState(false)

  async function submit(e: FormEvent) {
    e.preventDefault()
    if (busy || !d.Available) return
    setErrors({})
    const fd = new FormData()
    // Only the chosen way in is sent: a file, or pasted text.
    if (mode === 'file' && file) fd.append('file', file, file.name)
    else if (mode === 'text' && text.trim()) fd.append('text', text)
    fd.append('title', title)
    fd.append('focus', focus)
    setBusy(true)
    const r = await send<{ script_id?: string }>('POST', '/api/scripts', fd)
    if (r.ok && r.body.script_id) {
      navigate(`/scripts/${encodeURIComponent(r.body.script_id)}`)
      return
    }
    setBusy(false)
    const errs = errorsOf(r, 'Iris could not take this script. Try again.')
    if (errs.file && mode === 'text') {
      errs.text = 'Paste the text here, or switch to Upload a file.'
      delete errs.file
    }
    setErrors(errs)
  }

  return (
    <form className="form-stack" onSubmit={submit} noValidate aria-label="New script">
      {!d.Available && <Banner>{d.Why}</Banner>}
      <ModeToggle
        value={mode}
        set={setMode}
        label="How to add the script"
        options={[
          ['file', 'Upload a file'],
          ['text', 'Paste text'],
        ]}
      />
      {mode === 'file' ? (
        <FilePick file={file} setFile={setFile} accept={d.Accept} title="Drop a script here, or choose a file" fmt={`${d.Exts}; up to ${d.MaxMB} MB`} error={errors.file} />
      ) : (
        <div className="field">
          <label htmlFor="text">
            Script text <span className="opt">(notes or a script that isn't in a file)</span>
          </label>
          <textarea id="text" className="input" rows={10} value={text} onChange={(e) => setText(e.target.value)} aria-invalid={!!errors.text || undefined} autoFocus />
          <p className="err">{errors.text}</p>
        </div>
      )}
      <div className="field">
        <label htmlFor="title">
          Title <span className="opt">(optional; the file name if empty)</span>
        </label>
        <input id="title" className="input" type="text" maxLength={120} placeholder={file ? file.name.replace(/\.[^.]+$/, '') : ''} value={title} onChange={(e) => setTitleField(e.target.value)} />
        <p className="err">{errors.title}</p>
      </div>
      <div className="field">
        <label htmlFor="focus">
          Note for the AI <span className="opt">(optional, for example “B-roll only” or “no people”)</span>
        </label>
        <textarea id="focus" className="input" rows={2} maxLength={500} value={focus} onChange={(e) => setFocus(e.target.value)} />
        <p className="err">{errors.focus}</p>
      </div>
      <p className="privacy">The text is sent to the AI model set up for this tool.</p>
      <p className="err" role="alert">
        {errors.form}
      </p>
      <p>
        <motion.button type="submit" className="btn primary" disabled={busy || !d.Available} whileTap={{ scale: 0.96 }}>
          {busy ? 'Uploading…' : 'Find topics'} <Arrow />
        </motion.button>
      </p>
    </form>
  )
}
