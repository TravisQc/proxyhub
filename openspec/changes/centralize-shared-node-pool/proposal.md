# 统一共享节点池变更提案

## Why

当前同一个 Go 后端仍按用户拆分机场节点池、检测结果与任务,相同节点会重复保存和检测,用户也无法使用他人贡献的机场节点。本次改为私有机场配置向全站共享节点池供给节点,统一检测后供所有用户生成各自的私有订阅地址。

## What Changes

- **BREAKING**:机场节点从用户私有资源变为所有登录用户可查看、可选用的共享资源;节点连接凭证随节点共享,机场原始 URL 不共享。
- 机场原始 URL 及其管理操作仅提交者与超管可见、可用;个人订阅地址、token、配置和拉取明细仅生成者与超管可管理。客户端继续凭随机 path + token 拉取。
- 按完整有效连接配置去重,建立独立于用户、机场名称的稳定节点身份,并保存节点与多个机场来源的关联。
- 新增机场拉取或手动机场导入后,节点进入统一检测队列;并发同配置检测合并,最新检测结果、检测历史与自动标签共享。
- 普通用户可检测所选节点;全池检测、共享任务取消、全站禁用、清空及技术参数调整仅超管可操作。收藏、屏蔽、名称槽位、别名和订阅筛选仍仅影响本人。
- 删除或停用机场即撤回该来源;最后一个有效来源消失才下架节点,保留检测历史;临时拉取失败保留来源并继续检测。
- **BREAKING**:移除自建节点全部入口、API、存储使用、订阅注入及 FailBack/过滤豁免;旧自建节点不转入共享池。
- **BREAKING**:移除每用户 Xray 实例、进程管理接口和端口配额;保留机场/订阅地址数量配额,检测继续使用内嵌 mihomo。
- 迁移存量机场节点与个人引用,保留订阅地址 path/token 和个人配置;不能可靠映射的引用保留失效标记,不能静默变为全池下发。

## Capabilities

### New Capabilities

- `shared-node-pool`:共享节点身份、多来源关系、机场 URL 私密性、来源存续、全站管理及存量迁移。
- `shared-detection`:全站检测调度、跨用户任务合并、共享结果与标签、权限及恢复语义。
- `private-subscriptions`:从共享池生成私有订阅,保留个人配置、隔离后台管理和拉取记录,迁移个人节点引用。
- `retire-self-hosted-nodes`:移除自建节点功能、过滤豁免和存量自建数据的在线使用。
- `retire-per-user-xray`:移除用户专属 Xray 运行时与端口配额,保留内嵌检测能力。

### Modified Capabilities

无。当前 OpenSpec 主规格清单为空;上述能力首次形成正式规格,其中包含对现有行为的替换和移除。

## Impact

- 数据与迁移:`internal/store/` 的节点快照、机场来源、检测/体检/标签、个人注解、精选、名称槽位、条件 JSON、用户级联删除及迁移执行顺序。
- 后端:`internal/aggregator/`、`internal/poolops/`、`internal/jobs/`、`internal/detection/`、`internal/healthcheck/`、`internal/airporttest/`、`internal/nodemon/`、`internal/subfilter/`、`internal/filter/`、`internal/server/` 及 `cmd/server/` 装配。
- 前端:机场、节点、订阅地址、任务中心、设置和用户管理页面;节点引用改用稳定身份,清除自建/Xray 入口。
- 接口:机场和订阅地址管理继续校验属主;共享节点/检测读取面扩展;全站变更改为超管权限;自建节点与用户 Xray 接口移除。
- 兼容与运维:存量 SQLite 需要版本化迁移;旧节点键不再作为跨用户唯一身份;升级停旧写入者,不支持新旧二进制同时写同一数据库。
- 文档:功能落地时更新 `CONTEXT.md` 和受影响设计/用户文档,新增 ADR 记录共享边界与身份替换;旧 ADR 保持不可变。长期模型见 `docs/design-shared-node-pool.md`,决策见 `docs/adr/0052-shared-node-pool-and-retirement.md`。
- 沿用单二进制、SQLite、Site Path、现有 TLS 校验与内嵌 mihomo,不引入外部数据库、消息队列或独立检测服务。
