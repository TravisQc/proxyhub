import type { SubscriptionConditions } from '@/types'

export function parseConditions(raw: string): SubscriptionConditions {
  const empty: SubscriptionConditions = {
    airport_ids: [],
    invalid_airports: [],
    airports: [],
    regions: [],
    tags: [],
    keyword: ''
  }
  if (!raw) return empty
  try {
    const o = JSON.parse(raw) as Partial<SubscriptionConditions>
    if (!o || typeof o !== 'object' || Array.isArray(o))
      return { ...empty, invalid_airports: ['invalid_conditions'] }
    const strings = (v: unknown) =>
      Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : []
    const malformed =
      ['airports', 'invalid_airports', 'regions', 'tags'].some((key) => {
        const value = (o as Record<string, unknown>)[key]
        return value != null && (!Array.isArray(value) || value.some((x) => typeof x !== 'string'))
      }) ||
      (o.airport_ids != null &&
        (!Array.isArray(o.airport_ids) ||
          o.airport_ids.some((id) => !Number.isInteger(id) || id <= 0))) ||
      (o.keyword != null && typeof o.keyword !== 'string')
    return {
      airport_ids: Array.isArray(o.airport_ids)
        ? o.airport_ids.filter((id) => Number.isInteger(id) && id > 0)
        : [],
      invalid_airports: [
        ...strings(o.invalid_airports),
        ...(malformed ? ['invalid_conditions'] : [])
      ],
      airports: strings(o.airports),
      regions: strings(o.regions),
      tags: strings(o.tags),
      keyword: typeof o.keyword === 'string' ? o.keyword : ''
    }
  } catch {
    return { ...empty, invalid_airports: ['invalid_conditions'] }
  }
}

export function hasConditions(raw: string): boolean {
  const c = parseConditions(raw)
  return (
    (c.airport_ids?.length ?? 0) > 0 ||
    (c.invalid_airports?.length ?? 0) > 0 ||
    c.airports.length > 0 ||
    c.regions.length > 0 ||
    c.tags.length > 0 ||
    c.keyword.trim() !== ''
  )
}
