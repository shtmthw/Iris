// The page data the Go server returns from /api/ui/... (iris/internal/web/ui.go).
// Top-level keys are the template data's names, so they are PascalCase; nested
// values keep their JSON tags. Lists the server leaves empty can arrive as null.

export type MediaType = 'video' | 'image'

export interface Words {
  state: Record<string, string>
  script: Record<string, string>
  run: Record<string, string>
  file: Record<string, string>
  flag: Record<string, string>
  link: Record<string, string>
}

export interface CapLeft {
  kind: string
  noun: string
  left: number
  limit: number
}

export interface Common {
  ScriptsOn: boolean
  LeadsOn: boolean
  CapsLeft?: CapLeft[] | null
  NARANotice?: string
  SourceNames: Record<string, string>
  Words: Words
}

export interface Note {
  level: string
  code?: string
  message: string
}

export interface ShownNote {
  Level: string
  Message: string
  Count: number
}

export interface Step {
  Name: string
  Detail: string
  State: 'done' | 'current' | 'todo' | 'none'
}

export interface SlotStatus {
  slot: number
  state: string
  until?: string
  last_ok?: string
}

export interface KeyReport {
  origin: string
  services: { service: string; name: string; slots: SlotStatus[] }[]
  key_server_token?: string
}

export interface SourceRow {
  Name: string
  Display: string
  Supports: MediaType[] | null
  Enabled: boolean
  Reason: string
  Video: boolean
  Image: boolean
}

export interface Range {
  min: number
  max: number
}

export interface Defaults {
  Orientation: string
  MinShortSide: Partial<Record<MediaType, number>>
  ClipLength: Range
  MaxResults: Partial<Record<MediaType, number>>
  ClipsPerAsset: number
}

export interface RequestSummary {
  id: string
  created_at: string
  description: string
  media_types: MediaType[] | null
  state: string
}

export interface Prefill {
  Description: string
  SearchTerms: string
  Label: string
  Title: string
  ScriptID: string
}

export interface HomeData extends Common {
  Available: boolean
  Why: string
  Sources: SourceRow[] | null
  Defaults: Defaults
  Requests: RequestSummary[] | null
  Keys: KeyReport | null
  Prefill: Prefill | null
}

export interface License {
  id: string
  name: string
  url: string
  attribution_required: boolean
  share_alike: boolean
}

export interface Clip {
  clip_id: string
  asset_id: string
  mode: 'exact' | 'fast'
  requested_start: number
  requested_end: number
  output_duration: number
  file: string
  thumbnail: string
  label?: string
  source: string
  source_url: string
  title: string
  creator: string
  license: License
  credit: string
}

export interface VideoSource {
  asset_id: string
  title: string
  source: string
  source_url: string
  creator: string
  license: License
  flags: string[] | null
  score: number
  reason: string
  clip_count: number
  outcome: string
  cut_note?: string
}

export interface ImageItem {
  asset_id: string
  file: string
  thumbnail: string
  width: number
  height: number
  source: string
  source_url: string
  title: string
  creator: string
  license: License
  flags: string[] | null
  score: number
  credit: string
}

export interface Discovery {
  source: string
  url: string
  title: string
  channel: string
  license: string
  score: number
  reason: string
  chapter?: { start: number; title: string }
  thumbnail_url?: string
}

export interface Counts {
  candidates: number
  dropped: number
  scored: number
  kept: number
  downloaded: number
  clips?: number
  /** Clips or images the request asked for. */
  wanted?: number
}

export interface Origin {
  script_id: string
  script_title: string
  topic_id: string
  topic_label: string
}

export interface Results {
  request_id: string
  state: string
  updated_at: string
  request: {
    description: string
    search_terms: string
    search_terms_derived: boolean
    media_types: MediaType[] | null
    clip_length?: Range
  }
  counts: Partial<Record<MediaType, Counts>>
  video?: { clips: Clip[] | null; sources: VideoSource[] | null; credits_md: string }
  image?: { images: ImageItem[] | null; credits_md: string }
  discovery?: Discovery[] | null
  notes: Note[] | null
  dropped_by_reason: Record<string, number> | null
  origin?: Origin
}

export interface Sign {
  Icon: string
  Title: string
  Detail: string
  Big: string
  Unit: string
  Next: string
  Href: string
  Closed: boolean
}

export interface ResultsData extends Common {
  R: Results
  Pexels: boolean
  Coverr: boolean
  Unsplash: boolean
  Openverse: boolean
  DVIDS: boolean
  Soundtrack: Record<string, boolean> | null
  Terminal: boolean
  Sign: Sign
  Route: Step[]
  Keys: KeyReport | null
  Exact: number
  Fast: number
  Notes: ShownNote[] | null
  Origin: Origin | null
  OriginLink: boolean
}

export interface ScriptSummary {
  id: string
  created_at: string
  title: string
  format: string
  state: string
  topic_count: number
}

export interface ScriptsData extends Common {
  Available: boolean
  Why: string
  Scripts: ScriptSummary[] | null
  Keys: KeyReport | null
  Accept: string
  Exts: string
  MaxMB: number
}

export interface Excerpt {
  id: string
  text: string
  time?: number
}

export interface RunView {
  topic_id: string
  request_id: string
  created_at: string
  state: string
  clips: number
  images: number
  Thumbs: string[] | null
  Running: boolean
}

export interface TopicRow {
  id: string
  label: string
  description: string
  search_terms: string
  kind: string
  literal: boolean
  importance: number
  segments: string[] | null
  hidden: boolean
  ScriptID: string
  Excerpts: Excerpt[] | null
  Runs: RunView[] | null
  More: number
  Searched: boolean
}

export interface Settings {
  media_types: MediaType[]
  sources: string[]
  orientation: string
  min_short_side: Partial<Record<MediaType, number>>
  max_results: Partial<Record<MediaType, number>>
  clip_length?: Range
  clips_per_asset?: number
}

export interface Batch {
  kinds: string[]
  state: string
  message?: string
  batch_size: number
  total: number
  batches: number
  batch_no: number
  started: number
  current: string[] | null
}

export interface ScriptInfo {
  id: string
  created_at: string
  title: string
  file_name: string
  format: string
  focus: string
  bytes: number
}

export interface ScriptStatus {
  state: string
  updated_at: string
  progress: { done: number; total: number }
  notes: Note[] | null
}

export interface ScriptData extends Common {
  Closed: boolean
  Route: Step[]
  Searched: number
  Running: number
  Clips: number
  Images: number
  D: { topics?: { topics: unknown[] } | null; segments: number }
  S: ScriptInfo
  St: ScriptStatus
  Topics: TopicRow[] | null
  Hidden: TopicRow[] | null
  Kinds: string[] | null
  Terminal: boolean
  Sources: SourceRow[] | null
  Defaults: Defaults
  MaxBatch: number
  Available: boolean
  Why: string
  Keys: KeyReport | null
  HasText: boolean
  Batch: Batch | null
  BatchOn: boolean
}

export interface Niche {
  label: string
  queries: string[] | null
  about: string
}

export interface RunCounts {
  queries_searched: number
  videos_found: number
  channels_found: number
  channels_new: number
  dropped: Record<string, number> | null
  scored: number
  watched?: number
  with_email: number
  links_only: number
  nothing: number
}

export interface LeadRun {
  id: string
  created_at: string
  updated_at: string
  niche_file_id?: string
  niches: Niche[] | null
  published_after: string
  pages_per_query: number
  max_search_calls: number
  max_channels?: number
  want_emails?: number
  pending?: number
  state: string
  message?: string
  progress: { done: number; total: number }
  counts: RunCounts
  notes: Note[] | null
  batch?: number
  Queries: number
}

export interface NicheFileStatus {
  id: string
  created_at: string
  title: string
  file_name?: string
  format: string
  focus: string
  state: string
  progress: { done: number; total: number }
  notes: Note[] | null
}

export interface LeadCommon extends Common {
  Keys: KeyReport | null
  PagesPerQuery: number
  SearchLeft: number
  RunCalls: number[]
  MaxNiches: number
  MinFit: number
  /** Searches[n] is how many searches a page of a run with n niches takes. */
  Searches: number[]
  LLMOK: boolean
  LLMWhy: string
}

export interface LeadsData extends LeadCommon {
  Total: number
  Runs: LeadRun[] | null
  Active: boolean
  Files: NicheFileStatus[] | null
  Kinds: string[]
  AnyQueries: number
  AnyChannels: number
  WantEmails: number
  WantEmailsMax: number
  EmailSearchCalls: number
  Accept: string
  Exts: string
  MaxMB: number
}

export interface LeadLink {
  url: string
  kind: string
}

export interface LeadRow {
  channel_id: string
  title: string
  custom_url: string
  country: string
  subscribers: number
  subscribers_hidden: boolean
  fit: number
  style: string
  kind?: string
  verdict?: string
  watched?: number
  unconfirmed?: string[]
  emails: { address: string; type: string; from: string }[] | null
  follow?: { value: string }[] // saved to Follow up
  Mailed: boolean // a draft to it was opened from Follow up
  URL: string
  About: string
  Groups: { Kind: string; Name: string; Links: LeadLink[] | null; More: LeadLink[] | null }[] | null
  Class: 'email' | 'links' | 'nothing' | string
  Scored: boolean
  Shown: { Name: string; URL: string; Text: string }[] | null
  Hidden: number
}

export interface LeadRunData extends LeadCommon {
  R: LeadRun
  Batches: { N: number; Rows: LeadRow[] | null }[] | null
  Total: number
  Classes: Record<string, number> | null
  Terminal: boolean
  MoreCalls: number
  MorePending: number
  CanMore: boolean
  Route: Step[]
  Dropped: string[] | null
  Notes: ShownNote[] | null
}

/** FollowRow is an email or link saved to Follow up. */
export interface FollowRow {
  ChannelID: string
  Channel: string
  ChannelURL: string
  Value: string
  Text: string
  Name: string
  Site: string
  At: string
  Mailed?: string // when a draft to it was opened
}

export interface FollowGroup {
  Niche: string
  Rows: FollowRow[]
}

export interface FollowData extends LeadCommon {
  Emails: FollowGroup[]
  Links: FollowGroup[]
  NEmails: number
  NLinks: number
}

export interface NicheData extends LeadCommon {
  F: { status: NicheFileStatus; niches: ({ id: string } & Niche)[] | null }
  St: NicheFileStatus
  Terminal: boolean
  Busy: boolean
  Notes: ShownNote[] | null
}
