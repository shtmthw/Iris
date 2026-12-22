// Line icons on a 24-unit grid, one stroke weight, drawn in currentColor.

const paths: Record<string, React.ReactNode> = {
  search: (
    <>
      <circle cx="10.5" cy="10.5" r="6.5" />
      <path d="m15.5 15.5 5 5" />
    </>
  ),
  licence: (
    <>
      <path d="M12 3 4.5 6v5.5c0 4.6 3.1 8.3 7.5 9.5 4.4-1.2 7.5-4.9 7.5-9.5V6L12 3Z" />
      <path d="m8.5 12 2.5 2.5 4.5-5" />
    </>
  ),
  score: <path d="M5 20V12M10 20V6M15 20v-9M20 20V9" />,
  download: <path d="M12 3.5v11M7 10l5 5 5-5M4.5 20h15" />,
  cut: (
    <>
      <circle cx="6.5" cy="17.5" r="3" />
      <circle cx="17.5" cy="17.5" r="3" />
      <path d="M8.6 15.3 19 3.5M15.4 15.3 5 3.5" />
    </>
  ),
  finish: <path d="M5.5 21V4M5.5 4.5h11l-2.5 4 2.5 4h-11" />,
  plus: <path d="M12 5v14M5 12h14" />,
  done: <path d="m4.5 12.5 5 5 10-11" />,
  failed: <path d="M6 6l12 12M18 6 6 18" />,
  close: <path d="M6 6l12 12M18 6 6 18" />,
  expand: <path d="M4 9.5V4h5.5M20 9.5V4h-5.5M4 14.5V20h5.5M20 14.5V20h-5.5" />,
  'chevron-left': <path d="m15 5-7 7 7 7" />,
  'chevron-right': <path d="m9 5 7 7-7 7" />,
  chevron: <path d="m6 9 6 6 6-6" />,
  cancelled: (
    <>
      <circle cx="12" cy="12" r="8.5" />
      <path d="M6 18 18 6" />
    </>
  ),
  queued: (
    <>
      <circle cx="12" cy="12" r="8.5" />
      <path d="M12 7.5V12l3 2" />
    </>
  ),
  copy: (
    <>
      <rect x="8.5" y="8.5" width="11" height="11" rx="2" />
      <path d="M15.5 8.5V5.5a1 1 0 0 0-1-1h-9a1 1 0 0 0-1 1v9a1 1 0 0 0 1 1h3" />
    </>
  ),
  mail: (
    <>
      <rect x="3.5" y="5.5" width="17" height="13" rx="2.5" />
      <path d="m4.5 7.5 7.5 6 7.5-6" />
    </>
  ),
  link: <path d="M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5" />,
  upload: <path d="M12 15V4M7 8.5l5-5 5 5M4.5 20h15" />,
  doc: (
    <>
      <path d="M6.5 3h8l4 4v14h-12z" />
      <path d="M14.5 3v4h4M9.5 12h6M9.5 16h6" />
    </>
  ),
  key: (
    <>
      <circle cx="8" cy="12" r="4" />
      <path d="M12 12h9M18 12v3.5M21 12v2.5" />
    </>
  ),
  sun: (
    <>
      <circle cx="12" cy="12" r="4" />
      <path d="M12 2.5v2M12 19.5v2M4.6 4.6l1.4 1.4M18 18l1.4 1.4M2.5 12h2M19.5 12h2M4.6 19.4 6 18M18 6l1.4-1.4" />
    </>
  ),
  moon: <path d="M20 14.5A8 8 0 0 1 9.5 4a8 8 0 1 0 10.5 10.5Z" />,
  play: <path d="M8 5.5v13l10-6.5-10-6.5Z" />,
  warn: (
    <>
      <path d="M12 4 2.5 20h19L12 4Z" />
      <path d="M12 10v4.5M12 17.5v.01" />
    </>
  ),
}

export function Icon({ name, className }: { name: string; className?: string }) {
  return (
    <svg
      className={className}
      viewBox="0 0 24 24"
      aria-hidden="true"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      {paths[name] ?? paths.queued}
    </svg>
  )
}

/** Arrow is the text arrow that nudges on hover: → or ↗ for a link that leaves. */
export function Arrow({ out = false, down = false }: { out?: boolean; down?: boolean }) {
  return (
    <span className={'arr' + (out ? ' ne' : '')} aria-hidden="true">
      {down ? '↓' : out ? '↗' : '→'}
    </span>
  )
}

/** Mark is Iris's sign: an eye's iris and pupil. */
export function Mark() {
  return (
    <svg className="mark" viewBox="0 0 32 32" aria-hidden="true">
      <rect width="32" height="32" rx="9" fill="var(--accent)" />
      <circle cx="16" cy="16" r="7.5" fill="none" stroke="var(--accent-ink)" strokeWidth="3" />
      <circle className="pupil" cx="16" cy="16" r="2.6" fill="var(--accent-ink)" />
    </svg>
  )
}
