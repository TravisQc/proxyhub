<p align="center">
  <img src="web/public/proxyhub-icon.png" alt="ProxyHub Logo" width="128" />
</p>

<h1 align="center">ProxyHub</h1>

<p align="center">
  把多个机场订阅聚合成一个统一订阅地址 —— 自动筛选最优节点，一个链接全设备通用。
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-MIT-blue.svg" alt="License: MIT" /></a>
  <a href="https://github.com/TravisQc/proxyhub/releases"><img src="https://img.shields.io/github/v/release/TravisQc/proxyhub?include_prereleases" alt="GitHub Release" /></a>
  <a href="https://go.dev/"><img src="https://img.shields.io/badge/Go-1.22+-00ADD8?logo=go" alt="Go Version" /></a>
  <a href="https://vuejs.org/"><img src="https://img.shields.io/badge/Vue-3.5-4FC08D?logo=vue.js" alt="Vue Version" /></a>
</p>

---

ProxyHub 是一个自托管的代理订阅聚合系统。它定时从多个上游机场拉取节点，经过健康检查、去重和地区筛选后聚合成节点池，再向你的每台设备暴露一个统一的订阅地址 —— 客户端只认这一个链接，节点优劣由 ProxyHub 替你操心。

```
机场订阅 A ┐
机场订阅 B ┼─> ProxyHub(定时拉取 -> 健康检查 -> 去重筛选)─> 一个订阅地址 ─> Clash / V2Ray 客户端
手动机场   ┘
```

<p align="center">
  <img src="docs/images/dashboard.png" alt="ProxyHub 仪表盘" width="880" /><br/>
  <sub><b>仪表盘</b> — 节点池、订阅地址、拉取统计，一页看全</sub>
</p>

## 核心特性

- 🔄 **订阅聚合** — 统一管理多个机场订阅，输出一个聚合订阅地址
- 🩺 **智能筛选** — 定时健康检查（延迟测速 + 真实请求）、自动去重、按地区精选、延迟排序
- 📡 **多格式输出** — 自动识别客户端，Clash 系返回 YAML，其余默认通用(base64)订阅
- 🔬 **深度体检** — 综合评分、多地域测速、稳定性指标、流媒体/AI 解锁检测，报告可分享
- 🖥️ **Web 管理界面** — 初始化向导、仪表盘、机场/节点/订阅管理，全程图形化操作
- 👥 **共享节点、私人管理** — 全站共用节点与服务器检测结果，机场 URL、订阅地址、屏蔽、收藏和命名按用户隔离，超管分配机场与订阅数量配额
- 🔔 **告警通知** — 机场失效、节点不足时通过飞书 Webhook 及时通知
- 📦 **单二进制部署** — 内嵌前端、SQLite 与 mihomo 内核，零外部依赖

<p align="center">
  <img src="docs/images/node-exam-report.png" alt="节点深度体检报告" height="560" />
  <img src="docs/images/node-exam-share.png" alt="体检分享卡片" height="560" />
</p>
<p align="center">
  <sub><b>深度体检报告</b>(左):评分 · 测速 · 稳定性 · 解锁，一次看清 &nbsp;·&nbsp; <b>体检分享卡片</b>(右):一键生成，随手转发</sub>
</p>

## 快速开始

### 1. 选择 Linux 单文件

运行 `uname -m`，在[本仓库的 Releases](https://github.com/TravisQc/proxyhub/releases) 选择对应文件：`x86_64` 用 `proxyhub-linux-amd64`，`aarch64` 用 `proxyhub-linux-arm64`。没有正式发布时，可从 [CI](https://github.com/TravisQc/proxyhub/actions/workflows/ci.yml) 下载对应提交的测试包。校验与升级见 [Linux 单文件部署](docs/DEPLOY.md#linux-单文件部署)。

```bash
# 首次部署示例：从下载目录复制校验过的程序，ARM64 请替换文件名
install -d -m 700 "$HOME/proxyhub"
install -m 755 proxyhub-linux-amd64 "$HOME/proxyhub/proxyhub"
cd "$HOME/proxyhub"
```

### 2. 启动服务

```bash
./proxyhub
```

无需提前创建配置文件。首次运行在程序旁生成 `var/config.yaml` 和 `var/data/data.db`，默认只听 `127.0.0.1:8080`。也可执行 `./proxyhub --data-dir "$HOME/.local/share/proxyhub" --port 8888`。日常使用建议把程序放在固定的可写目录，不要放在临时目录或构建输出目录。

### 3. 打开浏览器完成初始化

在浏览器打开管理地址（默认 `http://127.0.0.1:8080`；已配置反向代理或监听地址时可直接打开对应网页，不再要求本机直连；若仅监听回环地址也可先执行 `ssh -N -L 18080:127.0.0.1:8080 user@server` 再访问 `http://127.0.0.1:18080`），按向导完成：

1. 设置管理员账户
2. 配置安全策略(IP2Ban)
3. 登录系统

### 4. 添加机场并创建订阅

1. 进入"机场管理" → 添加机场订阅 URL
2. 进入"订阅地址" → 创建订阅地址
3. 复制订阅 URL 到你的代理客户端

完成！🎉

## 生产部署

个人自用可用 `./proxyhub service install` 和 `./proxyhub service start` 托管到当前用户的 systemd。先停止前台实例，不要同时运行两个进程。`./proxyhub backup` 可在运行中生成本地数据库快照。

以下为上游的系统级一键安装方案，会安装上游版本，不等于本仓库的 Linux 单文件版本。安装器自动配置 systemd 服务、Caddy HTTPS 反向代理和运维工具：

```bash
bash <(curl -fsSL https://raw.githubusercontent.com/taliove/proxyhub/main/install.sh)
```

国内用户：GitHub 并非一律不可达，**先试上面的默认命令**；有本地代理就加 `https_proxy` 前缀（安装器内部下载同样走代理）。GitHub 完全不可达时这条命令照样能跑——安装器自动回退到内置直通前缀，制品经 minisign 验签：

```bash
bash <(curl -fsSL https://cdn.jsdelivr.net/gh/taliove/proxyhub@main/install.sh)
```

详见 [国内部署](docs/DEPLOY.md#国内部署网络受限环境)（含隐私告知与自建镜像的 `--download-base` 用法）。

安装后使用 `proxyhubctl` 运维：`status` / `logs` / `backup` / `update` / `rotate-path`。

详细安装、备份、更新、卸载流程见 **[生产部署指南](docs/DEPLOY.md)**。

### Docker(开发/测试环境)

镜像发布在 GitHub Container Registry(GHCR),`:latest` 跟踪最新稳定版：

```bash
docker run -d \
  -p 127.0.0.1:8080:8080 \
  -v ./data:/data \
  --name proxyhub \
  ghcr.io/taliove/proxyhub:latest
```

> 建议将端口绑回环（`127.0.0.1:8080:8080`）或尽快在网页完成首次初始化：
> 新装实例默认允许直接在网页创建首个管理员账号，若需额外保护远程初始化，
> 可设置 `PROXYHUB_SETUP_TOKEN` 并在初始化请求头携带 `X-Setup-Token`。
> Docker 部署仅适合本地开发。生产环境请使用一键安装器（自动配置 HTTPS）。

## 常见问题

- **支持哪些代理协议？** VMess、VLess、Trojan、Shadowsocks(内嵌 mihomo 内核)。
- **订阅拉取失败 "no available nodes"？** 等待首次健康检查完成（启动后约 15 分钟）。
- **忘记管理员密码？** 可通过备份恢复或手动重置数据库。
- **如何导入机场导出的节点？** 在机场管理中创建手动机场并粘贴导入，节点进入共享池并按统一规则筛选。

更多问题见 **[FAQ](docs/FAQ.md)**。

## 安全

ProxyHub 采用纵深防御：仅监听环回地址、Caddy 强制 HTTPS、管理后台随机路径、登录失败自动封禁、备份加密。

威胁模型与防护措施详见 **[安全模型](docs/SECURITY.md)**。

## 文档

**使用者**

- [生产部署指南](docs/DEPLOY.md) — 安装、备份、更新、卸载
- [常见问题](docs/FAQ.md) — 使用与运维问答
- [安全模型](docs/SECURITY.md) — 威胁模型与防护措施

**开发者**

- [开发指南](docs/DEVELOPMENT.md) — 环境搭建与开发循环

## 贡献

欢迎提交 Issue 和 Pull Request!

## 许可证

MIT License — 详见 [LICENSE](LICENSE)

本产品内置并使用了 [DB-IP](https://db-ip.com) 的 IP 地理位置数据（DB-IP Lite，依据 CC BY 4.0 许可）。
This product uses DB-IP data, CC BY 4.0, https://db-ip.com

---

<p align="center">
  <a href="https://github.com/taliove/proxyhub">github.com/taliove/proxyhub</a>
</p>
