export const TASK_PLAY_HALF_LIFE_MS = 7 * 24 * 3600 * 1000

/**
 * Compute real-time 7-day half-life Frecency score for a completed task's playback history.
 * Never-played tasks return 0 so played items float naturally to the top of each group.
 */
export function taskPlayFrecency(task, nowMs = Date.now()) {
  const score = Number(task?.play_score)
  if (!Number.isFinite(score) || score <= 0) return 0
  const ref = Number(task?.last_played_at) || 0
  if (!ref || nowMs <= ref) return score
  return score * Math.pow(2, -(nowMs - ref) / TASK_PLAY_HALF_LIFE_MS)
}

export function compareDoneByFrecency(a, b, nowMs, fallbackCompare) {
  const sa = taskPlayFrecency(a, nowMs)
  const sb = taskPlayFrecency(b, nowMs)
  if (Math.abs(sb - sa) > 1e-9) return sb - sa
  const la = Number(a?.last_played_at) || 0
  const lb = Number(b?.last_played_at) || 0
  if (la !== lb) return lb - la
  return fallbackCompare(a, b)
}
