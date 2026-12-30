import { ref } from 'vue'
import { ElMessage } from 'element-plus'
import client from '@/api/client'
import type { NodeTestResult } from '@/types'
import type { UnifiedNode } from '../selfmerge'
import { useBatchJob } from './useBatchJob'

// 批量测试延迟:并发测节点真实代理延迟与连通性,不做下载/上传测速。
export function useBatchLatency(onDone?: () => void) {
  return useBatchJob(
    {
      kind: 'batch_latency',
      key: 'batch_latency',
      startUrl: '/nodes/latency/batch',
      cancelUrl: '/nodes/latency/batch/cancel',
      actionLabel: '测试延迟'
    },
    onDone
  )
}

// 单节点延迟测试:调用 /nodes/test mode=real(只测真实代理延迟与连通性,不测速),完成后刷新列表。
export function useSingleLatencyTest(reload: () => Promise<void> | void) {
  const testingLatencyKeys = ref<Set<string>>(new Set())

  const testLatencyOne = async (row: UnifiedNode) => {
    const key = row.node_key
    if (testingLatencyKeys.value.has(key)) return
    const next = new Set(testingLatencyKeys.value)
    next.add(key)
    testingLatencyKeys.value = next
    const target =
      row.self_node_id != null ? { self_node_id: row.self_node_id } : { node_key: row.node_key }
    try {
      const res = await client.post<unknown, NodeTestResult>('/nodes/test', {
        ...target,
        mode: 'real'
      })
      const label = row.display_name || row.name
      if (res.available) {
        ElMessage.success(`${label}：延迟 ${res.latency} ms`)
      } else {
        ElMessage.warning(`${label}：不可用${res.error ? `（${res.error}）` : ''}`)
      }
      await reload()
    } catch (e) {
      ElMessage.error(e instanceof Error ? e.message : '延迟测试失败')
    } finally {
      const done = new Set(testingLatencyKeys.value)
      done.delete(key)
      testingLatencyKeys.value = done
    }
  }

  return { testingLatencyKeys, testLatencyOne }
}
