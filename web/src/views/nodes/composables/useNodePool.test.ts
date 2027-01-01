import { describe, it, expect, vi } from 'vitest'
import client from '@/api/client'
import { useNodePool } from './useNodePool'

vi.mock('@/api/client', () => ({ default: { get: vi.fn() } }))

describe('shared node directory identity', () => {
  it('uses opaque node_id and preserves distinct configurations at one address', async () => {
    vi.mocked(client.get).mockResolvedValue({
      nodes: [
        {
          node_id: 'node-a',
          node_key: 'legacy',
          server: 'example.com',
          port: 443,
          origin_count: 2,
          source: 'shared'
        },
        {
          node_id: 'node-b',
          node_key: 'legacy',
          server: 'example.com',
          port: 443,
          origin_count: 1,
          source: 'my-airport',
          favorite: true
        }
      ]
    })
    const pool = useNodePool()
    await pool.load()
    expect(pool.nodes.value.map((n) => n.node_key)).toEqual(['node-a', 'node-b'])
    expect(pool.nodes.value[0]).toMatchObject({ source: 'shared', origin_count: 2 })
    expect(pool.nodes.value[1].favorite).toBe(true)
  })
})
