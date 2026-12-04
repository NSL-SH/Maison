// Single WebSocket connection to /ws, multiplexed by channel. Channels are
// subscribed lazily (only while a component wants them) and re-subscribed after
// reconnects, matching the backend's subscribe-gated sampling.
//
// A tab nobody is looking at is not watching: once the page has been hidden for
// PAUSE_AFTER_MS, every channel is unsubscribed — the connection stays open — and
// re-subscribed the moment the page is shown again. The backend samples only for
// subscribers (system stats every 2 s, per-app stats every 3 s, the Resources page's
// breakdown every 2 s), so a dashboard left open in a background tab all day used to
// keep the box sampling all day. Every channel answers a subscribe with an immediate
// snapshot (live/hub.go, client.snapshot), so the page is current again at once.

type Handler = (data: unknown) => void

/** How long a hidden page keeps its channels. Long enough that switching to another
 *  tab and back does not churn subscriptions; short enough that a forgotten tab costs
 *  the box nothing. */
const PAUSE_AFTER_MS = 30_000

class LiveClient {
  private ws: WebSocket | null = null
  private handlers = new Map<string, Set<Handler>>()
  private subscribed = new Set<string>()
  private reconnectTimer: number | null = null
  private started = false
  private paused = false
  private pauseTimer: number | null = null

  constructor() {
    if (typeof document !== 'undefined') {
      document.addEventListener('visibilitychange', () => this.onVisibility())
    }
  }

  connect() {
    if (this.started && this.ws) return
    this.started = true
    const proto = location.protocol === 'https:' ? 'wss' : 'ws'
    const ws = new WebSocket(`${proto}://${location.host}/ws`)
    this.ws = ws
    ws.onopen = () => {
      if (this.paused) return // re-subscribed when the page is shown
      for (const ch of this.subscribed) this.raw('subscribe', ch)
    }
    ws.onmessage = (ev) => {
      try {
        const env = JSON.parse(ev.data)
        const set = this.handlers.get(env.channel ?? env.type)
        if (set) for (const h of set) h(env.data)
      } catch {
        /* ignore malformed frames */
      }
    }
    ws.onclose = () => {
      this.ws = null
      this.scheduleReconnect()
    }
    ws.onerror = () => ws.close()
  }

  private scheduleReconnect() {
    if (this.reconnectTimer != null) return
    this.reconnectTimer = window.setTimeout(() => {
      this.reconnectTimer = null
      this.connect()
    }, 2000)
  }

  private onVisibility() {
    if (document.visibilityState === 'hidden') {
      if (this.pauseTimer == null && !this.paused) {
        this.pauseTimer = window.setTimeout(() => {
          this.pauseTimer = null
          this.paused = true
          for (const ch of this.subscribed) this.raw('unsubscribe', ch)
        }, PAUSE_AFTER_MS)
      }
      return
    }
    if (this.pauseTimer != null) {
      window.clearTimeout(this.pauseTimer)
      this.pauseTimer = null
    }
    if (this.paused) {
      this.paused = false
      for (const ch of this.subscribed) this.raw('subscribe', ch)
    }
  }

  private raw(type: string, channel: string, id?: string) {
    if (this.ws && this.ws.readyState === WebSocket.OPEN) {
      this.ws.send(JSON.stringify({ type, channel, id }))
    }
  }

  /** Subscribe to a channel; returns an unsubscribe function. */
  subscribe(channel: string, handler: Handler): () => void {
    let set = this.handlers.get(channel)
    if (!set) {
      set = new Set()
      this.handlers.set(channel, set)
    }
    set.add(handler)
    if (!this.subscribed.has(channel)) {
      this.subscribed.add(channel)
      if (!this.paused) this.raw('subscribe', channel)
    }
    return () => {
      set!.delete(handler)
      if (set!.size === 0) {
        this.handlers.delete(channel)
        this.subscribed.delete(channel)
        if (!this.paused) this.raw('unsubscribe', channel)
      }
    }
  }
}

export const live = new LiveClient()
