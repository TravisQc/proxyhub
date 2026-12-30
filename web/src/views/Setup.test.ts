import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import Setup from './Setup.vue'
import { getStatus } from '@/api/status'
import client from '@/api/client'
import { ElMessage } from 'element-plus'

vi.mock('@/api/status', () => ({
  getStatus: vi.fn()
}))

vi.mock('@/api/client', () => ({
  default: { post: vi.fn() }
}))

vi.mock('element-plus', () => ({
  ElMessage: { success: vi.fn(), error: vi.fn(), warning: vi.fn() }
}))

const routerReplace = vi.fn()
vi.mock('vue-router', () => ({
  useRouter: () => ({ replace: routerReplace })
}))

// AuthShell is a pure shell (background/card/brand); the tests care about
// the slotted wizard content only.
vi.mock('@/components/AuthShell.vue', () => ({
  default: {
    name: 'AuthShell',
    props: ['subtitle'],
    template: '<div class="auth-shell-stub"><slot /></div>'
  }
}))

const SimpleSlotStub = (name: string) =>
  defineComponent({
    name,
    setup(_, { slots }) {
      return () => h('div', { class: `${name}-stub` }, slots.default?.())
    }
  })

// el-input stub: controlled render emitting update, so tests can fill fields
const ElInputStub = defineComponent({
  name: 'ElInput',
  props: { modelValue: { type: String, default: '' } },
  emits: ['update:modelValue'],
  setup(props, { emit }) {
    return () =>
      h('input', {
        class: 'el-input-stub',
        value: props.modelValue,
        onInput: (e: Event) => emit('update:modelValue', (e.target as HTMLInputElement).value)
      })
  }
})

const ElButtonStub = defineComponent({
  name: 'ElButton',
  emits: ['click'],
  setup(_, { slots, emit }) {
    return () =>
      h('button', { class: 'el-button-stub', onClick: () => emit('click') }, slots.default?.())
  }
})

const ElResultStub = defineComponent({
  name: 'ElResult',
  props: { title: { type: String, default: '' } },
  setup(props, { slots }) {
    return () => h('div', { class: 'ElResult-stub' }, [props.title, slots['sub-title']?.()])
  }
})

const mountView = () =>
  mount(Setup, {
    global: {
      stubs: {
        'el-steps': SimpleSlotStub('ElSteps'),
        'el-step': SimpleSlotStub('ElStep'),
        'el-alert': SimpleSlotStub('ElAlert'),
        'el-form': SimpleSlotStub('ElForm'),
        'el-form-item': SimpleSlotStub('ElFormItem'),
        'el-input': ElInputStub,
        'el-input-number': SimpleSlotStub('ElInputNumber'),
        'el-result': ElResultStub,
        'el-button': ElButtonStub
      }
    }
  })

// reachSecurityStep fills valid credentials and advances to step 1
const reachSecurityStep = async (wrapper: ReturnType<typeof mountView>) => {
  const inputs = wrapper.findAll('.el-input-stub')
  await inputs[0].setValue('alice')
  await inputs[1].setValue('example-pass-123')
  await inputs[2].setValue('example-pass-123')
  await wrapper.find('.el-button-stub').trigger('click')
  await flushPromises()
}

describe('Setup 初始化守卫', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('系统已初始化时挂载即提示并跳转 /login', async () => {
    vi.mocked(getStatus).mockResolvedValue({ initialized: true })

    mountView()
    await flushPromises()

    expect(vi.mocked(ElMessage.warning)).toHaveBeenCalledWith('系统已初始化')
    expect(routerReplace).toHaveBeenCalledWith('/login')
  })

  it('未初始化时直接展示管理员创建向导，不限制来源并可直接提交创建', async () => {
    vi.mocked(getStatus).mockResolvedValue({ initialized: false })
    vi.mocked(client.post).mockResolvedValue({ ok: true })

    const wrapper = mountView()
    await flushPromises()

    expect(routerReplace).not.toHaveBeenCalled()
    expect(wrapper.text()).not.toContain('请通过本机连接创建管理员')
    expect(wrapper.findAll('.el-input-stub')).toHaveLength(3)

    await reachSecurityStep(wrapper)
    const buttons = wrapper.findAll('.el-button-stub')
    await buttons[1].trigger('click')
    await flushPromises()

    expect(vi.mocked(client.post)).toHaveBeenCalledWith(
      '/setup',
      {
        username: 'alice',
        password: 'example-pass-123',
        security: {
          ban_threshold: 5,
          ban_duration: '1h'
        }
      },
      { skipErrorToast: true }
    )
    expect(wrapper.text()).toContain('初始化完成')
  })

  it('状态不可用时显示重试，不显示账号输入框', async () => {
    vi.mocked(getStatus)
      .mockRejectedValueOnce(new Error('offline'))
      .mockResolvedValue({ initialized: false })
    const wrapper = mountView()
    await flushPromises()
    expect(wrapper.text()).toContain('重新检查')
    expect(wrapper.findAll('input')).toHaveLength(0)
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.findAll('input')).toHaveLength(3)
  })

  it('11 位密码在第一步就拦截', async () => {
    vi.mocked(getStatus).mockResolvedValue({ initialized: false })
    const wrapper = mountView()
    await flushPromises()
    const inputs = wrapper.findAll('input')
    await inputs[0].setValue('alice')
    await inputs[1].setValue('12345678901')
    await inputs[2].setValue('12345678901')
    await wrapper.get('button').trigger('click')
    expect(ElMessage.error).toHaveBeenCalledWith('密码至少 12 位')
    expect(client.post).not.toHaveBeenCalled()
  })

  it('已有其他窗口完成初始化时，复查状态后进入登录页', async () => {
    vi.mocked(getStatus)
      .mockResolvedValueOnce({ initialized: false })
      .mockResolvedValue({ initialized: true })
    vi.mocked(client.post).mockRejectedValue({
      response: { status: 400, data: 'system already initialized\n' }
    })

    const wrapper = mountView()
    await flushPromises()
    await reachSecurityStep(wrapper)

    // step 1 renders [上一步, 下一步]; the second one submits
    const buttons = wrapper.findAll('.el-button-stub')
    await buttons[1].trigger('click')
    await flushPromises()

    expect(vi.mocked(client.post)).toHaveBeenCalledTimes(1)
    expect(ElMessage.warning).toHaveBeenCalledWith('系统已初始化')
    expect(routerReplace).toHaveBeenCalledWith('/login')
  })

  it('保留用户名不能被误报为已经初始化', async () => {
    vi.mocked(getStatus).mockResolvedValue({ initialized: false })
    vi.mocked(client.post).mockRejectedValue({
      response: { status: 400, data: 'this username is reserved and cannot be used' }
    })
    const wrapper = mountView()
    await flushPromises()
    await reachSecurityStep(wrapper)
    await wrapper.findAll('button')[1].trigger('click')
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledWith('这是保留用户名，请换一个用户名')
    expect(wrapper.findAll('input')).toHaveLength(3)
    expect(routerReplace).not.toHaveBeenCalled()
  })

  it('服务端显式配置 setup_token 返回 403 时给出明确提示', async () => {
    vi.mocked(getStatus).mockResolvedValue({ initialized: false })
    vi.mocked(client.post).mockRejectedValue({ response: { status: 403 } })
    const wrapper = mountView()
    await flushPromises()
    await reachSecurityStep(wrapper)
    await wrapper.findAll('button')[1].trigger('click')
    await flushPromises()
    expect(ElMessage.error).toHaveBeenCalledWith(
      '服务端已配置初始化令牌（setup_token），请通过 X-Setup-Token 或移除该配置后再初始化'
    )
    expect(wrapper.text()).not.toContain('ssh -N -L')
    expect(routerReplace).not.toHaveBeenCalled()
  })

  it('非 400 失败保留通用文案「初始化失败」', async () => {
    vi.mocked(getStatus).mockResolvedValue({ initialized: false })
    vi.mocked(client.post).mockRejectedValue({ response: { status: 500 } })

    const wrapper = mountView()
    await flushPromises()
    await reachSecurityStep(wrapper)

    const buttons = wrapper.findAll('.el-button-stub')
    await buttons[1].trigger('click')
    await flushPromises()

    expect(vi.mocked(ElMessage.error)).toHaveBeenCalledWith('初始化失败')
    expect(vi.mocked(ElMessage.error)).not.toHaveBeenCalledWith('系统已初始化')
  })
})
