import { findTaskForMedia } from './format.js'

export function matchesSearchFilter(hit, filter, tasks, filterOption) {
  if (!filter || filter === 'all') return true
  if (filter === 'undownloaded') return !findTaskForMedia(tasks?.filter(task => task.status === 'done'), hit)
  if (!filterOption?.match) return true
  return Array.isArray(hit.matched_filters) && hit.matched_filters.includes(filter)
}
