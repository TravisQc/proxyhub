import { describe, it, expect, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { ElMessage } from 'element-plus'
import client from '@/api/client'
import AirportFormDialog from './AirportFormDialog.vue'

vi.mock('@/api/client', () => ({ default: { post: vi.fn(), put: vi.fn() } }))
vi.mock('element-plus', () => ({ ElMessage: { warning: vi.fn(), success: vi.fn() } }))

describe('机场名称冲突', () => {
  it.each(['post', 'put'] as const)('%s 冲突时提示原因，保留表单，允许重试', async (method) => {
    const airport = {
      id: 1,
      name: '机场 A',
      url: 'https://example.com',
      abbr: 'A',
      enabled: true,
      created_at: '2026-01-01T00:00:00Z'
    }
    const wrapper = mount(AirportFormDialog, {
      props: { modelValue: false, airport: method === 'put' ? airport : null },
      global: {
        stubs: {
          ElDialog: { template: '<div><slot name="footer" /></div>' },
          ElButton: { template: '<button><slot /></button>' },
          ElForm: true,
          ElFormItem: true,
          ElInput: true,
          ElRadio: true,
          ElRadioGroup: true,
          AirportUsageFields: true
        }
      }
    })
    await wrapper.setProps({ modelValue: true })
    const message = method === 'post' ? '机场名称已被占用' : '刷新进行中，请稍后再改名'
    vi.mocked(client[method])
      .mockRejectedValueOnce({
        isAxiosError: true,
        response: { status: 409, data: { error: message } }
      })
      .mockResolvedValueOnce(airport)
    const submit = wrapper.get('button:last-child')
    await submit.trigger('click')
    await flushPromises()
    expect(ElMessage.warning).toHaveBeenCalledWith(message)
    expect(wrapper.emitted('saved')).toBeUndefined()
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
    await submit.trigger('click')
    await flushPromises()
    expect(wrapper.emitted('saved')).toEqual([[airport, method === 'post']])
    expect(wrapper.emitted('update:modelValue')).toEqual([[false]])
    wrapper.unmount()
  })
})
