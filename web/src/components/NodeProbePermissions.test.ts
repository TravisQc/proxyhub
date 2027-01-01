import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createPinia, setActivePinia } from 'pinia'
import { useAuthStore } from '@/stores/auth'
import NodeExamDialog from './NodeExamDialog.vue'
import NodeStabilityDialog from './NodeStabilityDialog.vue'

vi.mock('element-plus', () => ({ ElMessage: vi.fn() }))

describe.each([
  { component: NodeExamDialog, action: '重新体检', endpoint: '/nodes/exam/stream' },
  { component: NodeStabilityDialog, action: '重新检查', endpoint: '/nodes/stability/stream' }
])('shared probe force permissions: $action', ({ component, action, endpoint }) => {
  const sources: {
    url: string
    onmessage: ((event: { data: string }) => void) | null
    onopen: (() => void) | null
    onerror: (() => void) | null
    close: ReturnType<typeof vi.fn>
  }[] = []

  beforeEach(() => {
    setActivePinia(createPinia())
    sources.length = 0
    vi.stubGlobal(
      'EventSource',
      vi.fn((url: string) => {
        const source = { url, onmessage: null, onopen: null, onerror: null, close: vi.fn() }
        sources.push(source)
        return source
      })
    )
  })

  afterEach(() => vi.unstubAllGlobals())

  const openCompleted = async (role: string) => {
    useAuthStore().setAuth('viewer', role)
    const wrapper = mount(component, {
      global: {
        stubs: {
          ElDialog: { template: '<div><slot name="footer" /></div>' },
          ElButton: { template: '<button><slot /></button>' },
          ElTag: true,
          ExamReportLayout: true,
          ExamShareDialog: { template: '<div />', inheritAttrs: false },
          EgressSection: true,
          StabilitySection: true
        }
      }
    })
    wrapper.vm.open({ node_key: 'node-shared' }, 'shared node')
    await nextTick()
    expect(sources[0].url).toContain(endpoint)
    expect(sources[0].url).not.toContain('force=1')
    sources[0].onopen?.()
    sources[0].onmessage?.({ data: JSON.stringify({ phase: 'done', seq: 1 }) })
    await nextTick()
    return wrapper
  }

  it('ordinary users can view results without a force action', async () => {
    const wrapper = await openCompleted('user')
    expect(wrapper.text()).not.toContain(action)
    expect(sources).toHaveLength(1)
    wrapper.unmount()
  })

  it('super admins can force a fresh execution', async () => {
    const wrapper = await openCompleted('super_admin')
    const button = wrapper.findAll('button').find((candidate) => candidate.text() === action)
    expect(button).toBeDefined()
    await button!.trigger('click')
    expect(sources).toHaveLength(2)
    expect(sources[1].url).toContain('force=1')
    wrapper.unmount()
  })
})
