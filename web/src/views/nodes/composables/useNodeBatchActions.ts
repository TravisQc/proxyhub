import { computed, type Ref } from 'vue'
import type { BatchAction, BatchActionId } from '../components/NodeBatchBar.vue'
import type { Node as UnifiedNode } from '@/types'
import { useNodeDetection, type DetectionScope } from './useNodeDetection'
import { useBatchExam } from './useBatchExam'
import { useBatchStability } from './useBatchStability'
import { useBatchLatency } from './useBatchLatency'

// useNodeBatchActions 统一检查动作的编排:
//   主入口 测试延迟 = batch_latency(并发测真实代理延迟与连通性,无带宽下载测速);
//   高级下拉:出网快速检测(batch_detection)/ 出网+稳定性 / 补齐信息 / 深度体检(均无测速)。
// 单节点与批量共用同一套启动器,保证口径一致。
export function useNodeBatchActions(
  selection: Ref<UnifiedNode[]>,
  reload: () => Promise<void> | void,
  reloadExam: () => void
) {
  const {
    running: detecting,
    completed: detectCompleted,
    total: detectTotal,
    trigger,
    cancel
  } = useNodeDetection()

  const selectedKeys = () => selection.value.map((n) => n.node_key)

  // 解锁检测,完成后刷新数据与体检摘要(后端按稳定 node_id 在共享池中匹配)。
  const detect = (scope: DetectionScope) =>
    trigger(scope, async () => {
      await reload()
      reloadExam()
    })
  const detectSelected = () => detect({ type: 'selected', node_keys: selectedKeys() })
  const detectOne = (node: UnifiedNode) => detect({ type: 'selected', node_keys: [node.node_key] })
  const cancelDetection = () => cancel()
  const triggerCleanupDetection = (onComplete: () => void) =>
    trigger({ type: 'all' }, onComplete, '检测已启动，完成后自动刷新失败列表')

  const batchLatency = useBatchLatency(async () => {
    await reload()
  })
  const batchStability = useBatchStability(reloadExam)
  const batchExam = useBatchExam(async () => {
    await reload()
    reloadExam()
  })

  // 单节点补齐信息:与批量同走 batch_exam backfill(单键),完成后自动刷新。
  const backfillOne = (node: UnifiedNode) => batchExam.start([node.node_key], 'backfill')

  // 批量栏渲染描述:主入口「测试延迟」在前,其余诊断动作收进「高级」下拉。
  const batchActions = computed<BatchAction[]>(() => [
    {
      id: 'latency',
      label: '测试延迟',
      state: {
        running: batchLatency.running.value,
        completed: batchLatency.completed.value,
        total: batchLatency.total.value
      }
    },
    {
      id: 'detect',
      label: '出网快速检测',
      state: {
        running: detecting.value,
        completed: detectCompleted.value,
        total: detectTotal.value
      }
    },
    {
      id: 'stability',
      label: '出网+稳定性',
      state: {
        running: batchStability.running.value,
        completed: batchStability.completed.value,
        total: batchStability.total.value
      }
    },
    {
      id: 'exam',
      label: '补齐信息',
      state: {
        running: batchExam.running.value,
        completed: batchExam.completed.value,
        total: batchExam.total.value
      }
    },
    {
      id: 'exam-full',
      label: '深度体检',
      state: {
        running: batchExam.running.value,
        completed: batchExam.completed.value,
        total: batchExam.total.value
      }
    }
  ])

  const startLatencyKeys = (keys: string[]) => batchLatency.start(keys)
  const cancelLatency = () => batchLatency.cancel()

  // 批量分发:统一从选中集取作用域,交由对应任务启动器/取消。
  const onBatchStart = (id: BatchActionId) => {
    const keys = selectedKeys()
    if (keys.length === 0) return
    if (id === 'latency') batchLatency.start(keys)
    else if (id === 'exam') batchExam.start(keys, 'backfill')
    else if (id === 'exam-full') batchExam.start(keys, 'full')
    else if (id === 'detect') detectSelected()
    else if (id === 'stability') batchStability.start(keys)
  }
  const onBatchCancel = (id: BatchActionId) => {
    if (id === 'latency') batchLatency.cancel()
    else if (id === 'exam' || id === 'exam-full') batchExam.cancel()
    else if (id === 'detect') cancelDetection()
    else if (id === 'stability') batchStability.cancel()
  }

  return {
    detecting,
    detectOne,
    backfillOne,
    cancelDetection,
    triggerCleanupDetection,
    batchActions,
    onBatchStart,
    onBatchCancel,
    latencyRunning: batchLatency.running,
    latencyCompleted: batchLatency.completed,
    latencyTotal: batchLatency.total,
    startLatencyKeys,
    cancelLatency
  }
}
