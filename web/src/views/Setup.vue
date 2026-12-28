<template>
  <AuthShell subtitle="系统初始化" wide>
    <p v-if="access === 'checking'" role="status">正在确认初始化状态…</p>
    <section v-else-if="access === 'failed'" class="setup-help" role="alert">
      <p>无法读取系统状态。请检查服务是否运行，以及管理地址是否正确。</p>
      <el-button @click="checkStatus">重新检查</el-button>
    </section>
    <section v-else-if="access === 'remote'" class="setup-help">
      <h2>请通过本机连接创建管理员</h2>
      <p>系统尚未初始化，没有默认账号。请勿尝试使用 admin 登录。</p>
      <p>在自己的电脑上运行以下命令，将 user@server 换成服务器的 SSH 用户名和地址：</p>
      <pre>ssh -N -L 18080:127.0.0.1:{{ port }} user@server</pre>
      <p>如果使用端口映射或反向代理，请把 {{ port }} 改为服务器上 ProxyHub 实际监听的端口。</p>
      <p>保持终端打开，在这台电脑的浏览器访问：</p>
      <pre>http://127.0.0.1:18080{{ appBase() }}/setup</pre>
      <el-button @click="checkStatus">重新检查初始化状态</el-button>
    </section>
    <template v-else>
      <el-steps :active="step" finish-status="success" align-center>
        <el-step title="管理员账户" />
        <el-step title="安全策略" />
        <el-step title="完成" />
      </el-steps>

      <div class="step-content">
        <!-- 步骤 1: 管理员账户 -->
        <div v-if="step === 0">
          <el-form :model="form" label-width="120px">
            <el-alert type="warning" :closable="false" class="step-alert">
              首次使用请创建管理员账号。没有默认密码，admin、root 等为保留用户名。
            </el-alert>
            <el-form-item label="用户名">
              <el-input v-model="form.username" placeholder="请输入用户名（非 admin）" />
            </el-form-item>
            <el-form-item label="密码">
              <el-input
                v-model="form.password"
                type="password"
                placeholder="至少 12 位"
                autocomplete="new-password"
                show-password
              />
            </el-form-item>
            <el-form-item label="确认密码">
              <el-input
                v-model="form.confirmPassword"
                type="password"
                placeholder="再次输入密码"
                autocomplete="new-password"
                show-password
              />
            </el-form-item>
          </el-form>
        </div>

        <!-- 步骤 2: 安全策略 -->
        <div v-if="step === 1">
          <el-form :model="form" label-width="180px">
            <el-form-item label="登录失败封禁阈值">
              <el-input-number v-model="form.banThreshold" :min="3" :max="10" />
              <span class="form-tip">连续失败此次数后封禁 IP</span>
            </el-form-item>
            <el-form-item label="封禁时长（小时）">
              <el-input-number v-model="form.banDuration" :min="1" :max="24" />
            </el-form-item>
          </el-form>
        </div>

        <!-- 步骤 3: 完成 -->
        <div v-if="step === 2">
          <el-result icon="success" title="初始化完成！">
            <template #sub-title>
              <p>系统已完成初始化，即将跳转到登录页面</p>
            </template>
          </el-result>
        </div>
      </div>

      <div class="step-actions">
        <el-button v-if="step > 0 && step < 2" :disabled="saving" @click="step--">上一步</el-button>
        <el-button v-if="step < 2" type="primary" :loading="saving" @click="nextStep">{{
          step === 1 ? '创建管理员' : '下一步'
        }}</el-button>
      </div>
    </template>
  </AuthShell>
</template>

<script setup lang="ts">
import { ref, reactive, onMounted } from 'vue'
import { useRouter } from 'vue-router'
import { ElMessage } from 'element-plus'
import AuthShell from '@/components/AuthShell.vue'
import client from '@/api/client'
import { getStatus } from '@/api/status'
import { appBase } from '@/utils/base'

const router = useRouter()
const step = ref(0)
const saving = ref(false)
const access = ref<'checking' | 'failed' | 'remote' | 'local'>('checking')
const port = window.location.port || '8080'

async function checkStatus() {
  access.value = 'checking'
  try {
    const status = await getStatus()
    if (status.initialized === true) {
      ElMessage.warning('系统已初始化')
      await router.replace('/login')
      return
    }
    if (status.initialized !== false) {
      access.value = 'failed'
      return
    }
    const loopback = ['localhost', '127.0.0.1', '[::1]'].includes(window.location.hostname)
    access.value =
      status.setup_local === false || (!loopback && window.location.protocol !== 'https:')
        ? 'remote'
        : 'local'
  } catch {
    access.value = 'failed'
  }
}
onMounted(checkStatus)

const form = reactive({
  username: '',
  password: '',
  confirmPassword: '',
  banThreshold: 5,
  banDuration: 1
})

const nextStep = async () => {
  if (saving.value || access.value !== 'local') return
  if (step.value === 0) {
    form.username = form.username.trim()
    if (['admin', 'root'].includes(form.username.toLowerCase())) {
      ElMessage.error('这是保留用户名，请换一个用户名')
      return
    }
    if (!form.username || form.username.length < 3) {
      ElMessage.error('用户名至少 3 位')
      return
    }
    if (form.password.length < 12) {
      ElMessage.error('密码至少 12 位')
      return
    }
    if (new TextEncoder().encode(form.password).length > 72) {
      ElMessage.error('密码不能超过 72 个字节')
      return
    }
    if (form.password !== form.confirmPassword) {
      ElMessage.error('两次密码不一致')
      return
    }
    step.value++
  } else if (step.value === 1) {
    saving.value = true
    try {
      await client.post(
        '/setup',
        {
          username: form.username,
          password: form.password,
          security: {
            ban_threshold: form.banThreshold,
            ban_duration: `${form.banDuration}h`
          }
        },
        { skipErrorToast: true }
      )
      step.value++
      setTimeout(() => router.replace('/login'), 2000)
    } catch (err) {
      const res = (err as { response?: { status?: number; data?: unknown } })?.response
      if (res?.status === 403) {
        access.value = 'remote'
      } else if (res?.status === 400) {
        const reason = typeof res.data === 'string' ? res.data.trim() : ''
        if (reason === 'system already initialized') {
          await checkStatus()
        } else {
          step.value = 0
          ElMessage.error(
            reason.includes('reserved')
              ? '这是保留用户名，请换一个用户名'
              : '请检查用户名和密码后重试'
          )
        }
      } else {
        ElMessage.error('初始化失败')
      }
    } finally {
      saving.value = false
    }
  }
}
</script>

<style scoped>
.setup-help {
  line-height: 1.65;
  color: var(--ph-text-secondary);
}

.setup-help h2 {
  font-size: 18px;
  color: var(--ph-text-primary);
}

.setup-help pre {
  padding: 12px;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  border-radius: var(--ph-radius);
  background: var(--ph-bg-page);
}

.step-alert {
  margin-bottom: var(--ph-space-5);
}

.step-content {
  margin: var(--ph-space-7) 0;
  min-height: 300px;
}

.step-actions {
  text-align: center;
  margin-top: var(--ph-space-6);
}

.form-tip {
  margin-left: var(--ph-space-2);
  color: var(--ph-text-secondary);
  font-size: var(--ph-text-xs);
}
</style>
