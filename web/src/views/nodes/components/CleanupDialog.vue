<template>
  <el-dialog v-model="visible" title="清理失败节点" width="480px">
    <div class="cleanup-detect">
      <el-button size="small" type="primary" :loading="detecting" @click="detectAllThenReload">
        一键检测全部并刷新
      </el-button>
      <span class="muted">先跑真实检测，再筛出失败节点</span>
    </div>
    <div v-if="failedNodes.length === 0" class="muted">
      当前没有不可用节点。可点上方「一键检测全部」后再回到此处。
    </div>
    <template v-else>
      <el-alert type="warning" :closable="false" class="cleanup-summary">
        <template #title>
          将为本人屏蔽 {{ failedNodes.length }} 个不可用节点，共享池和他人订阅保持原状。
        </template>
      </el-alert>
    </template>
    <template #footer>
      <el-button @click="visible = false">取消</el-button>
      <el-button
        type="danger"
        :loading="running"
        :disabled="failedNodes.length === 0"
        @click="confirmCleanup"
      >
        确认处理
      </el-button>
    </template>
  </el-dialog>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import type { Node, NodePage } from '@/types'
import client from '@/api/client'
import { apiErrorMessage } from '../utils'

// 清理失败节点只批量加入当前用户屏蔽名单。
const props = defineProps<{
  detecting: boolean
  // 由装配层注入共享的检测触发器,完成后回调刷新失败列表
  triggerDetection: (onComplete: () => void) => Promise<void>
}>()

const emit = defineEmits<{
  (e: 'done'): void
}>()

const visible = ref(false)
const running = ref(false)
const failedNodes = ref<Node[]>([])
// reloadFailedNodes 拉取全部不可用节点(排除已下架的,已不在订阅无需再处理)
const reloadFailedNodes = async () => {
  try {
    const data = await client.get<unknown, NodePage>('/nodes', {
      params: { available: 'false', stale: 'false', page_size: 1000, page: 1 }
    })
    failedNodes.value = data.nodes || []
    if (data.total && data.total > 1000) {
      ElMessage.warning(`失败节点超过 1000 个，仅加载前 1000 个`)
    }
  } catch (e) {
    ElMessage.error(apiErrorMessage(e, '加载失败节点列表失败'))
  }
}

const open = async () => {
  await reloadFailedNodes()
  visible.value = true
}

// 一键真实检测全部,完成后刷新失败节点列表(spec E 闭环)
const detectAllThenReload = () => {
  props.triggerDetection(async () => {
    await reloadFailedNodes()
    emit('done')
  })
}

const confirmCleanup = async () => {
  const keys = failedNodes.value.map((n) => n.node_id || n.node_key)
  if (keys.length === 0) return
  try {
    await ElMessageBox.confirm(
      '将为本人屏蔽 ' + keys.length + ' 个共享节点，可在屏蔽名单中恢复。确认？',
      '二次确认',
      { type: 'warning', confirmButtonText: '确认屏蔽', cancelButtonText: '取消' }
    )
  } catch {
    return
  }

  running.value = true
  try {
    const r = await client.post<unknown, { blocked: number }>('/nodes/cleanup', {
      node_keys: keys,
      action: 'block'
    })
    ElMessage.success('已为本人屏蔽 ' + (r.blocked || 0) + ' 个节点')
    visible.value = false
    emit('done')
  } catch (e) {
    ElMessage.error(apiErrorMessage(e, '清理失败'))
  } finally {
    running.value = false
  }
}

defineExpose({ open })
</script>

<style scoped>
.cleanup-detect {
  display: flex;
  align-items: center;
  gap: var(--ph-space-2);
  margin-bottom: var(--ph-space-3);
}
.cleanup-summary {
  margin-bottom: var(--ph-space-3);
}
.muted {
  color: var(--ph-text-secondary);
  font-size: var(--ph-text-sm);
}
</style>
