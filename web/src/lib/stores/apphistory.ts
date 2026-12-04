import { api } from '../api/client'
import type { MinAvgMax } from './resources'

/** One bucket of an app's recorded usage, summed over its containers. CPU is a
 *  share of the whole box (0-100 across every core); mem is bytes. */
export interface AppSpan {
  at: string
  cpu: MinAvgMax
  mem: MinAvgMax
  disk_read: number
  disk_write: number
  containers: number
  points: number
}

/** GET /api/apps/{id}/history. Same window and gap contract as the host history
 *  (empty buckets omitted, step_ms to break the line on), plus one folder-size
 *  point a day. `recording` false means this box records sizes only — `reason`
 *  says why, ready to show. */
export interface AppHistory {
  from: number
  to: number
  step_ms: number
  spans: AppSpan[]
  disk: { at: string; bytes: number }[]
  enabled: boolean
  recording: boolean
  reason?: string
}

export const fetchAppHistory = (id: string, from: number, to: number, points = 500) =>
  api.get<AppHistory>(
    `/api/apps/${encodeURIComponent(id)}/history?from=${from}&to=${to}&points=${points}`,
  )

/** GET /api/system/apphistory — every installed app's recorded usage over one
 *  window, for the sparklines of Settings › Resources › Apps. An app with nothing
 *  recorded in the window is absent; `recording` false (or `enabled` false) means
 *  nothing is recorded on this box, and the tab draws from the live channel only. */
export interface AppsHistory {
  from: number
  to: number
  step_ms: number
  apps: Record<string, AppSpan[]>
  enabled: boolean
  recording: boolean
}

export const fetchAppsHistory = (from: number, to: number, points = 60) =>
  api.get<AppsHistory>(`/api/system/apphistory?from=${from}&to=${to}&points=${points}`)
