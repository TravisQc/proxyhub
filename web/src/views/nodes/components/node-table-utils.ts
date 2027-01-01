import type { ScoreLevel } from '@/components/exam/stability'
import { canGenerateShareLink } from '@/composables/useNodeShare'
import type { Node as UnifiedNode } from '@/types'

// TestCommand 行内检查下拉的指令集(无带宽测速):
//   latency   = 测延迟(主入口,单节点真实代理延迟测试)
//   detect    = 出网快速检测(含解锁目标)
//   stability = 出网+稳定性(SSE 弹框)
//   backfill  = 补齐信息(出网+解锁+短稳定性)
//   exam      = 深度体检(出网+稳定性+解锁,无测速)
export type TestCommand = 'latency' | 'backfill' | 'detect' | 'stability' | 'exam'

/**
 * Map stability score level to Element Plus tag type
 */
export function badgeTagType(level: ScoreLevel): 'success' | 'warning' | 'danger' {
  if (level === 'good') return 'success'
  if (level === 'fair') return 'warning'
  return 'danger'
}

/**
 * Check if a node can share link (protocol gate)
 */
export function canShare(row: UnifiedNode): boolean {
  return canGenerateShareLink(row)
}
