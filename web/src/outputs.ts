// A project's outputs (reports and other deliverables agents save with
// files_put), shaped for the Outputs view.
import type { Output } from './api.generated'

export interface OutputRow {
  output: Output
  name: string
  folder: string
  size: string
  by: string
  href: string
}

export function formatBytes(n: number): string {
  if (n >= 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MB`
  if (n >= 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${n} B`
}

// outputDownloadUrl is same-origin, so the session cookie authorises it.
export function outputDownloadUrl(projectId: string, path: string): string {
  return `/api/v1/projects/${encodeURIComponent(projectId)}/outputs/file?path=${encodeURIComponent(path)}`
}

export function outputRow(o: Output): OutputRow {
  const slash = o.path.lastIndexOf('/')
  return {
    output: o,
    name: slash < 0 ? o.path : o.path.slice(slash + 1),
    folder: slash < 0 ? '' : o.path.slice(0, slash),
    size: formatBytes(o.size),
    by: o.agent_id || 'You',
    href: outputDownloadUrl(o.project_id, o.path),
  }
}
