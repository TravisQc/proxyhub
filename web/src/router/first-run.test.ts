import { createPinia, setActivePinia } from 'pinia'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getStatus } from '@/api/status'
import router from './index'

vi.mock('@/api/status', () => ({ getStatus: vi.fn() }))
vi.mock('@/views/Login.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/views/Setup.vue', () => ({ default: { template: '<div />' } }))

describe('首次访问管理界面', () => {
  beforeEach(async () => {
    setActivePinia(createPinia())
    vi.mocked(getStatus).mockReset()
    await router.push('/setup')
  })

  it.each(['/', '/login', '/nodes'])('未初始化时访问 %s 不展示登录表单', async (path) => {
    vi.mocked(getStatus).mockResolvedValue({ initialized: false })
    await router.push(path)
    expect(getStatus).toHaveBeenCalled()
    expect(router.currentRoute.value.name).toBe('Setup')
  })

  it('完成初始化后访问首页进入正常登录流程', async () => {
    vi.mocked(getStatus).mockResolvedValue({ initialized: true })
    await router.push('/')
    expect(router.currentRoute.value.name).toBe('Login')
  })

  it('状态异常时不让用户盲试密码', async () => {
    vi.mocked(getStatus).mockRejectedValue(new Error('offline'))
    await router.push('/login')
    expect(router.currentRoute.value.name).toBe('Setup')
  })
})
