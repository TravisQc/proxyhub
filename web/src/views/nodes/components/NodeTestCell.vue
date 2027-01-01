<template>
  <span class="row-ops" @click.stop>
    <!-- 主入口「测延迟」:只测真实代理延迟与连通性,不做下载/上传测速 -->
    <el-button
      link
      type="primary"
      :loading="testingLatencyKeys.has(row.node_key)"
      @click="emit('test', row, 'latency')"
    >
      测延迟
    </el-button>
    <el-dropdown
      size="small"
      trigger="click"
      @command="(cmd: TestCommand) => emit('test', row, cmd)"
    >
      <el-button link>
        高级
        <el-icon><ArrowDown /></el-icon>
      </el-button>
      <template #dropdown>
        <el-dropdown-menu>
          <el-dropdown-item command="detect" :disabled="detecting">
            {{ detecting ? '出网快速检测（进行中）' : '出网快速检测' }}
          </el-dropdown-item>
          <el-dropdown-item command="stability">出网+稳定性</el-dropdown-item>
          <el-dropdown-item command="backfill">
            {{ runningExamKeys.has(row.node_key) ? '补齐信息（查看进度）' : '补齐信息' }}
          </el-dropdown-item>
          <el-dropdown-item command="exam" divided>深度体检</el-dropdown-item>
        </el-dropdown-menu>
      </template>
    </el-dropdown>
    <el-button
      link
      type="primary"
      :icon="DocumentCopy"
      title="复制链接"
      :disabled="!canShare(row)"
      @click="emit('copy-link', row)"
    />
    <el-button
      link
      type="primary"
      :icon="Grid"
      title="二维码"
      :disabled="!canShare(row)"
      @click="emit('show-qr', row)"
    />
  </span>
</template>

<script setup lang="ts">
import { ArrowDown, DocumentCopy, Grid } from '@element-plus/icons-vue'
import { canShare, type TestCommand } from './node-table-utils'
import type { Node as UnifiedNode } from '@/types'

withDefaults(
  defineProps<{
    row: UnifiedNode
    detecting: boolean
    runningExamKeys: Set<string>
    testingLatencyKeys?: Set<string>
  }>(),
  { testingLatencyKeys: () => new Set() }
)

const emit = defineEmits<{
  (e: 'test', row: UnifiedNode, cmd: TestCommand): void
  (e: 'copy-link', row: UnifiedNode): void
  (e: 'show-qr', row: UnifiedNode): void
}>()
</script>

<style scoped>
.row-ops {
  display: inline-flex;
  align-items: center;
  gap: var(--ph-space-1);
}
</style>
