import { AnimatePresence, motion } from 'motion/react'
import { useCallback, useEffect, useMemo, useState } from 'react'
import { usePublish } from '../App'
import { copyText, isTerminal, ownFile, safeHref, sec, send, setTitle, sourceName, useArmed, usePage, word } from '../lib'
import { Link } from '../router'
import type { Clip, Counts, ResultsData } from '../types'
import { Lightbox, type Shot } from '../ui/lightbox'
import { Arrow, Icon } from '../ui/icons'
import { Disclosure, InView, Item, Reveal } from '../ui/motion'
import { Big, Eyebrow, Loading, Missing, Notes, Offline, Route, Ticker } from '../ui/shell'

/** outOf is "3 of 4", or "4" when that is all of them or the number asked for is unknown. */
function outOf(n: number, wanted?: number): string {
  return wanted && n < wanted ? `${n} of ${wanted}` : String(n)
}

function countsLine(c: Counts | undefined, video: boolean): string {
  if (!c) return ''
  const parts = [`${c.candidates} found`, `${c.dropped} dropped`, `${c.scored} scored`, `${c.kept} kept`, `${c.downloaded} ${video ? 'source videos downloaded' : 'downloaded'}`]
  if (video && c.clips != null) parts.push(`${outOf(c.clips, c.wanted)} clips cut`)
  return parts.join(' · ')
}

function Flags({ flags, d }: { flags: string[] | null; d: ResultsData }) {
  return (
    <>
      {(flags ?? []).map((f) => (
        <span key={f} className={'lic ' + (f === 'share_alike' ? 'flag' : 'warn')} data-flag={f}>
          {word(d, 'flag', f)}
        </span>
      ))}
    </>
  )
}

function ClipCard({ c, n, d }: { c: Clip; n: number; d: ResultsData }) {
  const file = ownFile(c.file)
  const label = c.label || c.title
  return (
    <InView as="article" className="card" delay={Math.min(n, 6) * 0.05}>
      <div className="media">
        {file && <video controls preload="metadata" playsInline src={file} poster={ownFile(c.thumbnail)} aria-label={`Clip ${n}: ${label}`} />}
        <span className="tag">{n}</span>
      </div>
      <div className="body">
        <p className="t">{label}</p>
        <p className="m">
          {sec(c.output_duration)} s · {c.creator} via {sourceName(d, c.source)}
        </p>
        <p className="badges">
          <span className="lic">{c.license.name}</span>
          {c.license.share_alike && (
            <span className="lic flag" data-flag="share_alike">
              Share-alike
            </span>
          )}
        </p>
        {file && (
          <div className="foot">
            <a className="btn sm" href={file} download>
              <Icon name="download" />
              Download
            </a>
          </div>
        )}
      </div>
    </InView>
  )
}

function Skeletons({ n }: { n: number }) {
  return (
    <>
      {Array.from({ length: n }, (_, i) => (
        <motion.div key={'sk' + i} className="card skeleton" initial={{ opacity: 0 }} animate={{ opacity: 1 }} exit={{ opacity: 0 }} aria-hidden="true">
          <div className="media" />
          <div className="body">
            <span className="m">&nbsp;</span>
          </div>
        </motion.div>
      ))}
    </>
  )
}

export function Results({ id }: { id: string }) {
  const page = usePage<ResultsData>(`/api/ui/requests/${encodeURIComponent(id)}`, 3000, (d) => !d.Terminal)
  const publish = usePublish()
  const d = page.data
  useEffect(() => {
    if (d) publish(d)
  }, [d, publish])
  useEffect(() => {
    if (d) setTitle(d.R.request.description)
  }, [d])
  if (page.missing) return <Missing what="request" back="/" backLabel="Find footage" />
  if (!d) return page.failed ? <Offline show /> : <Loading />
  return <ResultsPage d={d} reload={page.reload} failed={page.failed} />
}

function ResultsPage({ d, reload, failed }: { d: ResultsData; reload: () => Promise<void>; failed: boolean }) {
  const R = d.R
  const video = R.video
  const exact = (video?.clips ?? []).filter((c) => c.mode === 'exact')
  const fast = (video?.clips ?? []).filter((c) => c.mode !== 'exact')
  const images = R.image?.images ?? []
  const s = d.Sign
  const running = !d.Terminal

  const shots: Shot[] = useMemo(
    () =>
      images
        .map((im, i) => ({ im, n: i + 1 }))
        .filter(({ im }) => ownFile(im.file))
        .map(({ im, n }) => ({
          full: im.file,
          thumb: im.thumbnail,
          alt: im.title,
          title: im.title,
          meta: `${im.width} × ${im.height} · ${im.creator ? im.creator + ' via ' : ''}${sourceName(d, im.source)}`,
          n,
        })),
    [images, d],
  )
  const [view, setView] = useState<number | null>(null)
  const closeView = useCallback(() => setView(null), [])

  return (
    <>
      <Ticker
        label={word(d, 'state', R.state)}
        live={running}
        what={
          <>
            Search terms: {R.request.search_terms}
            {R.request.search_terms_derived && <span className="muted"> (made from the description)</span>}
          </>
        }
      />
      <Offline show={failed} />
      <div className="wrap">
        <Reveal className={'hero' + (s.Closed ? ' closed' : '')}>
          <div>
            <Item>
              <Eyebrow live={running} tone={R.state === 'done' ? 'ok' : s.Closed ? 'err' : undefined}>
                {word(d, 'state', R.state)}
              </Eyebrow>
            </Item>
            <Item as="h1" className="sm">
              {s.Title}
            </Item>
            {s.Detail && (
              <Item as="p" className="detail">
                {s.Detail}
              </Item>
            )}
            {s.Next && (
              <Item>
                <p style={{ marginTop: 22 }}>
                  {s.Href ? (
                    <a href={s.Href} className="arrowlink" onClick={(e) => (e.preventDefault(), document.getElementById(s.Href.slice(1))?.scrollIntoView({ behavior: 'smooth' }))}>
                      Then: {s.Next} <Arrow down />
                    </a>
                  ) : (
                    <span className="muted">
                      Then: <b style={{ color: 'var(--text)', fontWeight: 550 }}>{s.Next}</b>
                    </span>
                  )}
                </p>
              </Item>
            )}
          </div>
          <Item>
            <Big n={s.Big} unit={s.Unit} />
          </Item>
        </Reveal>
        <Route steps={d.Route} label="Pipeline stages" />

        {d.Origin && (
          <p className="origin">
            <Icon name="doc" />
            <span style={{ marginRight: 'auto' }}>
              From script{' '}
              {d.OriginLink ? (
                <Link className="ulink" href={`/scripts/${encodeURIComponent(d.Origin.script_id)}`}>
                  {d.Origin.script_title}
                </Link>
              ) : (
                d.Origin.script_title
              )}
              : {d.Origin.topic_label}
            </span>
            {d.OriginLink && (
              <Link className="btn sm ghost" href={`/scripts/${encodeURIComponent(d.Origin.script_id)}#topics`}>
                Back to the topics
              </Link>
            )}
          </p>
        )}

        <div className="meta">
          <span>
            State: <strong>{word(d, 'state', R.state)}</strong>
          </span>
          {R.request.clip_length && (
            <span>
              Clips {R.request.clip_length.min}–{R.request.clip_length.max} s
            </span>
          )}
          {running && <CancelRequest id={R.request_id} reload={reload} />}
        </div>
        {(d.Notes?.length ?? 0) > 0 && (
          <div style={{ paddingTop: 22 }}>
            <Notes notes={d.Notes} />
          </div>
        )}

        {video && (
          <section className="sec" aria-labelledby="h-clips">
            <div className="sh">
              <Eyebrow live={running && R.state === 'cutting'}>Video clips</Eyebrow>
              <span className="end small muted">{outOf(exact.length, R.counts.video?.wanted)} ready</span>
            </div>
            <p className="counts-line">{countsLine(R.counts.video, true)}</p>
            <h2 id="h-clips" className="vh">
              Video clips
            </h2>
            <div className="grid">
              <AnimatePresence>
                {exact.map((c, i) => (
                  <ClipCard key={c.clip_id} c={c} n={i + 1} d={d} />
                ))}
                {running && <Skeletons n={Math.min(3, Math.max(1, (R.counts.video?.wanted ?? 3) - exact.length))} />}
              </AnimatePresence>
            </div>
            {running ? (
              <p className="muted small" aria-live="polite" style={{ marginTop: 16 }}>
                More clips are on the way. This page updates by itself, and a clip you are watching keeps playing.
              </p>
            ) : (
              exact.length === 0 && <p className="empty">{video.sources?.length ? 'No clips were cut. Source videos, below, says why for each one.' : 'No source video matched well enough to cut.'}</p>
            )}

            {fast.length > 0 && (
              <div style={{ marginTop: 32 }}>
                <Disclosure title="Previews" summary={`${fast.length} fast cuts`}>
                  <div className="grid">
                    {fast.map((c) => (
                      <article key={c.clip_id} className="card">
                        {ownFile(c.file) && (
                          <div className="media">
                            <video controls preload="none" playsInline src={ownFile(c.file)} aria-label={`Preview: ${c.title}`} />
                          </div>
                        )}
                        <div className="body">
                          <p className="m">
                            {sec(c.requested_start)}–{sec(c.requested_end)} s · {c.title}
                          </p>
                          {ownFile(c.file) && (
                            <div className="foot">
                              <a className="btn sm ghost" href={ownFile(c.file)} download>
                                <Icon name="download" />
                                Download
                              </a>
                            </div>
                          )}
                        </div>
                      </article>
                    ))}
                  </div>
                </Disclosure>
              </div>
            )}
            {(video.sources?.length ?? 0) > 0 && (
              <div style={{ marginTop: fast.length ? 0 : 32 }}>
                <Disclosure title="Source videos" summary={`${video.sources!.length} downloaded and checked`}>
                  <div className="scroll-x">
                    <table className="tbl stack">
                      <thead>
                        <tr>
                          <th>Video</th>
                          <th>Source</th>
                          <th>Licence</th>
                          <th className="num">Score</th>
                          <th className="num">Clips</th>
                          <th>Outcome</th>
                        </tr>
                      </thead>
                      <tbody>
                        {video.sources!.map((v) => (
                          <tr key={v.asset_id}>
                            <td>
                              {safeHref(v.source_url) ? (
                                <a className="ulink" href={safeHref(v.source_url)} rel="noopener noreferrer" target="_blank">
                                  {v.title}
                                </a>
                              ) : (
                                v.title
                              )}{' '}
                              <span className="badges" style={{ display: 'inline-flex', marginTop: 4 }}>
                                <Flags flags={v.flags} d={d} />
                              </span>
                              {v.clip_count === 0 && v.cut_note && <span className="muted small" style={{ display: 'block', marginTop: 4 }}>Why no clip: {v.cut_note}</span>}
                            </td>
                            <td data-label="Source">{sourceName(d, v.source)}</td>
                            <td data-label="Licence">{v.license.name}</td>
                            <td className="num" data-label="Score">
                              {v.score}
                            </td>
                            <td className="num" data-label="Clips">
                              {v.clip_count}
                            </td>
                            <td data-label="Outcome">{v.outcome.replaceAll('_', ' ')}</td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                </Disclosure>
              </div>
            )}
          </section>
        )}

        {R.image && (
          <section className="sec" aria-labelledby="h-images">
            <div className="sh">
              <Eyebrow>Images</Eyebrow>
              <span className="end small muted">{outOf(images.length, R.counts.image?.wanted)} ready</span>
            </div>
            <p className="counts-line">{countsLine(R.counts.image, false)}</p>
            <h2 id="h-images" className="vh">
              Images
            </h2>
            <div className="grid">
              <AnimatePresence>
                {images.map((im, i) => {
                  const shot = shots.findIndex((x) => x.n === i + 1)
                  const thumb = ownFile(im.thumbnail)
                  return (
                    <InView as="article" key={im.asset_id} className="card" delay={Math.min(i, 6) * 0.05}>
                      {thumb && (
                        <div className="media">
                          {shot >= 0 ? (
                            <button type="button" className="zoom" onClick={() => setView(shot)} aria-label={`View image ${i + 1} full screen`}>
                              <img src={thumb} alt={im.title} loading="lazy" />
                            </button>
                          ) : (
                            <img src={thumb} alt={im.title} loading="lazy" />
                          )}
                          <span className="tag">{i + 1}</span>
                        </div>
                      )}
                      <div className="body">
                        {im.title && <p className="t">{im.title}</p>}
                        <p className="m">
                          {im.width} × {im.height} · {im.creator && `${im.creator} via `}
                          {sourceName(d, im.source)}
                        </p>
                        <p className="badges">
                          <span className="lic">{im.license.name}</span>
                          <Flags flags={im.flags} d={d} />
                        </p>
                        {ownFile(im.file) && (
                          <div className="foot">
                            <button type="button" className="btn sm ghost" onClick={() => setView(shot)}>
                              <Icon name="expand" />
                              View
                            </button>
                            <a className="btn sm" href={ownFile(im.file)} download>
                              <Icon name="download" />
                              Download
                            </a>
                          </div>
                        )}
                      </div>
                    </InView>
                  )
                })}
                {running && images.length === 0 && <Skeletons n={3} />}
              </AnimatePresence>
            </div>
            {!running && images.length === 0 && <p className="empty">No images.</p>}
            <Lightbox shots={shots} at={view} total={images.length} onClose={closeView} onStep={setView} />
          </section>
        )}

        {R.discovery && R.discovery.length > 0 && (
          <section className="sec" aria-labelledby="h-yt">
            <div className="sh">
              <Eyebrow>YouTube Creative Commons</Eyebrow>
              <span className="end small muted">links only</span>
            </div>
            <h2 id="h-yt" className="vh">
              YouTube Creative Commons videos
            </h2>
            <p className="muted" style={{ marginBottom: 22, maxWidth: '46em' }}>
              These videos can't be downloaded or cut here. Using one needs the creator's permission or another source. See YouTube's{' '}
              <a className="ulink" href="https://www.youtube.com/t/terms" rel="noopener noreferrer" target="_blank">
                Terms of Service
              </a>
              .
            </p>
            <div className="grid">
              {R.discovery.map((v, i) => (
                <InView as="article" key={v.url + i} className="card" delay={Math.min(i, 6) * 0.05}>
                  {v.thumbnail_url && safeHref(v.thumbnail_url)?.startsWith('https://i.ytimg.com/') && (
                    <div className="media">
                      <img src={v.thumbnail_url} alt="" loading="lazy" />
                    </div>
                  )}
                  <div className="body">
                    <p className="t">
                      {safeHref(v.url) ? (
                        <a className="ulink" href={safeHref(v.url)} rel="noopener noreferrer" target="_blank">
                          {v.title}
                        </a>
                      ) : (
                        v.title
                      )}
                    </p>
                    <p className="m">
                      {v.channel} · {v.license} · score {v.score}
                      {v.chapter && ` · chapter “${v.chapter.title}”`}
                    </p>
                    <p className="small">{v.reason}</p>
                    <p className="hint">Can't be downloaded or cut here.</p>
                  </div>
                </InView>
              ))}
            </div>
          </section>
        )}

        {R.dropped_by_reason && Object.keys(R.dropped_by_reason).length > 0 && (
          <div style={{ marginTop: 40 }}>
            <Disclosure title="Dropped items" summary="by reason">
              <table className="tbl">
                <tbody>
                  {Object.entries(R.dropped_by_reason).map(([k, v]) => (
                    <tr key={k}>
                      <td>{k.replaceAll('_', ' ')}</td>
                      <td className="num">{v}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </Disclosure>
          </div>
        )}

        {(video || R.image) && <Credits d={d} exact={exact} />}
        <Attributions d={d} />
      </div>
      <CreditsFab d={d} show={!running && (exact.length > 0 || images.length > 0)} />
    </>
  )
}

function CancelRequest({ id, reload }: { id: string; reload: () => Promise<void> }) {
  const [armed, press, disarm] = useArmed()
  const [msg, setMsg] = useState('')
  const [busy, setBusy] = useState(false)
  const go = async () => {
    if (!press()) {
      setMsg('Stop this request? Anything already finished stays.')
      return
    }
    setBusy(true)
    setMsg('Cancelling…')
    const r = await send('POST', `/api/requests/${encodeURIComponent(id)}/cancel`)
    setBusy(false)
    if (r.ok) {
      reload()
      return
    }
    setMsg(r.status === 409 ? 'Couldn’t cancel: this request isn’t running any more.' : 'Couldn’t reach Iris. Try again.')
  }
  useEffect(() => {
    if (!armed && !busy) setMsg((m) => (m.startsWith('Stop this') ? '' : m))
  }, [armed, busy])
  return (
    <span className="acts">
      <span role="status" className="small muted">
        {msg}
      </span>
      {armed && (
        <button type="button" className="btn sm ghost" onClick={() => (disarm(), setMsg(''))}>
          Keep running
        </button>
      )}
      <motion.button type="button" className={'btn sm ' + (armed ? 'danger' : 'ghost')} onClick={go} disabled={busy} whileTap={{ scale: 0.95 }}>
        {armed ? 'Yes, stop it' : 'Cancel'}
      </motion.button>
    </span>
  )
}

function CopyButton({ url, label }: { url: string; label: string }) {
  const [said, setSaid] = useState('')
  const go = async () => {
    try {
      const r = await fetch(url)
      if (!r.ok) throw new Error()
      setSaid((await copyText(await r.text())) ? 'Copied' : 'Couldn’t copy')
    } catch {
      setSaid('Couldn’t copy')
    }
    setTimeout(() => setSaid(''), 2200)
  }
  return (
    <motion.button type="button" className="btn sm ghost" onClick={go} whileTap={{ scale: 0.95 }}>
      <Icon name={said === 'Copied' ? 'done' : 'copy'} />
      <span aria-live="polite">{said || label}</span>
    </motion.button>
  )
}

function Credits({ d, exact }: { d: ResultsData; exact: Clip[] }) {
  const R = d.R
  const images = R.image?.images ?? []
  if (!exact.length && !images.length) return null
  return (
    <InView as="section" className="sec" id="credits" aria-labelledby="h-credits">
      <div className="sh">
        <Eyebrow>Credits</Eyebrow>
        <span className="end">
          {R.video && exact.length > 0 && <CopyButton url={R.video.credits_md} label={'Copy all credits' + (images.length ? ' (video)' : '')} />}
          {R.image && images.length > 0 && <CopyButton url={R.image.credits_md} label={'Copy all credits' + (exact.length ? ' (images)' : '')} />}
        </span>
      </div>
      <h2 id="h-credits" className="vh">
        Credits
      </h2>
      <ol className="credits">
        {exact.map((c, i) => (
          <li key={c.clip_id}>
            <b>Clip {i + 1}</b>
            <span>
              {c.credit}
              {d.Soundtrack?.[c.asset_id] && <em className="hint"> Check the soundtrack before commercial use.</em>}
            </span>
          </li>
        ))}
        {images.map((im, i) => (
          <li key={im.asset_id}>
            <b>Image {i + 1}</b>
            <span>{im.credit}</span>
          </li>
        ))}
      </ol>
    </InView>
  )
}

function Attributions({ d }: { d: ResultsData }) {
  if (!(d.Pexels || d.Coverr || d.Unsplash || d.DVIDS || d.Openverse)) return null
  return (
    <div className="attrib">
      {d.Pexels && (
        <p>
          <a href="https://www.pexels.com" rel="noopener noreferrer" target="_blank">
            Photos and videos provided by Pexels
          </a>
        </p>
      )}
      {d.Coverr && (
        <p>
          <a href="https://coverr.co" rel="noopener noreferrer" target="_blank">
            Videos by Coverr
          </a>
        </p>
      )}
      {d.Unsplash && (
        <p>
          Photos from{' '}
          <a href="https://unsplash.com/?utm_source=Iris&utm_medium=referral" rel="noopener noreferrer" target="_blank">
            Unsplash
          </a>
          ; each credit names and links the photographer.
        </p>
      )}
      {d.DVIDS && (
        <p>
          Video from{' '}
          <a href="https://www.dvidshub.net" rel="noopener noreferrer" target="_blank">
            DVIDS
          </a>
          . Public domain unless marked otherwise. Credit the producing journalists. Don’t use it to imply Defense Department endorsement.
        </p>
      )}
      {d.Openverse && (
        <p>
          Some images were found using{' '}
          <a href="https://openverse.org" rel="noopener noreferrer" target="_blank">
            Openverse
          </a>
          . Iris is not endorsed or certified by Openverse, and Openverse does not verify licences: check each one.
        </p>
      )}
    </div>
  )
}

/** CreditsFab is the floating button: once a request is done, every credit in one copy. */
function CreditsFab({ d, show }: { d: ResultsData; show: boolean }) {
  const [said, setSaid] = useState('')
  const go = async () => {
    const urls = [d.R.video?.credits_md, d.R.image?.credits_md].filter((u): u is string => !!u)
    try {
      const parts = await Promise.all(urls.map(async (u) => (await fetch(u)).text()))
      setSaid((await copyText(parts.join('\n\n'))) ? 'Credits copied' : 'Couldn’t copy')
    } catch {
      setSaid('Couldn’t copy')
    }
    setTimeout(() => setSaid(''), 2400)
  }
  return (
    <AnimatePresence>
      {show && isTerminal(d.R.state) && (
        <motion.button
          type="button"
          className="btn primary fab"
          onClick={go}
          initial={{ y: 90, opacity: 0, rotate: -4 }}
          animate={{ y: 0, opacity: 1, rotate: 0 }}
          exit={{ y: 90, opacity: 0 }}
          transition={{ type: 'spring', stiffness: 300, damping: 22, delay: 0.6 }}
          whileHover={{ y: -2 }}
          whileTap={{ scale: 0.95 }}
        >
          <span aria-live="polite">{said || 'Copy all credits'}</span>
        </motion.button>
      )}
    </AnimatePresence>
  )
}
