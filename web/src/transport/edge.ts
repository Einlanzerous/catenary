/* The edge's sign-in wall (CANT-400). Browser only: internal/client has no
 * counterpart, because no edge login stands in front of a rig.
 *
 * When the Cloudflare Access session lapses, Access answers every request with
 * a cross-origin redirect to its login before Catenary sees it. A `fetch` that
 * follows it fails as a TypeError, which reads as "offline", and nothing a
 * retry does can cure it: only a top-level navigation passes through the
 * login. So the client's own HTTP calls ask not to follow redirects, a
 * redirect comes back as `opaqueredirect`, and that is this state. It is not a
 * refusal of the Catenary credential, and nothing here touches it.
 *
 * A socket that fails to open cannot be told apart from a dead network, so the
 * `/sync` pulled beside each dial is the probe.
 */

/** At most one automatic navigation in this long, so an edge that keeps
 *  redirecting cannot make a reload loop. */
export const EDGE_RELOAD_MIN_INTERVAL_MS = 3 * 60_000

/** The query parameter the navigation carries: cache-busting, and the stamp's
 *  fallback where `sessionStorage` will not keep it. */
export const EDGE_PARAM = 'edge'
const STAMP_KEY = 'catenary.edge-reload'

/** The request was redirected, which Catenary never does: the edge did. */
export class EdgeAuthRequired extends Error {
  constructor() {
    super('the edge wants a sign-in before this request reaches Catenary')
    this.name = 'EdgeAuthRequired'
  }
}

/** `fetchFn` that does not follow redirects. A redirect calls `onEdge` and
 *  rejects, so no caller reads the empty response as an answer. */
export function edgeAwareFetch(fetchFn: typeof globalThis.fetch, onEdge: () => void): typeof globalThis.fetch {
  return async (input, init) => {
    const res = await fetchFn(input, { ...init, redirect: 'manual' })
    if (res.type === 'opaqueredirect') {
      onEdge()
      throw new EdgeAuthRequired()
    }
    return res
  }
}

/** What the recovery needs of the page it is in. */
export interface EdgePage {
  visible(): boolean
  online(): boolean
  /** When this tab last navigated for the edge, wall-clock ms; null if never. */
  lastReload(): number | null
  /** Record `now`, then navigate. */
  reload(now: number): void
}

/** The stamp the URL carried when this page loaded. */
let arrivedWith: number | null = null

/** Takes `?edge=` off the address bar, keeping the rest of the query and the
 *  `#/c/…` fragment. Called once, at the app's start. */
export function stripEdgeParam(
  loc: Pick<Location, 'pathname' | 'search' | 'hash'> = location,
  hist: Pick<History, 'state' | 'replaceState'> = history,
): void {
  const q = new URLSearchParams(loc.search)
  const raw = q.get(EDGE_PARAM)
  if (raw === null) return
  const at = Number(raw)
  arrivedWith = Number.isFinite(at) && at > 0 ? at : null
  q.delete(EDGE_PARAM)
  const rest = q.toString()
  hist.replaceState(hist.state, '', loc.pathname + (rest ? `?${rest}` : '') + loc.hash)
}

/** Where the navigation goes: this page, with a fresh `edge` stamp. */
export function edgeReloadUrl(loc: Pick<Location, 'pathname' | 'search' | 'hash'>, now: number): string {
  const q = new URLSearchParams(loc.search)
  q.set(EDGE_PARAM, String(now))
  return `${loc.pathname}?${q.toString()}${loc.hash}`
}

/** The browser's own. Never visible where there is no page (SSR, Node). */
export function browserEdgePage(): EdgePage {
  return {
    visible: () => typeof document !== 'undefined' && document.visibilityState === 'visible',
    // Navigating while offline swaps the app for the browser's error page.
    online: () => (globalThis.navigator as { onLine?: boolean } | undefined)?.onLine !== false,
    lastReload: () => {
      let kept = 0
      try {
        kept = Number(sessionStorage.getItem(STAMP_KEY)) || 0
      } catch {
        // Storage refused: the URL's stamp is what there is.
      }
      const last = Math.max(kept, arrivedWith ?? 0)
      return last > 0 ? last : null
    },
    reload: (now) => {
      try {
        sessionStorage.setItem(STAMP_KEY, String(now))
      } catch {
        // The URL carries it too.
      }
      location.replace(edgeReloadUrl(location, now))
    },
  }
}
