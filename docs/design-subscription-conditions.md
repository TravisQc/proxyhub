# 订阅动态查询(节点范围条件) - 设计

## 概述

不同订阅地址可配置不同的**节点范围**:一组结构化筛选条件(机场/地区/标签/关键词)。
拉取订阅时在**当前那一刻**对内存节点池按条件求值,得出该地址应下发的节点子集,
不落静态清单。因此机场刷新后订阅自动跟随,永不腐化。条件为空=全量(现状行为,零回归)。

本文描述"是什么、怎么运作",随代码演进。谓词求值实现见 `internal/subfilter`。

## 条件模型

条件存 `endpoints.conditions` 列(TEXT,JSON;空串=不筛选)。迁移见
`internal/store/migrations/013_endpoint_conditions.sql`(经 `addColumnIfMissing` 施加,
理由同 011:ADD COLUMN 的幂等标记是列存在性,不能走表存在性标记的 applyMigrationFile)。

```go
type Conditions struct {
    AirportIDs []int64 // 本人机场 ID,匹配节点有效 OriginIDs
    InvalidAirports []string // 无法解析的旧条件,保留限制与修复提示
    Regions  []string // 地区码(node.Region,如 HK/US)
    Tags     []string // 自动标签(node_tags 表)
    Keyword  string   // 节点名子串,大小写不敏感
}
```

## 谓词语义(与前端 `web/src/views/nodes/predicates.ts` 的对齐契约)

纯函数,对每个节点独立判定,**四维度全满足才命中(跨维度 AND)**:

| 维度 | 匹配对象 | 维度内语义 | 大小写 |
|---|---|---|---|
| AirportIDs | 节点有效来源 ID 集合 | OR(任一交集命中,同节点只下发一次) | 整数精确 |
| Regions | `node.Region` | OR(任一地区命中) | 精确 |
| Tags | `node_tags` 标签集 | **AND(全含才命中)** | 精确 |
| Keyword | `node.Name` 子串 | 单值 | 不敏感(折叠) |

**为何维度内 OR/AND 不同**:一个节点可以有多个有效来源,地区为单值,多选机场/地区表达"任一"(OR);
一个节点可带多个标签,多选标签取"全含"(AND)才能表达"US 且 Netflix 且稳定"这类交集意图。

**Regions 用识别地区码**(recognizer 从节点名识别的 HK/JP/US),不是出网国家码;
出网国家码走 `region:<CC>` 标签维度(来自体检出网段,见下)。二者是不同数据源的不同过滤。

**标签词表**由 `internal/nodetag/derive.go` 固定:解锁(`nf-full`/`nf-originals`/`yt-premium`/
`disney-plus`/`openai`/`claude`/`gemini`)、稳定(`stable-good`/`stable-fair`/`stable-poor`)、
出网质量(`fast`/`ipv6`/`hosting`/`residential`/`dns-leak`/`region:<CC>`)。
前端 UI 把解锁/稳定/出网分组呈现,`region:<CC>` 等动态标签允许自行输入(allow-create),
全部写入同一 `tags` 维度。标签从测试结果派生、落库存储、按四个时机重算(为何落库而非读时现算、
重算时机)见 [ADR 0023](adr/0023-auto-tag-derivation-persist-recompute.md)。

## 求值接入点(所见即所得)

`/sub` 与后台预览共用过滤链,保证 WYSIWYG:

```
内存池 -> filteredNodes(白/黑名单/屏蔽/可用性/延迟/去重) -> applyConditions(本地址条件) -> 标准化 -> 生成
```

- `applyConditions` 在**全局过滤链之后**收窄:条件在已可下发的节点上进一步取范围。
- 空条件短路返回原池(零回归)。
- 下架与全站禁用在所有模式前排除,个人精选、槽位与宕机免疫不能绕过。
- 旧机场名仅在端点原属主的机场集合中迁移解析。同名机场不跨用户匹配;非空但无法解析的条件保留失效哨兵与原因,不得清空为全池。
- 保存 `airport_ids` 时校验本人属主,伪造他人机场 ID 被拒绝。个人地区覆盖在条件求值前叠加,不会改共享地区事实或自动标签。
- 标签读取失败、条件 JSON 损坏时关闭该受限集合,不丢弃条件扩大下发。

## 相关端点

| 端点 | 用途 |
|---|---|
| `PUT /api/endpoints/{id}/conditions` | 保存某地址的条件(请求体即 Conditions;空条件落库为空串) |
| `POST /api/endpoints/preview-conditions` | 预览一组未保存条件的命中数(`{count,total}`),编辑时实时反馈 |
| `GET /api/endpoints/{id}/preview` | 预览该地址实际下发内容(已套用条件) |
