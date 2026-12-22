import { AnimatePresence, MotionConfig, motion } from 'motion/react'
import { createContext, useContext, useState } from 'react'
import { FollowUp } from './pages/FollowUp'
import { Home } from './pages/Home'
import { LeadRun } from './pages/LeadRun'
import { Leads } from './pages/Leads'
import { Niches } from './pages/Niches'
import { Results } from './pages/Results'
import { Script } from './pages/Script'
import { Scripts } from './pages/Scripts'
import { match, useLocation } from './router'
import type { Common } from './types'
import { ease } from './ui/motion'
import { Footer, Header, Missing } from './ui/shell'

// Every page's data carries what the header and footer need; the page that
// is showing hands it up here.
const SetCommon = createContext<(c: Common) => void>(() => {})
export const usePublish = () => useContext(SetCommon)

function Page() {
  const { path } = useLocation()
  let p: Record<string, string> | null
  if (path === '/') return <Home />
  if ((p = match('/requests/:id', path))) return <Results id={p.id} />
  if (path === '/scripts') return <Scripts />
  if ((p = match('/scripts/:id', path))) return <Script id={p.id} />
  if (path === '/leads') return <Leads />
  if (path === '/follow-up') return <FollowUp />
  if ((p = match('/leads/runs/:id', path))) return <LeadRun id={p.id} />
  if ((p = match('/leads/niches/:id', path))) return <Niches id={p.id} />
  return <Missing what="page" back="/" backLabel="Find footage" />
}

export function App() {
  const [common, setCommon] = useState<Common | null>(null)
  const { path } = useLocation()
  return (
    <MotionConfig reducedMotion="user" transition={{ ease }}>
      <SetCommon.Provider value={setCommon}>
        <a className="skip" href="#main">
          Skip to the page
        </a>
        <Header c={common} />
        <AnimatePresence mode="wait" initial={false}>
          <motion.main
            key={path}
            id="main"
            tabIndex={-1}
            initial={{ opacity: 0, y: 10 }}
            animate={{ opacity: 1, y: 0, transition: { duration: 0.45, ease } }}
            exit={{ opacity: 0, y: -6, transition: { duration: 0.18 } }}
            style={{ outline: 'none' }}
          >
            <Page />
          </motion.main>
        </AnimatePresence>
        <Footer c={common} />
      </SetCommon.Provider>
    </MotionConfig>
  )
}
