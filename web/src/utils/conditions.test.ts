import { describe, it, expect } from 'vitest'
import { hasConditions, parseConditions } from './conditions'

describe('shared pool source restrictions', () => {
  it('retains private airport IDs and unresolved names without widening the range', () => {
    const raw = JSON.stringify({ airport_ids: [7, 9], invalid_airports: ['old-airport'] })
    expect(parseConditions(raw)).toMatchObject({
      airport_ids: [7, 9],
      invalid_airports: ['old-airport']
    })
    expect(hasConditions(raw)).toBe(true)
    expect(hasConditions('{"invalid_airports":["missing"]}')).toBe(true)
  })

  it('keeps legacy owner-scoped names for server migration', () => {
    expect(parseConditions('{"airports":["same-name"]}').airports).toEqual(['same-name'])
    expect(hasConditions('{"airports":["same-name"]}')).toBe(true)
  })

  it('malformed nonempty configuration remains restrictive', () => {
    for (const raw of ['not-json', 'null', '[]', '{"airport_ids":["7"]}', '{"regions":"HK"}']) {
      expect(parseConditions(raw).invalid_airports).toContain('invalid_conditions')
      expect(hasConditions(raw)).toBe(true)
    }
    expect(hasConditions('')).toBe(false)
  })
})
