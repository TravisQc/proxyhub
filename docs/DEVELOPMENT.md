# 开发指南

本文是 ProxyHub 开发者上手指南,帮助你 5 分钟跑起开发环境。

> **权威规则在 [AGENTS.md](../AGENTS.md)**:目录布局、构建入口、测试门槛、安全红线等工程宪法以 AGENTS.md 为准。本文只做入口,与 AGENTS.md 冲突时以 AGENTS.md 为准。

## 前置要求

- Go 1.22+
- Node.js 20+
- npm

## 克隆项目

```bash
git clone https://github.com/taliove/proxyhub.git
cd proxyhub
make deps   # 安装 Go/前端依赖,并激活本地 git hooks(.githooks/)
```

## 开发循环

### Docker 本机开发环境(优先)

本机有 Docker 时的推荐方式:一条命令起好带账号的完整环境,与源码直跑互不影响(独立数据卷、独立端口 18081)。

```bash
make dev-docker        # 构建镜像 + 首次初始化 + 起服务(幂等)
make dev-docker-logs   # 看日志
make dev-docker-down   # 停止
```

首次启动自动初始化开发账号,脚本输出访问信息(也可随时重跑 `make dev-docker` 查看):

| 项 | 值 |
|---|---|
| 管理后台 | http://localhost:18081/dev-admin-x7k9m2p4q8w3/ |
| 账号 | `devadmin` |
| 密码 | `proxyhub-dev` |

> ⚠️ 这组账号口令是**公开写死的本机开发约定**(同 postgres/postgres 之于本地开发),只用于本机 Docker 开发环境,任何真实部署都不得使用。生产初始化走安装器或 Setup 向导。

开发环境经 `mfa_optional: true`(compose 挂载的派生配置)放开强制 MFA,登录直进业务面,不用绑认证器;生产默认 `false`,行为不变。

默认只绑回环(开发账号口令公开,绑全网卡等于把管理面送给同局域网的人);确需局域网访问(手机/他机检查)时:

```bash
DEV_BIND=0.0.0.0 make dev-docker
```

构成(全部入库,可复现):`docker-compose.dev.yml`(端口/数据卷)、`scripts/dev/dev-up.sh`(幂等编排:构建 → 无库则 `proxyhub init` 建号 → 起服务 → 打印访问信息)、`config.dev.example.yaml`(源码直跑开发配置模板)。

### 源码直跑开发

```bash
make dev-frontend   # 前端 vite dev server,http://localhost:3000,API 代理到 :8080
make dev-backend    # 后端
```

源码直跑想用独立配置时:`cp config.dev.example.yaml config.dev.yaml` 按需修改(gitignored),建号:

```bash
echo "proxyhub-dev" | ./dist/proxyhub init -config config.dev.yaml \
  -username devadmin -password-stdin \
  -domain http://localhost:8080 -site-path /dev-admin-x7k9m2p4q8w3
```

## 构建与测试

一切构建/测试动作统一经 Makefile(禁止裸 `go build`,避免二进制掉落根目录):

```bash
make geoip-update  # 首次构建/测试前准备嵌入数据
make build         # 完整构建(前端 + 后端,产物在 dist/)
make build-all     # 多平台构建
make package-linux # Linux 双架构单文件、兼容归档和 SHA256SUMS (dist/linux/)
make test-release  # 离线校验发布清单和签名兼容性
make smoke-linux   # 本机 Linux 上启动已打包程序,实测新装、备份与重启
make test          # Go 测试
make test-shell    # 安装/运维脚本测试套件
make check         # 签入前聚合检查(vet + test + test-shell + lint-frontend)
make restart       # 重启本地服务(start/stop/status 同族)
make clean         # 清理产物
```

**注意**:前端经 `go:embed` 编入二进制。改了前端必须跑 `make build`(而非只 build-backend),再 `make restart` 重启才生效。服务的启动/停止/重启/状态统一走 `make start|stop|restart|status`(幂等,pid 文件驱动)。

`make start` 固定使用仓库运行目录,避免数据落到 `dist/` 随清理丢失。Linux CI 还会在临时 runner 实测 `systemd --user` 生命周期。CI 上传的测试包不等于正式发布。fork 首次正式发布前,维护者须在可信环境生成自己的 minisign 密钥对,按 `scripts/install/lib.sh` 的轮换说明替换内嵌公钥并配置对应的 `MINISIGN_PRIVATE_KEY` 仓库密钥。不得复用上游私钥或绕过验签。未配置时 CI 可测试构建,但 tag 发布会在签名步骤失败。

## 共享节点开发边界

节点身份、有效来源、服务器检测事实和私人消费视图的权威模型见 [共享节点池设计](design-shared-node-pool.md),决策见 [ADR 0052](adr/0052-shared-node-pool-and-retirement.md)。定位问题时按下列边界选择入口:

| 改动 | 入口与约束 |
|---|---|
| 连接参数/hosts/去重 | `internal/subscription/`;完整有效配置判重,保留未知参数,对外只使用不透明节点 ID |
| 来源入池/退出 | `internal/store/shared_nodes.go`;按机场 ID + revision 提交快照,事务后失效共享缓存 |
| 检测编排 | `internal/detection/coordinator.go` 与 `internal/jobs/`;只按节点/类型/配置版本合并在途执行,父任务等待不占实际探针预算 |
| 私人注解/生成 | `internal/server/` 的视图副本;按 EffectiveUserID 取个人规则,禁止修改共享节点指针 |
| 升级/专属进程退役 | `internal/store/` 的 037/038 迁移与 `internal/legacyxray/`;保留可靠映射、失败回滚及未确认清理证据 |

不能恢复旧 `SaveNodePool`、按来源名写节点分片、自建 FailBack、每用户 Xray 生命周期或端口配额。旧 `nodes` 与旧检测历史仅服务升级和原作用域历史读取,新运行路径使用显式共享表。数据库 `user_id=0` 也不能充当共享作用域;任务使用 `scope=shared`,实际请求者单独归因。

新增回归至少验证实际变更涉及的边界:同地址不同凭证不合并、相同有效配置跨来源共享、来源退出不丢事实、迟到检测不恢复来源、私人偏好不串用户、失败迁移可重试。完整构建与检查仍走上文 make 入口;升级前一致备份及旧二进制回滚操作见 [部署指南](DEPLOY.md#共享节点池升级与回滚)。

## 项目结构速览

```
cmd/server/      唯一入口(main 保持薄)
internal/        私有实现(按领域分包)
web/             前端 SPA 源码(vite 构建产物嵌入二进制)
scripts/         install / release 运维脚本及测试套件
docs/            长期文档
dist/            编译产物(gitignored)
var/             本地运行态(gitignored):data/ 数据库、log/ 日志
```

完整目录范式与"写文件先想归属"铁律见 AGENTS.md §2。

## 深入阅读

- **[AGENTS.md](../AGENTS.md)** — 工程宪法(必读)
- **[CONTEXT.md](../CONTEXT.md)** — 领域术语表(机场/订阅地址/节点/聚合/刷新)
- **[共享节点池设计](design-shared-node-pool.md)** - 身份、来源、检测与私人消费边界
- **[架构决策记录](adr/)** — 为什么这么设计
- **[生产部署指南](DEPLOY.md)** — 运维视角的部署流程
