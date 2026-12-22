import { AnimatePresence, motion } from 'motion/react'
import { useEffect, useState, type ReactNode } from 'react'
import { usePublish } from '../App'
import { errorsOf, mailBatch, openDraft, safeHref, send, setTitle, usePage, useStored, when, type MailApp } from '../lib'
import { Link } from '../router'
import type { FollowData, FollowGroup, FollowRow } from '../types'
import { Address, CopyChip, CopyIcon } from '../ui/contact'
import { Arrow, Icon } from '../ui/icons'
import { Item, Reveal } from '../ui/motion'
import { Big, Eyebrow, Loading, Offline } from '../ui/shell'
import { ModeToggle } from '../ui/upload'

/** FollowUp lists the emails and links saved from leads, by niche. */
export function FollowUp() {
  // Teammates save here too, so it keeps reading.
  const page = usePage<FollowData>('/api/ui/follow-up', 10000, () => true)
  const publish = usePublish()
  const d = page.data
  useEffect(() => {
    if (d) publish(d)
  }, [d, publish])
  useEffect(() => setTitle('Follow up'), [])
  const [gone, setGone] = useState<Set<string>>(new Set())
  const [err, setErr] = useState('')
  const [app, setApp] = useStored<MailApp>('iris.mail', 'gmail')
  if (!d) return page.failed ? <Offline show /> : <Loading />

  const key = (r: FollowRow) => r.ChannelID + ' ' + r.Value
  const left = (gs: FollowGroup[]) => gs.map((g) => ({ ...g, Rows: g.Rows.filter((r) => !gone.has(key(r))) })).filter((g) => g.Rows.length)
  const emails = left(d.Emails ?? [])
  const links = left(d.Links ?? [])
  const total = [...emails, ...links].reduce((n, g) => n + g.Rows.length, 0)

  async function remove(r: FollowRow) {
    setErr('')
    setGone((s) => new Set(s).add(key(r)))
    const res = await send('POST', '/api/leads/follow', { picks: [{ channel_id: r.ChannelID, value: r.Value }], on: false })
    if (!res.ok && res.status !== 404) setErr(errorsOf(res, 'Iris could not take this off. Try again.').form ?? 'Iris could not take this off. Try again.')
    await page.reload()
    // The page's data has it right now, also when it was saved again.
    setGone((s) => {
      const t = new Set(s)
      t.delete(key(r))
      return t
    })
  }

  return (
    <>
      <Offline show={page.failed} />
      <div className="wrap">
        <Reveal className="hero">
          <div>
            <Item>
              <Eyebrow>YouTube leads</Eyebrow>
            </Item>
            <Item as="h1" className="sm">
              Follow up
            </Item>
            <Item as="p" className="lede">
              The emails and links you saved from leads, by niche.
            </Item>
          </div>
          <Item>
            <Big n={total} unit="saved" />
          </Item>
        </Reveal>
        <p className="err" role="alert">
          {err}
        </p>
        <List title="Emails" groups={emails} remove={remove} mail={(to) => openDraft(app, to)}>
          <div className="fu-mail">
            <span className="muted small">Open drafts in</span>
            <ModeToggle
              value={app}
              set={setApp}
              label="Open drafts in"
              options={[
                ['gmail', 'Gmail'],
                ['app', 'Mail app'],
              ]}
            />
          </div>
        </List>
        <List title="Links" groups={links} remove={remove} />
        {total === 0 && (
          <p style={{ marginTop: 26 }}>
            <Link href="/leads" className="arrowlink">
              Pick some from your leads <Arrow />
            </Link>
          </p>
        )}
      </div>
    </>
  )
}

/** unique are the rows' values, each once: two channels can share an address. */
const unique = (rows: FollowRow[]) => [...new Set(rows.map((r) => r.Value))]

function List({ title, groups, remove, mail, children }: { title: 'Emails' | 'Links'; groups: FollowGroup[]; remove: (r: FollowRow) => void; mail?: (to: string[]) => void; children?: ReactNode }) {
  const rows = groups.flatMap((g) => g.Rows)
  const one = title === 'Emails' ? 'email' : 'link'
  return (
    <section className="sec fu-sec" aria-label={title}>
      <div className="sh fu-head">
        <h2 className="fu-title">
          {title} <span className="muted">{rows.length}</span>
        </h2>
        {rows.length > 0 && (
          <span className="end">
            {children}
            <CopyChip text={unique(rows).join('\n')} label="Copy all" what={`Copy all ${title.toLowerCase()}`} />
          </span>
        )}
      </div>
      {rows.length === 0 && (
        <p className="empty">
          No {title.toLowerCase()} saved yet. Open a lead run and press the plus next to {one === 'email' ? 'an email' : 'a link'}.
        </p>
      )}
      {groups.map((g) => (
        <div key={g.Niche} className="fu-card">
          <div className="fu-top">
            <h3>
              {g.Niche} <span className="fu-n">{g.Rows.length}</span>
            </h3>
            {g.Rows.length > 1 && <CopyChip text={unique(g.Rows).join('\n')} what={`Copy the ${title.toLowerCase()} of ${g.Niche}`} />}
            {mail && <MailAll rows={g.Rows} niche={g.Niche} mail={mail} />}
          </div>
          <ul>
            <AnimatePresence initial={false}>
              {g.Rows.map((r) => (
                <motion.li key={r.ChannelID + r.Value} layout="position" exit={{ opacity: 0 }}>
                  {one === 'email' ? (
                    <Address a={r.Value} />
                  ) : (
                    <span className="fu-link">
                      <b>{r.Name}</b>
                      <a href={safeHref(r.Value)} target="_blank" rel="noopener noreferrer nofollow" title={r.Value} className="ulink">
                        {r.Text}
                      </a>
                    </span>
                  )}
                  <span className="fu-ch" title={`Saved ${when(r.At)}`}>
                    {safeHref(r.ChannelURL) ? (
                      <a href={safeHref(r.ChannelURL)} target="_blank" rel="noopener noreferrer">
                        {r.Channel}
                      </a>
                    ) : (
                      r.Channel
                    )}
                    {r.Site && ` · found on ${r.Site}`}
                  </span>
                  <span className="fu-acts">
                    {mail && (
                      <button type="button" className="fu-btn go" aria-label={`Mail ${r.Channel}`} title="Write to this address" onClick={() => mail([r.Value])}>
                        <Icon name="mail" />
                      </button>
                    )}
                    <CopyIcon text={r.Value} what={`Copy ${one}`} />
                    <button type="button" className="fu-btn" aria-label={`Take this ${one} off Follow up`} title="Take it off" onClick={() => remove(r)}>
                      <Icon name="close" />
                    </button>
                  </span>
                </motion.li>
              ))}
            </AnimatePresence>
          </ul>
        </div>
      ))}
    </section>
  )
}

/** MailAll opens one draft to a whole niche, or one for each batch of a long one. */
function MailAll({ rows, niche, mail }: { rows: FollowRow[]; niche: string; mail: (to: string[]) => void }) {
  const all = unique(rows)
  if (all.length < 2) return null
  const parts: string[][] = []
  for (let i = 0; i < all.length; i += mailBatch) parts.push(all.slice(i, i + mailBatch))
  return parts.map((p, i) => (
    <button key={i} type="button" className="chip fu-all" aria-label={`Mail ${parts.length > 1 ? `part ${i + 1} of ` : 'all '}${niche}`} title="One draft with everyone in BCC, so they don't see each other" onClick={() => mail(p)}>
      <Icon name="mail" /> {parts.length > 1 ? `Mail ${i * mailBatch + 1}–${i * mailBatch + p.length}` : 'Mail all'}
    </button>
  ))
}
