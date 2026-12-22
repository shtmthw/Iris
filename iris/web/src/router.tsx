import { createContext, useContext, useEffect, useState, type AnchorHTMLAttributes, type MouseEvent } from 'react'

// A small router over the History API: Iris has eight pages, and each one
// is also a server route, so a reload or a shared link opens the same page.

interface Loc {
  path: string
  search: URLSearchParams
  hash: string
}

const read = (): Loc => ({ path: location.pathname, search: new URLSearchParams(location.search), hash: location.hash })

const LocCtx = createContext<Loc>(read())

export function navigate(to: string, opts: { replace?: boolean } = {}) {
  const u = new URL(to, location.href)
  if (u.origin !== location.origin) {
    location.href = to
    return
  }
  if (opts.replace) history.replaceState(null, '', u)
  else history.pushState(null, '', u)
  window.dispatchEvent(new Event('iris:navigate'))
  if (!u.hash) window.scrollTo({ top: 0, behavior: 'instant' as ScrollBehavior })
}

export function RouterProvider({ children }: { children: React.ReactNode }) {
  const [loc, setLoc] = useState(read)
  useEffect(() => {
    const on = () => setLoc(read())
    window.addEventListener('popstate', on)
    window.addEventListener('iris:navigate', on)
    return () => {
      window.removeEventListener('popstate', on)
      window.removeEventListener('iris:navigate', on)
    }
  }, [])
  return <LocCtx.Provider value={loc}>{children}</LocCtx.Provider>
}

export const useLocation = () => useContext(LocCtx)

/** match returns the path's parameters when it fits the pattern, such as /requests/:id. */
export function match(pattern: string, path: string): Record<string, string> | null {
  const a = pattern.split('/').filter(Boolean)
  const b = path.split('/').filter(Boolean)
  if (a.length !== b.length) return null
  const out: Record<string, string> = {}
  for (let i = 0; i < a.length; i++) {
    if (a[i].startsWith(':')) out[a[i].slice(1)] = decodeURIComponent(b[i])
    else if (a[i] !== b[i]) return null
  }
  return out
}

/** Link moves between Iris's pages without a reload; other links behave as links. */
export function Link({ href, onClick, ...rest }: AnchorHTMLAttributes<HTMLAnchorElement> & { href: string }) {
  const go = (e: MouseEvent<HTMLAnchorElement>) => {
    onClick?.(e)
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
    if (rest.target || rest.download !== undefined) return
    const u = new URL(href, location.href)
    if (u.origin !== location.origin || u.pathname.startsWith('/files/') || u.pathname.startsWith('/api/') || u.pathname.startsWith('/keys/')) return
    e.preventDefault()
    if (u.pathname === location.pathname && u.search === location.search && u.hash) {
      document.getElementById(decodeURIComponent(u.hash.slice(1)))?.scrollIntoView({ behavior: 'smooth', block: 'start' })
      history.replaceState(null, '', u)
      return
    }
    navigate(href)
  }
  return <a href={href} onClick={go} {...rest} />
}
