<template>
  <div>
    <PageHeader>
      <span v-if="lastUpdate" class="muted">最后更新：{{ formatTime(lastUpdate) }}</span>
      <span v-if="latencyRunning" class="muted num">
        测延迟 {{ latencyCompleted }}/{{ latencyTotal }}
        <el-button link type="warning" size="small" @click="cancelLatency">停止查看</el-button>
      </span>
      <el-button
        v-else-if="auth.isSuperAdmin"
        :disabled="filtered.length === 0"
        @click="testAllFilteredLatency"
      >
        测试全部延迟
      </el-button>
    </PageHeader>

    <el-alert
      v-if="referenceIssues.length"
      type="warning"
      :closable="false"
      class="reference-issues"
    >
      <template #title>有 {{ referenceIssues.length }} 项个人节点引用需要修复</template>
      <div v-for="(issue, i) in referenceIssues" :key="i">
        {{ issue.kind }} · {{ issue.legacy_key }}：{{ issue.reason }}
      </div>
      <div>失效精选、槽位和机场限制会继续保留，修复前不会扩大订阅范围。</div>
    </el-alert>
    <el-alert
      type="info"
      :closable="false"
      title="检测结果与来源数量全站共享；收藏、屏蔽、名称和槽位仅影响本人。"
      class="reference-issues"
    />
    <el-card>
      <!-- 名称槽位(ADR 0047 / issue #98):用户级统一命名层,综合管理中 -->
      <SlotSection ref="slotSection" :nodes="unifiedRows" @changed="loadPool" />

      <NodeFilterBar
        v-model:source="criteria.source"
        v-model:region="criteria.region"
        v-model:keyword="criteria.keyword"
        v-model:type="criteria.type"
        v-model:available="criteria.available"
        v-model:blocked="criteria.blocked"
        v-model:stale="criteria.stale"
        v-model:tags="criteria.tags"
        v-model:unlock="criteria.unlock"
        v-model:stability-band="criteria.stabilityBand"
        v-model:favorite="criteria.favorite"
        :regions="regions"
        :sources="airportSources"
        :tag-options="tagOptions"
        :unlock-targets="unlockTargets"
        :detecting="detecting"
        :favorite-count="favoriteCount"
        @cancel-detect="cancelDetection"
      />

      <NodeBatchBar
        v-if="effectiveSelection.length > 0"
        :count="effectiveSelection.length"
        :blockable-count="selectableSelection.length"
        :actions="batchActions"
        :super-admin="auth.isSuperAdmin"
        @block="blockSelected"
        @unblock="unblockSelected"
        @start="onBatchStart"
        @cancel="onBatchCancel"
        @more-command="onMoreCommand"
      />

      <!-- Gmail 式提示条(issue #52):选中全部筛选结果入口;翻页不清除,改筛选条件自动退出 -->
      <SelectAllBar
        v-if="selectAllPromptVisible"
        :all-filtered="allFilteredSelected"
        :page-count="selection.length"
        :total="total"
        @enter="enterAllFiltered"
        @exit="exitAllFiltered"
      />

      <NodeTable
        :nodes="pagedNodes"
        :loading="loading"
        :detecting="detecting"
        :page="pagination.page"
        :page-size="pagination.pageSize"
        :total="total"
        :exam-summaries="examSummaries"
        :running-exam-keys="runningExamKeys"
        :testing-latency-keys="testingLatencyKeys"
        :slot-keys="slotKeysSet"
        :has-active-filter="isActiveCriteria(criteria)"
        :super-admin="auth.isSuperAdmin"
        @selection-change="onSelectionChange"
        @sort-change="onSortChange"
        @page-change="setPage"
        @size-change="setPageSize"
        @view="openDetail"
        @toggle-favorite="toggleFavorite"
        @edit-override="openOverride"
        @assign-slot="openAssignSlot"
        @toggle-global-disabled="toggleGlobalDisabled"
        @block="blockNode"
        @unblock="unblockNode"
        @refresh-name="refreshNameOne"
        @test="runTest"
        @copy-link="copyNodeShareLink"
        @show-qr="showNodeQR"
        @go-airports="router.push({ name: 'Airports' })"
      />

      <NodeDetailDrawer
        v-model="detailVisible"
        :node="detailNode"
        :detecting="detecting"
        :running-exam-keys="runningExamKeys"
        @action="onNodeAction"
      />
      <NodeOverrideDialog ref="overrideDialog" :regions="regions" @saved="reload" />
      <SourceBlockDialog ref="sourceBlockDialog" :sources="airportSources" @done="reload" />
      <CleanupDialog
        ref="cleanupDialog"
        :detecting="detecting"
        :trigger-detection="triggerCleanupDetection"
        @done="reload"
      />
      <PurgeAirportDialog ref="purgeDialog" @done="reload" />
      <NodeStabilityDialog ref="stabilityDialog" />
      <NodeExamDialog ref="examDialog" />
      <QRCodeDialog
        ref="qrDialog"
        v-model="qrDialogVisible"
        title="节点分享二维码"
        hint="使用客户端扫码即可导入此节点"
      />
    </el-card>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import NodeStabilityDialog from '@/components/NodeStabilityDialog.vue'
import NodeExamDialog from '@/components/NodeExamDialog.vue'
import PageHeader from '@/components/PageHeader.vue'
import QRCodeDialog from '@/components/QRCodeDialog.vue'
import NodeFilterBar from './components/NodeFilterBar.vue'
import NodeBatchBar from './components/NodeBatchBar.vue'
import SelectAllBar from './components/SelectAllBar.vue'
import NodeTable from './components/NodeTable.vue'
import type { TestCommand } from './components/node-table-utils'
import NodeDetailDrawer from './components/NodeDetailDrawer.vue'
import NodeOverrideDialog from './components/NodeOverrideDialog.vue'
import SlotSection from './components/SlotSection.vue'
import SourceBlockDialog from './components/SourceBlockDialog.vue'
import CleanupDialog from './components/CleanupDialog.vue'
import PurgeAirportDialog from './components/PurgeAirportDialog.vue'
import { useNodePool } from './composables/useNodePool'
import { useNodeQuery } from './composables/useNodeQuery'
import { useNodeUrlState } from './composables/useNodeUrlState'
import { useNodeBatch } from './composables/useNodeBatch'
import { useNodeBatchActions } from './composables/useNodeBatchActions'
import { useSingleLatencyTest } from './composables/useBatchLatency'
import { useSelectAllFiltered } from './composables/useSelectAllFiltered'
import { useExamSummaries } from './composables/useExamSummaries'
import { useRunningExams } from './composables/useRunningExams'
import type { Node as UnifiedNode } from '@/types'
import client from '@/api/client'
import { useAuthStore } from '@/stores/auth'
import { applyFavoriteOverrides, useNodeFavorites } from './composables/useNodeFavorites'
import { tagsOf, unlockTargetsOf } from './nodecells'
import { formatTime } from './utils'
import { isActiveCriteria } from './predicates'
import { copyNodeLink, getNodeShareLink } from '@/composables/useNodeShare'

const router = useRouter()
const route = useRoute()
const auth = useAuthStore()
const referenceIssues = ref<{ kind: string; legacy_key: string; reason: string }[]>([])
const toggleGlobalDisabled = async (row: UnifiedNode) => {
  if (!auth.isSuperAdmin) return
  await client.put(
    '/shared-nodes/' + encodeURIComponent(row.node_id || row.node_key) + '/disabled',
    { disabled: !row.global_disabled }
  )
  await reload()
}

// 数据源:共享节点事实叠加当前用户的个人注解。
const {
  nodes: poolNodes,
  regions,
  airportSources,
  loading,
  lastUpdate,
  load: loadPool,
  loadRegions,
  loadAirportSources
} = useNodePool()

const reload = async () => {
  await loadPool()
  const data = await client.get<unknown, { items: typeof referenceIssues.value }>(
    '/node-reference-issues'
  )
  referenceIssues.value = data.items || []
  resetOverrides() // 池已以服务端值重建，丢弃收藏乐观覆盖（issue #83）
}

const { favoriteOverrides, toggleFavorite, resetOverrides } = useNodeFavorites()

const unifiedRows = computed<UnifiedNode[]>(() =>
  applyFavoriteOverrides(poolNodes.value, favoriteOverrides.value)
)
const favoriteCount = computed(() => unifiedRows.value.filter((n) => n.favorite).length)
const tagOptions = computed(() => tagsOf(unifiedRows.value))
const unlockTargets = computed(() => unlockTargetsOf(unifiedRows.value))
const { criteria, pagination, total, filtered, pagedNodes, onSortChange, setPage, setPageSize } =
  useNodeQuery(unifiedRows)

const {
  selection,
  allFiltered: allFilteredSelected,
  promptVisible: selectAllPromptVisible,
  effectiveSelection,
  onSelectionChange,
  enter: enterAllFiltered,
  exit: exitAllFiltered
} = useSelectAllFiltered({ filtered, pagedNodes, criteria })
const { summaries: examSummaries, reload: reloadExam } = useExamSummaries(pagedNodes)

const {
  selectableSelection,
  blockNode,
  unblockNode,
  blockSelected,
  unblockSelected,
  refreshNamesSelected,
  refreshNameOne
} = useNodeBatch(reload, effectiveSelection)

// 检查动作(测试延迟 / 出网快速检测 / 出网+稳定性 / 补齐信息 / 深度体检)的统一编排:
const {
  detecting,
  detectOne,
  backfillOne,
  cancelDetection,
  triggerCleanupDetection,
  batchActions,
  onBatchStart,
  onBatchCancel,
  latencyRunning,
  latencyCompleted,
  latencyTotal,
  startLatencyKeys,
  cancelLatency
} = useNodeBatchActions(effectiveSelection, reload, reloadExam)

const testAllFilteredLatency = () => {
  const keys = filtered.value.filter((n) => !n.stale).map((n) => n.node_key)
  if (keys.length === 0) return
  startLatencyKeys(keys)
}

const { runningExamKeys } = useRunningExams()

const sourceBlockDialog = ref<InstanceType<typeof SourceBlockDialog> | null>(null)
const cleanupDialog = ref<InstanceType<typeof CleanupDialog> | null>(null)
const purgeDialog = ref<InstanceType<typeof PurgeAirportDialog> | null>(null)
const onMoreCommand = (cmd: string) => {
  if (cmd === 'refresh-names') refreshNamesSelected()
  else if (cmd === 'block-source') sourceBlockDialog.value?.open()
  else if (cmd === 'purge-airport' && auth.isSuperAdmin) purgeDialog.value?.open()
  else if (cmd === 'cleanup' && auth.isSuperAdmin) cleanupDialog.value?.open()
}

const detailVisible = ref(false)
const detailNode = ref<UnifiedNode | null>(null)
const detailNodeKey = ref<string | null>(null)
const openDetail = (row: UnifiedNode) => {
  detailNode.value = row
  detailNodeKey.value = row.node_key
  detailVisible.value = true
}
watch(detailVisible, (visible) => {
  if (!visible) detailNodeKey.value = null
})
const overrideDialog = ref<InstanceType<typeof NodeOverrideDialog> | null>(null)
const openOverride = (row: UnifiedNode) => overrideDialog.value?.open(row)
const slotSection = ref<InstanceType<typeof SlotSection> | null>(null)
const slotKeysSet = computed(() => slotSection.value?.slotKeys ?? new Set<string>())
const openAssignSlot = (row: UnifiedNode) => slotSection.value?.openAssign(row)

// 单节点检查始终提交稳定节点身份。
const stabilityDialog = ref<InstanceType<typeof NodeStabilityDialog> | null>(null)
const examDialog = ref<InstanceType<typeof NodeExamDialog> | null>(null)
const qrDialog = ref<InstanceType<typeof QRCodeDialog> | null>(null)
const qrDialogVisible = ref(false)
const { testingLatencyKeys, testLatencyOne } = useSingleLatencyTest(reload)

const testTarget = (row: UnifiedNode) => ({ node_key: row.node_id || row.node_key })

// 行内/抽屉单节点检查:主入口 latency = 测延迟;其余高级动作无测速。
const runNodeAction = (row: UnifiedNode, cmd: TestCommand) => {
  const label = row.display_name || row.name
  const target = testTarget(row)
  switch (cmd) {
    case 'latency':
      return testLatencyOne(row)
    case 'backfill':
      return backfillOne(row)
    case 'detect':
      // 全语义任务口径:与批量共用 batch_detection(单节点即 node_keys 只含本节点)。
      return detectOne(row)
    case 'stability':
      return stabilityDialog.value?.open(target, label)
    case 'exam':
      return examDialog.value?.open(target, label, row.server)
  }
}
// 表格行 @test 与抽屉 @action 共用同一分发。
const runTest = runNodeAction
const onNodeAction = runNodeAction

// 节点分享:复制链接与二维码
const copyNodeShareLink = async (node: UnifiedNode) => {
  await copyNodeLink(node)
}
const showNodeQR = async (node: UnifiedNode) => {
  try {
    const uri = await getNodeShareLink(node)
    qrDialog.value?.show(uri)
  } catch {
    // Error already handled by getNodeShareLink via ElMessage
  }
}

// URL 状态同步:筛选条件与详情抽屉双向绑定到 query。
const { restoreFromUrl } = useNodeUrlState(criteria, detailVisible, detailNodeKey)

// 深链:从 URL 恢复本人筛选条件。
onMounted(async () => {
  restoreFromUrl()
  if (route.query.tab) router.replace({ query: { ...route.query, tab: undefined } })

  loadRegions()
  loadAirportSources()
  await reload()

  // URL 带 detail 参数时,数据加载后自动打开对应节点详情
  if (detailNodeKey.value) {
    const targetNode = unifiedRows.value.find((n) => n.node_key === detailNodeKey.value)
    if (targetNode) openDetail(targetNode)
  }
})
</script>

<style scoped>
.reference-issues {
  margin-bottom: var(--ph-space-3);
}
.muted {
  color: var(--ph-text-secondary);
  font-size: var(--ph-text-sm);
}
.num {
  font-variant-numeric: tabular-nums;
}
</style>
