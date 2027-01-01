# ProxyHub 生产部署指南

ProxyHub 内嵌 mihomo 代理内核，无需单独下载或配置。单二进制文件包含完整的前后端和代理内核。

节点连接与服务器检测结果在本站所有账号间共享；机场原始订阅 URL、个人订阅地址和消费偏好仍然私有。升级前请阅读[共享节点池升级与回滚](#共享节点池升级与回滚)，确认账号准入和备份。

## Linux 单文件部署

推荐个人用户使用普通 Linux 账户。运行核心功能只需一个二进制文件以及系统的 CA 证书，无需 Docker、Node.js、Go、外置数据库或 root 权限。下文的系统级安装器、Caddy 和 `proxyhubctl` 是另一种部署方式。不要让两个服务同时使用同一数据库。

### 下载和启动

用 `uname -m` 查看架构：`x86_64` 下载 `proxyhub-linux-amd64`，`aarch64` 下载 `proxyhub-linux-arm64`。从[本仓库的正式发布](https://github.com/TravisQc/proxyhub/releases)下载时，同目录放置 `SHA256SUMS` 和 `SHA256SUMS.minisig`，按该版本的发布说明，用可信源码中的验签脚本校验。也可以用 `gh attestation verify proxyhub-linux-amd64 --repo TravisQc/proxyhub` 核对构建来源。

尚未发布时，可在[通过的 CI 运行](https://github.com/TravisQc/proxyhub/actions/workflows/ci.yml)底部下载 `proxyhub-linux-ci-*`，解压后在下载目录执行 `sha256sum -c SHA256SUMS`，确认两个文件都显示 `OK`。测试包保留 7 天，**未做正式发布签名**，校验和只能检查文件完整性，请核对仓库、分支和提交。

```bash
# 首次运行，以下以 x86_64 为例
install -d -m 700 "$HOME/proxyhub"
install -m 755 ./proxyhub-linux-amd64 "$HOME/proxyhub/proxyhub"
cd "$HOME/proxyhub"
./proxyhub
```

默认监听本机 `127.0.0.1:8080`。如果通过反向代理或已配置的监听地址访问，可直接在浏览器打开网页按向导创建管理员账户并绑定 MFA（不再要求本机直连）；若只监听回环地址，也可在个人电脑上执行 `ssh -N -L 18080:127.0.0.1:8080 user@server`，再访问 `http://127.0.0.1:18080`。请尽快完成首次初始化，或在暴露到不可信网络前配置 `server.setup_token` / `proxyhub init`。其他设备要从公网拉取订阅，可以只为 `/sub/*` 配置 HTTPS 反向代理。

### 配置和数据位置

默认在可执行文件旁的 `var/` 保存 `config.yaml`、`data/data.db` 和 `backup/`。新生成的配置仅当前用户可读写，已有文件不会被重写。程序目录只读时请显式指定 `--data-dir`。使用本地、私有、支持硬链接的文件系统。启动时核对输出的配置与数据库绝对路径。

```bash
./proxyhub --help
./proxyhub --data-dir "$HOME/.local/share/proxyhub" --port 8888
./proxyhub --config /path/to/existing/config.yaml
```

- `--port` 只覆盖本次监听端口，不改配置。固定端口可以编辑配置或在安装用户服务时指定。
- `--data-dir` 指定整个运行目录，不是数据库文件。首次启动或 `init` 可在里面创建配置。`--config` 只读已有配置，路径不存在时退出。两个参数不能混用。
- 不指定时会检查当前目录和程序目录的旧 `config.yaml`，以及程序目录的 `var/config.yaml`。多个不同路径同时存在时会要求显式选择。旧配置的相对数据库路径保持原有工作目录语义，程序旁自动发现的旧配置以程序目录为基准；新配置设置 `storage.relative_to_config: true`，随配置所在目录移动。
- 旧版带 `--config` 的安装器和容器继续使用原路径。升级前记录工作目录和配置路径，**不要将现有数据库文件的父目录直接当成新的运行目录**。`init`、`reset-mfa`、`state-fingerprint`、`backup` 都接受相同的路径选项。

### 用户级 systemd

停止前台进程后，以部署用户执行。安装只启用服务，不会立即启动。自定义 `--data-dir`、`--config` 或 `--port` 时应在 `service install` 后重复传入，安装会固定路径和参数。

```bash
./proxyhub service install --dry-run
./proxyhub service install
./proxyhub service start
./proxyhub service status
journalctl --user -u proxyhub.service -f
```

需要登录用户的 systemd 会话。若注销后仍需运行或开机无人登录时启动，请让管理员执行 `sudo loginctl enable-linger "$USER"`。不使用 systemd 的系统可以直接前台运行或交由现有进程管理工具托管。`service restart` 重启，`service stop` 停止，`service uninstall` 停止并删除受管用户单元，**不删除数据**。

### 备份、升级和恢复

新部署默认启用本地自动快照。程序启动及每小时检查一次，数据库初始化后每个 UTC 日最多成功创建一份，默认保留最近 7 份。旧配置不自动启用。可在配置中设置：

```yaml
backup:
  enabled: true
  dir: backup
  keep: 7
```

`dir` 相对于配置文件，请为每个实例使用独立私有目录。`keep` 为 1 至 365。手动执行 `./proxyhub backup` 或 `./proxyhub backup --data-dir /path/to/var --output-dir /path/to/private-backups` 会输出快照路径，不参与自动轮换。备份使用 SQLite 一致性快照并做完整性快速检查，**含有节点和账户凭证，未加密**。请单独备份配置文件，离机存放前加密；不要将数据库或快照放到静态文件网站。

升级时先停止服务并确认进程退出，再保存同一时点完整备份，然后用校验过的新二进制替换原程序，保持原文件名、路径和 `var/` 不变，最后启动并检查日志。恢复时停止服务，先将旧数据库和同名的 `-wal`、`-shm` 文件一起移到安全位置，再将选中的快照按原数据库路径复制回去，确保属主正确且权限为 `0600`。恢复不会自动还原配置文件。跨共享节点池迁移还需按下节保留配置、旧程序与受管目录。

## 共享节点池升级与回滚

这次升级会将机场节点迁入全站共享目录，并退役自建 FailBack 和每用户专属 Xray。机场贡献的连接参数及使用所需凭证将供本站其他账号使用；机场原始 URL、个人订阅 path/token、收藏、屏蔽、地区覆盖、精选别名、槽位和模板仍按用户隔离。仅在接受这一共享范围后升级。

### 停机并保存一致备份

先停止旧服务，确认旧进程完全退出，且没有其他实例访问同一数据库，再备份。SQLite 启用 WAL 时不要在运行中只复制 `data.db`；升级前的数据库、同一时点伴随文件、配置和旧受管目录必须属于同一套状态。内置数据库快照不包含全部配置和旧受管 Xray 文件，不能单独承担这次完整回滚。

以下是 Linux 源码目录、默认 `var/` 布局的操作顺序。备份属于含凭证的运行数据，保存在 `var/backup/`，不签入仓库。旧程序需要先备份，再构建新程序：

```bash
set -e
proxyhub_pid=$(cat var/log/proxyhub.pid 2>/dev/null || true)
make stop
if [ -n "$proxyhub_pid" ]; then
  while kill -0 "$proxyhub_pid" 2>/dev/null; do sleep 1; done
fi

umask 077
upgrade_backup="var/backup/pre-shared-node-pool-$(date +%Y%m%d-%H%M%S)"
mkdir -p "$upgrade_backup"
tar --exclude=var/backup --exclude=var/log \
  -czf "$upgrade_backup/complete.tar.gz" var dist/proxyhub VERSION
if [ -f config.yaml ]; then
  cp -p config.yaml "$upgrade_backup/config.yaml"
fi
tar -tzf "$upgrade_backup/complete.tar.gz"

make build
make start
make status
tail -n 100 var/log/proxyhub.log
```

使用自定义配置或数据路径时，把实际配置、数据库完整状态及旧受管 Xray 目录一并备份，并记录原工作目录和启动参数；示例中的默认路径不能代替它们。确认停止过程没有卡住，再继续备份，不要通过强杀未知进程跳过核验。

单文件用户服务先执行 `./proxyhub service stop` 并确认退出；系统级安装使用其部署管理工具停止对应实例，再执行同样的一致备份原则。系统级路径和管理方式保持原部署约定，不把现有生产目录改成源码目录。离机保存前加密备份，并保留旧二进制及可恢复的版本信息。

### 首次启动后核对

- 原个人订阅地址的 path/token 不变；两名用户使用同一节点时，个人别名、屏蔽、地区和模板分别生效。
- 相同完整连接合并为一个共享身份；同地址不同凭证仍是不同节点。无法证明旧键对应关系的精选、条件或槽位保留失效说明，请在本人界面重新选择，不会自动放开全部节点。
- 无法证明完整连接配置的旧检测仅保留私人历史，新共享节点先显示未检测并重新排队。节点先入池、检测稍后完成属于正常状态。
- 停用或删除一个机场只撤回它的来源；仍有其他有效来源的节点继续在架。全站禁用和清空仅由超管操作，清空保留手动机场贡献。
- 自建 FailBack、专属 Xray 和端口配额入口消失。旧自建凭证不会自动公开；如确需重新提供，请审阅共享范围后显式导入手动机场。VLESS、VMess、Trojan 等客户端协议和 `format=v2ray` 兼容输出仍可使用。

日志出现 `legacy Xray retirement pending` 时，表示仍有无法安全确认的旧受管进程或文件。系统会保留退役证据，下次启动重试，不会仅凭 PID 或进程名终止，也不会递归删除目录。不要因页面入口消失就认定旧监听已释放；核对该用户的旧端口、可执行文件、完整命令行及配置所属目录。无法确认时保留现场和证据，按主机运维流程处理，不删除不明 Xray 或客户端文件。

退役证据在数据库的 `legacy_xray_retirements` 中。需要排查时可由主机管理员只查询用户 ID、端口、PID 和状态，并与实际进程核对；不要导出节点配置或凭证。确认全部遗留资源后，再验证相关旧端口不再监听。

### 回滚到旧二进制

这次迁移删除旧自建/专属实例表并收缩端口配额列。**禁止让旧二进制直接打开升级后的数据库**；只替换二进制不是有效回滚。

1. 停止新服务并确认完全退出，把本次失败后的数据库、伴随文件、配置和受管目录保留到独立的 `var/` 故障归档中。
2. 从升级前同一套完整备份恢复数据库及其一致 WAL/SHM 状态、配置、旧受管 Xray 目录与旧二进制，恢复原工作目录、属主和私有权限。不要将新库的 WAL/SHM 留在旧库旁，也不要把两套目录直接混合。
3. 使用原版本的部署方式启动。源码目录仍走 `make start`，确认原订阅地址、私人配置和旧版功能恢复。
4. 再次升级前重新停机备份，并重做核验。迁移支持失败重试与重复启动，但不会替代这套备份回滚。

新版留存状态指纹采用 v3，集合包含共享节点身份与全站禁用状态，旧格式不能直接按摘要相等判断成功。指纹是辅助核验，不能代替一致备份与实际订阅检查。模型与迁移关系见[共享节点池设计](design-shared-node-pool.md)。

---

以下是系统级安装器的要求和步骤，不是单文件模式的前置条件。

## 前置条件

### 系统要求
- **操作系统**： Ubuntu 22.04/24.04 或 Debian 12/13
- **架构**： amd64 或 arm64
- **用户**： root 权限
- **systemd**: 必需（用于服务管理）
- **网络**： 出站 HTTPS 连接（用于下载和健康检查）
- **Docker**： 仅 Docker Caddy 模式需要——Docker ≥ 20.10，且安装器以 root 直接执行 docker 命令（详见「Docker 容器中的 Caddy」）

### 资源占用参考

容量规划参考值（单实例、常规节点规模）：

- **内存**： 50-128MB（闲置 / 健康检查期间）
- **CPU**: 1-5%（闲置），10-20%（健康检查期间）
- **磁盘**： 二进制约 20MB（含前端 + mihomo 内核），数据库随节点与统计数据增长
- **并发健康检查**： 默认 30 个节点（可配置）
- **检查间隔**： 默认 15 分钟（可配置）

### 域名与 DNS
- 一个指向服务器的域名（如 `proxy.example.com`）
- DNS A/AAAA 记录已生效（安装前验证）
- TCP 80/443 端口可用或已被 Caddy 占用

### Caddy 反向代理
ProxyHub 的管理面只监听本机地址（默认 `127.0.0.1:8080` 环回；Docker 桥接拓扑例外，见「Docker 容器中的 Caddy」），**必须**通过反向代理暴露 HTTPS 访问。

安装器识别三种 Caddy 形态：宿主机原生 systemd Caddy（native，本节）、Docker 容器中的 Caddy（docker，见下节）、运维自带反代（`--no-caddy`，none）。

安装 Caddy v2（如果未安装）：
```bash
# Ubuntu/Debian
apt install -y debian-keyring debian-archive-keyring apt-transport-https
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' | tee /etc/apt/sources.list.d/caddy-stable.list
apt update
apt install caddy
```

验证 Caddy 运行状态：
```bash
systemctl status caddy
```

**订阅端点根命名空间（2026-08 起，issue #74）**：安装器生成的站点块除代理 `/<SitePath>` 前缀外，还会放行根 `/sub/*`（订阅链接不再携带 Site Path）。**存量部署升级后**需同步 Caddy 配置：重跑安装器（幂等，会重新生成站点块），或在站点块内手工补一段：

```caddy
@sub path /sub /sub/*
handle @sub {
	reverse_proxy 127.0.0.1:8080 {
		header_up X-Forwarded-For {remote_host}
		header_up X-Real-IP {remote_host}
	}
}
```

未同步前旧链接（`/<SitePath>/sub/...` 形式）照常可用，仅新形式的根 `/sub/` 链接 404。

### Docker 容器中的 Caddy(--caddy-docker)

适用场景：目标机的 Caddy v2 已经跑在 Docker 容器里（`docker run` 或 compose 部署），宿主机上没有原生 caddy 二进制。安装器识别并集成这个容器：写配置片段、容器内校验与重载、失败自动回滚，ProxyHub 本体仍是 systemd 裸机安装——本模式不是全容器化编排。

#### 前提

- **Docker ≥ 20.10**：桥接网络的容器依赖 `host.docker.internal:host-gateway` 映射能力（20.10 引入）；
- **root 直接执行 docker 命令**：安装器本身以 root 运行，对 Docker 的调用由 root 直接发起，需能访问 Docker socket；
- **镜像为 caddy**：镜像名取最后一段（去掉 registry/命名空间前缀）、再去掉 tag/digest 后恰为 `caddy`(`caddy`、`caddy:2`、`registry.example.com/caddy:2`、`team/caddy` 均可；`caddy-fork`、`team/caddy-proxy` 之类不算)。

#### 容器要求清单

安装器逐项校验，任一不满足即拒绝安装（fail closed）并打印修复指引：

1. 容器存在且处于运行中；
2. `/etc/caddy` 的配置有持久落点，两种形态均可：**目录挂载**（bind mount 或 named volume,fragment 写入 `conf.d/` 并追加 import 行）或**只挂载 Caddyfile 单文件**（受管站点块以 `# >>> proxyhub managed` 标记段内联进该文件，容器重建不丢）。无挂载会被拒绝——写在容器层上的配置重建即丢；
3. 桥接网络的容器：已发布 TCP 80 与 443（host 网络容器豁免，它直接绑定宿主机端口）；
4. 桥接网络的容器：具备 `host.docker.internal:host-gateway` 映射（`docker run` 加 `--add-host host.docker.internal:host-gateway`,compose 用 `extra_hosts`）。

#### 模式优先级与自动探测

安装器按以下顺序判定 Caddy 模式（`--caddy-docker` 与 `--no-caddy` 互斥，同给即报错退出）：

1. 给了 `--caddy-docker <容器名>`：强制 docker 模式，校验该容器；
2. 宿主机存在 caddy 二进制：走 native（现状不变）；
3. 恰好一个运行中的 caddy 镜像容器：自动选用，并在安装日志中明示；
4. 零个或多个候选：报错退出（多个时列出候选名，要求显式指名）。

#### 用法示例

docker run 形态（桥接网络）：

```bash
docker run -d --name caddy \
  -p 80:80 -p 443:443 \
  -v /srv/caddy:/etc/caddy \
  --add-host host.docker.internal:host-gateway \
  caddy:2

bash install.sh --non-interactive --domain proxy.example.com \
  --caddy-docker caddy
```

compose 形态（等价片段）：

```yaml
services:
  caddy:
    image: caddy:2
    ports:
      - "80:80"
      - "443:443"
    volumes:
      - /srv/caddy:/etc/caddy
    extra_hosts:
      - "host.docker.internal:host-gateway"
```

host 网络容器（`network_mode: host`）无需任何额外参数：80/443 发布检查豁免，回环拓扑原样保留，行为与 native 一致。

#### 桥接模式的安全降级（务必知情）

> **警告**：桥接网络的 caddy 容器够不到宿主机的回环地址，安装器因此把 ProxyHub 管理面绑定到该 docker 网桥的网关 IP，并把 `trusted_proxies` 收窄到该网桥子网。这意味着管理面的信任边界从「仅本机 loopback」扩到「整个该 docker 网桥」：**同一网桥上的任意容器都可以直连管理面（无 TLS），且可以伪造 X-Forwarded-For 绕过 IP 层防御**（IP2Ban、验证码、黑名单的判定都可能被欺骗）。此外，桥接上容器到管理面的回连流量是**明文 HTTP**，同网桥容器可被动嗅探到 Site Path——Site Path 保密这一层对网桥内的嗅探者不成立，但反代层的 XFF 替换仍然有效。安装摘要会再次打印这条警告。
>
> 不信任网桥内其他容器的部署，请改用以下任一方案：
> - host 网络的 caddy 容器（信任边界不扩）；
> - 原生 systemd Caddy(native 模式)；
> - 把 caddy 隔离在独立的 docker 网桥上，网桥内只放你信任的容器。

#### 安装后的运维对齐

安装档案（`/root/.proxyhub-install-info`）新增 `CADDY_MODE` 与 `CADDY_CONTAINER` 两个字段，`proxyhubctl` 的 update / backup / restore / rotate-path / uninstall 读取档案后自动走 docker 通道（容器内 fmt/validate/reload,fragment 写到容器挂载的宿主机路径），无需额外参数。容器失联（被删、被改名）时这些命令 fail closed 并明示；容器换了名字时，编辑档案里的 `CADDY_CONTAINER` 为新容器名即可。Caddy admin API 被禁用（`admin off`）时，重载自动 fallback 为 `docker restart <容器>`，并警告对其他站点的短暂中断。

### 自带反向代理(--no-caddy)

如果服务器已有 nginx / Caddy / 其他反代占用 80/443，或你希望自己管理 TLS，用 `--no-caddy` 跳过安装器的 Caddy 配置：

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/taliove/proxyhub/main/install.sh) \
  --non-interactive --domain proxy.example.com --no-caddy
```

该模式下安装器：不检查 80/443、不碰 Caddy、跳过公网 HTTPS 健康检查（回环健康仍验证），并在 `/etc/proxyhub/` 下生成两份可直接套用的反代样例：

- `reverse-proxy.caddy` — 与托管模式完全相同的 Caddy site block
- `reverse-proxy.nginx.conf` — nginx server 块模板

> **安全要点**：两份样例都强制**替换**（而非追加）`X-Forwarded-For`。ProxyHub 信任来自环回反代的 XFF 做 IP2Ban/验证码/黑名单判定，如果客户端自带的 XFF 能穿过反代，这些防护全部可绕过。套用配置时不要删掉这几行。

注意：`--no-caddy` 安装的实例，`proxyhubctl rotate-path` 不可用（它无法改写你自己的反代配置）；换 Site Path 需手工同步你的反代配置与样例文件。

## 国内部署（网络受限环境）

GitHub 在国内并非一律不可达——多数情况是特定域名被污染或线路不稳。**先试默认命令，大概率直接能跑**：

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/taliove/proxyhub/main/install.sh)
```

按实际姿势选择路径：

1. **GitHub 直通**（含本机已有透明代理）：默认命令即可，与国外无异，本页余下内容都不用看；
2. **有本地代理客户端**（Clash 等）：给命令加代理环境变量即可——curl 原生识别 `https_proxy`，安装器内部的全部下载（伴侣库、latest 解析、制品）都走代理，无需任何额外参数：
   ```bash
   https_proxy=http://127.0.0.1:7890 bash <(curl -fsSL https://raw.githubusercontent.com/taliove/proxyhub/main/install.sh)
   ```
3. **入口脚本被污染、其余可通**：只换入口为 jsDelivr，其余不变（伴侣库拉取已内置 jsDelivr 优先）：
   ```bash
   bash <(curl -fsSL https://cdn.jsdelivr.net/gh/taliove/proxyhub@main/install.sh)
   ```
   注意 jsDelivr 的 `@main` 缓存最长约 12 小时：刚发布的版本（尤其公钥轮换后的首个版本）可能拿到旧脚本，此时改用 raw.githubusercontent 入口或等缓存过期；
4. **GitHub 完全不可达**：直接跑下面这条——入口走 jsDelivr，安装器自检发现 GitHub 不通后**自动回退到内置直通前缀**（gh-proxy.com），latest 解析随之回退 jsDelivr 数据 API，全程无需任何额外参数，与国外入口同形：
   ```bash
   bash <(curl -fsSL https://cdn.jsdelivr.net/gh/taliove/proxyhub@main/install.sh)
   ```
   自动回退全程日志明示当前下载基，制品照常经 minisign 验签（见下文「签名信任锚」）。
   > **隐私告知**：自动回退的下载流量经过第三方前缀运营方（其可见你的 IP 与下载行为）。介意者请显式 `--download-base` 指向你自建的反代（见下节），或回到姿势 ①②。前缀列表会过期，失效时安装器报错并指引显式 `--download-base`。

只有想自定义镜像时才需要继续看下节；姿势 4 的其余内容（显式 `--download-base` 契约）是给自建反代/指定镜像的人准备的。

### 制品走镜像：--download-base

`--download-base URL`（或环境变量 `PROXYHUB_DOWNLOAD_BASE`，旗标优先）覆盖制品下载基，制品 URL 按 `<base>/<version>/<asset>` 解析，URL 必须是 https://。默认值永远是 GitHub 官方 releases，不内置任何第三方镜像。镜像模式下 latest 自动解析不可用（它依赖 GitHub 重定向），**必须显式 `--version`**，否则安装器直接拒绝并提示；下载基不可达时报错并给出指引，无静默回退。

配方（镜像 + 显式版本）：

```bash
curl -fsSL https://cdn.jsdelivr.net/gh/taliove/proxyhub@main/install.sh -o install.sh
bash install.sh --non-interactive \
  --domain proxy.example.com \
  --version 0.3.0 \
  --download-base https://<镜像>/taliove/proxyhub/releases/download
```

`--version` 取一个已发布的版本号（去 releases 页或 CHANGELOG 挑；镜像转发的是同一批 release 资产）。

**镜像从哪来**：前缀转发型 ghproxy 类公共服务是当前常见形态——下载基写成「镜像域名前缀 + 原始 GitHub 路径」的拼接，形如 `https://ghproxy.example.com/https://github.com/taliove/proxyhub/releases/download`；自建 nginx 反代 `https://github.com/taliove/proxyhub/releases/download/` 是更稳定的选项。**任何第三方镜像都会过期，本仓库不担保任何具体镜像的可用性，以你实际可达为准**。自查方法：直接探测该镜像能否取到完整制品——

```bash
curl -fsSI https://<镜像>/<version>/SHA256SUMS.minisig
```

签名文件（.minisig）与 tarball 都能拿到才算完整转发；只转发热门大文件、丢掉小签名文件的镜像，安装器会 fail closed（见下节）。

### 为什么镜像下载也安全（签名信任锚）

release 资产除 tarball 与 SHA256SUMS 外还包含 `SHA256SUMS.minisig`——发布方用私钥对 SHA256SUMS 的数字签名。安装器与 `proxyhubctl update` 内嵌对应公钥，下载后先用 openssl 验签，再按验过的 SHA256SUMS 核校 tarball；签名缺失、格式非法或验签失败一律 fail closed，拒绝安装。信任链是「内嵌公钥 → 签名 → 校验和 → 制品」，与下载通道无关：恶意镜像可以同时替换 tarball 和 SHA256SUMS，但伪造不出能通过内嵌公钥验签的签名。验签只需要 openssl（≥ 1.1.1，Ubuntu 22.04+/Debian 12+ 自带），不引入新依赖。决策细节见 [ADR 0036](adr/0036-artifact-signing-and-mirror-channel.md)。

### 更新沿用下载基

安装时生效的下载基写入安装档案（`/root/.proxyhub-install-info` 的 `DOWNLOAD_BASE=` 字段），`proxyhubctl update` 自动沿用，升级不必重记镜像参数；显式 `--download-base` 优先于档案值，是换镜像时的确定性覆盖手段。latest 解析与安装器同一条链：GitHub 不通时自动回退 jsDelivr 数据 API，所以裸 `proxyhubctl update` 在国内镜像模式下也能直接跑通。

> **注意**：镜像模式下自动更新（`proxyhubctl auto-update enable`）依赖 jsDelivr 数据 API 解析 latest；它也不可达时自动更新会失败，请定期手动 `proxyhubctl update --version <版本>`。

### Caddy 镜像：Docker 加速器

caddy 容器镜像拉自 Docker Hub，国内同样受限。给 Docker 配 registry mirror 后重拉：

```json
// /etc/docker/daemon.json
{
  "registry-mirrors": ["https://<你的加速器地址>"]
}
```

```bash
systemctl restart docker
docker pull caddy:2
```

加速器地址由你的云厂商控制台或所用镜像服务提供（阿里云、腾讯云等为每个账号分配专属地址），同样以实际可达为准。宿主原生 Caddy（Cloudsmith 仓库）国内一般可达；不可达时改用 Docker Caddy 模式（见「Docker 容器中的 Caddy」）。

### GeoIP 库

订阅拉取地域白名单依赖的 GeoIP 库，更新源 `download.db-ip.com` 国内基本可达，通常无需处理；确有障碍时 `scripts/geoip/update.sh` 支持 `GEOIP_BASE_URL` 覆盖下载基。

## 一键安装

### 交互式安装（推荐）

适合首次部署，安装器会引导您完成所有配置：

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/taliove/proxyhub/main/install.sh)
```

安装器将：
1. 验证系统环境（OS、架构、systemd、网络）
2. 提示输入域名和可选的 ACME 邮箱
3. 自动生成安全的 Site Path（管理后台路径）
4. 生成高强度管理员密码（20 字符）
5. 下载并验证 ProxyHub 二进制文件（SHA256 校验）
6. 创建 `proxyhub` 系统用户和目录结构
7. 配置 systemd 服务并启动
8. 配置 Caddy 反向代理并申请 HTTPS 证书
9. 验证本地和公网健康检查端点
10. 输出管理员凭证和访问地址

**重要**： 安装完成后会显示管理员凭证，**请立即保存**：
```
========================================
ProxyHub 安装成功
========================================
管理后台: https://proxy.example.com/Kx9mY2vP3nQ8rW5tZ/
管理员账户: admin-7x4n
管理员密码: Jk9mN2pQ3vW8xZ5t1234
========================================
```

### 非交互式安装（CI/CD）

适合自动化部署，所有参数通过命令行传入：

```bash
bash install.sh \
  --non-interactive \
  --domain proxy.example.com \
  --email admin@example.com \
  --version latest
```

完整选项说明：
```bash
install.sh --help
```

### 安装后文件结构

```
/usr/local/bin/proxyhub          # 二进制文件（内嵌 mihomo 内核）
/usr/local/bin/proxyhubctl       # 运维 CLI
/etc/proxyhub/config.yaml        # 配置文件
/var/lib/proxyhub/               # 数据目录
├── data.db                      # SQLite 数据库
└── .state-fingerprint           # 状态指纹（验证升级未丢失数据）
/etc/systemd/system/proxyhub.service   # systemd 单元
/etc/caddy/conf.d/proxyhub.caddy       # Caddy 配置片段(docker 模式:容器 /etc/caddy 挂载的宿主机路径下)
/root/.proxyhub-install-info     # 安装记录（不含密码）
```

## 首次登录

1. 访问安装输出的管理后台 URL（包含 Site Path）
2. 使用生成的管理员凭证登录
3. 进入"机场管理"添加上游订阅
4. 进入"订阅地址"创建终端订阅
5. 将订阅地址复制到客户端（Clash/V2Ray/Shadowrocket）

## 数据备份

### 手动备份

```bash
proxyhubctl backup
```

生成加密归档到 `/var/lib/proxyhub/backups/proxyhub-backup-YYYYMMDD-HHMMSS.tar.gz.enc`

### 推荐备份策略

ProxyHub 数据库包含：
- 管理员密码（bcrypt 哈希）
- 机场订阅 URL（明文）
- 节点信息
- 共享节点连接配置及保留的旧快照（含密码和 UUID）

**建议**：
- 每日自动备份（cron）
- 系统级安装器归档使用 openssl enc 和基于 Site Path 的密钥加密；内置快照与手动副本默认未加密，需要独立保护
- 异地保存备份（rsync 到备份服务器）
- 保留最近 7 天备份

示例 cron 任务（每日凌晨 2 点）：
```bash
0 2 * * * /usr/local/bin/proxyhubctl backup --protect && find /var/lib/proxyhub/backups -name "*.tar.gz.enc" -mtime +7 -delete
```

### 恢复备份

```bash
proxyhubctl restore /path/to/backup.tar.gz.enc --yes
```

恢复过程会：
1. 停止服务
2. 验证归档完整性
3. 解密并解压
4. 替换数据库
5. 验证状态指纹
6. 重启服务

## 更新升级

### 检查当前版本

```bash
proxyhub --version
```

### 在线更新（推荐）

```bash
proxyhubctl update
```

更新过程：
1. 自动备份当前数据
2. 下载最新版本并验证 SHA256
3. 停止服务（指纹捕获与替换都在停服窗口内完成；新版本的指纹捕获会顺带完成数据库迁移，停服先行可避免迁移与运行中的旧服务并发写库）
4. 替换二进制文件
5. 验证状态指纹（确保数据未丢失）
6. 重启服务
7. 验证健康检查端点

如果更新失败，自动回滚到旧版本：同时还原旧二进制与升级前备份的状态目录（数据库一并回到升级前状态，已执行的迁移随之撤销）。回滚消息会给出备份归档路径，状态还原失败时请按提示从该归档手工恢复。

### 指定版本更新

```bash
proxyhubctl update --version v0.2.0
```

### 自动更新（可选）

启用自动更新（每日检查）：
```bash
proxyhubctl auto-update enable
```

禁用自动更新：
```bash
proxyhubctl auto-update disable
```

## Site Path 轮换

Site Path 是管理后台的随机路径（如 `/Kx9mY2vP3nQ8rW5tZ/`）。轮换 Site Path 可降低扫描器噪音。

```bash
proxyhubctl rotate-path
```

轮换过程：
1. 生成新 Site Path
2. 更新 Caddy 配置
3. 重载 Caddy
4. 更新 `/root/.proxyhub-install-info`
5. 输出新的管理后台 URL

**注意**： 轮换后需使用新 URL 访问管理后台。旧 URL 立即失效。

## 卸载

完全移除 ProxyHub:

```bash
proxyhubctl uninstall
```

卸载过程会提示您是否保留数据备份。选择"是"将备份保存到 `/root/proxyhub-uninstall-backup-YYYYMMDD-HHMMSS.tar.gz.enc`。

## 运维操作

### 查看服务状态

```bash
proxyhubctl status
```

输出包含：
- 服务运行状态
- 进程 PID
- 内存占用
- 管理后台 URL
- 最后备份时间

### 查看日志

```bash
# 实时查看日志
proxyhubctl logs --follow

# 查看最近 100 行
proxyhubctl logs --lines 100
```

### 重启服务

```bash
proxyhubctl restart
```

### 查看安装信息

```bash
proxyhubctl show-info
```

输出包含：
- ProxyHub 版本
- 安装时间
- 域名
- Site Path
- 数据目录
- 管理员账户（不含密码）

## 性能调优

ProxyHub 内嵌 mihomo 内核用于健康检查（延迟测速和真实请求测试）。默认配置已优化，通常无需调整。

### 对于大量节点（200+ 个）

编辑 `/etc/proxyhub/config.yaml`:
```yaml
health_check:
  concurrent: 50        # 提高并发度（默认 30）
  timeout:
    latency: 3s         # 缩短超时（默认 5s）
    request: 5s         # 缩短超时（默认 10s）
```

重启服务：
```bash
proxyhubctl restart
```

### 对于低配服务器（<= 1GB RAM）

```yaml
health_check:
  concurrent: 10        # 降低并发度
  interval: 30m         # 延长检查间隔（默认 15m）
```

### 资源占用基准

- **内存**： 50-128 MB（闲置 / 健康检查期间）
- **CPU**: 1-5%（闲置）， 10-20%（健康检查期间）
- **磁盘**： 数据库增长约 1MB/千次订阅拉取

## 监控与告警

### 健康检查端点

ProxyHub 提供健康检查端点，用于监控系统（Prometheus、Uptime Kuma 等）：

```bash
# 本地检查
curl http://127.0.0.1:8080/<site-path>/health

# 公网检查（通过 Caddy）
curl https://proxy.example.com/<site-path>/health
```

返回 `200 OK` 表示服务正常。

### 飞书告警（可选）

ProxyHub 支持飞书 Webhook 告警：
- 机场失效通知
- 可用节点不足告警
- 系统错误通知

在管理后台"系统设置"中配置飞书 Webhook URL。

### 推荐监控指标

- `/health` 端点可用性（每分钟检查）
- 数据库文件大小（每日检查）
- 进程资源占用（每 5 分钟）
- 备份成功率（每日检查 `/var/lib/proxyhub/.last-backup`）

## 常见问题

详见 [FAQ.md](FAQ.md)。

## 安全加固

详见 [SECURITY.md](./SECURITY.md)。
