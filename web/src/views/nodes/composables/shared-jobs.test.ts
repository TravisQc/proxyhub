import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h } from 'vue'
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import client from '@/api/client'
import { useAuthStore } from '@/stores/auth'
import { useBatchJob } from './useBatchJob'
import { useNodeDetection } from './useNodeDetection'

vi.mock('@/api/client', () => ({ default: { get: vi.fn(), post: vi.fn() } }))
vi.mock('element-plus', () => ({ ElMessage: { info: vi.fn(), error: vi.fn(), warning: vi.fn() } }))

const mountComposable = <T>(factory: () => T) => {
  let result: T
  const wrapper = mount(
    defineComponent({
      setup() {
        result = factory()
        return () => h('div')
      }
    })
  )
  return { wrapper, result: result! }
}

describe('shared detection request boundaries', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    useAuthStore().setAuth('alice', 'user')
    vi.clearAllMocks()
    vi.mocked(client.post).mockResolvedValue({})
  })

  it('ordinary users submit a nonempty selected set and detach without shared cancellation', async () => {
    const { wrapper, result } = mountComposable(useNodeDetection)
    await result.trigger({ type: 'all' })
    await result.trigger({ type: 'selected', node_keys: [] })
    expect(client.post).not.toHaveBeenCalled()
    await result.trigger({ type: 'selected', node_keys: ['node-opaque'] })
    expect(client.post).toHaveBeenCalledWith('/detection/trigger', {
      type: 'selected',
      node_keys: ['node-opaque']
    })
    await result.cancel()
    wrapper.unmount()
    expect(vi.mocked(client.post).mock.calls).toHaveLength(1)
  })

  it('batch requests reject an empty selection and closing progress only detaches', async () => {
    const { wrapper, result } = mountComposable(() =>
      useBatchJob({
        kind: 'batch_latency',
        key: 'batch_latency',
        startUrl: '/nodes/latency/batch',
        cancelUrl: '/nodes/latency/batch/cancel',
        actionLabel: '测试延迟'
      })
    )
    await result.start([])
    expect(client.post).not.toHaveBeenCalled()
    await result.start(['node-opaque'])
    await result.cancel()
    wrapper.unmount()
    expect(client.post).toHaveBeenCalledTimes(1)
    expect(client.post).toHaveBeenCalledWith('/nodes/latency/batch', { node_keys: ['node-opaque'] })
  })
})
