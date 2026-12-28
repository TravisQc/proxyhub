#!/usr/bin/env bash
# 只操作隔离目录中的二进制及数据。用户级服务生命周期只在一次性 CI runner 验证。
set -Eeuo pipefail
[[ $(uname -s) == Linux ]] || { echo 'Linux required' >&2; exit 1; }
case $(uname -m) in
  x86_64) arch=amd64 ;;
  arm64|aarch64) arch=arm64 ;;
  *) echo 'unsupported architecture' >&2; exit 1 ;;
esac
mkdir -p .test/tmp
root=$(mktemp -d "$PWD/.test/tmp/portable.XXXXXX")
bin="$root/app space/proxyhub"
state="${bin%/*}/var"
pid=''
installed=0
stop() {
  if [[ -n $pid ]]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" || true
    pid=''
  fi
}
cleanup() {
  stop
  if ((installed)); then "$bin" service uninstall || true; fi
  rm -rf -- "$root"
}
trap cleanup EXIT
install -D -m 0755 "dist/linux/proxyhub-linux-$arch" "$bin"
mkdir "$root/caller"
cd "$root/caller"
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
url="http://127.0.0.1:$port"
check_status() {
  curl -fsS --noproxy '*' --retry 12 --retry-delay 1 --retry-connrefused --max-time 5 "$url/api/status" |
    python3 -c 'import json,sys; assert json.load(sys.stdin)["initialized"] == (sys.argv[1]=="true")' "$1"
}
check_page() {
  # 不只检查首页 HTTP 200。用真实浏览器执行内嵌 SPA,确认路由选中了正确的表单。
  [[ ${GITHUB_ACTIONS:-} == true ]] || return 0
  timeout 30 google-chrome --headless --disable-background-networking --no-first-run \
    --user-data-dir="$root/browser" --virtual-time-budget=5000 --dump-dom "$url$1" \
    >"$root/page.html" 2>"$root/browser.log" || { tail -n 10 "$root/browser.log" >&2; return 1; }
  grep -Fq "autocomplete=\"$2\"" "$root/page.html" || { echo "unexpected form at $1" >&2; return 1; }
  echo "Browser $1: $2 form passed"
}
start() {
  "$bin" --port "$port" >"$root/log" 2>&1 &
  pid=$!
  check_status "$1" || { cat "$root/log" >&2; exit 1; }
}
"$bin" version
if "$bin" --config missing.yaml || "$bin" --port 0; then exit 1; fi
[[ ! -e $state ]]
start false
[[ $(stat -c %a "$state/config.yaml") == 600 && -s $state/data/data.db && ! -e var ]]
other_port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
if timeout 10 "$bin" --port "$other_port" >"$root/duplicate.log" 2>&1; then exit 1; fi
grep -q '数据库已被其他 ProxyHub 实例使用' "$root/duplicate.log"
check_status false
curl -fsS --noproxy '*' "$url/" >"$root/index.html"
grep -q '/assets/' "$root/index.html"
check_page / new-password
check_page /login new-password
printf '{"username":"smokeuser","password":"%s"}' "$(openssl rand -hex 24)" |
  curl -fsS --noproxy '*' -H 'Content-Type: application/json' --data-binary @- "$url/api/setup" >/dev/null
check_status true
check_page / current-password
check_page /setup current-password
snapshot=$("$bin" backup)
[[ -s $snapshot && $(stat -c %a "$snapshot") == 600 ]]
stop
printf '\n# keep user changes\n' >>"$state/config.yaml"
cp "$state/config.yaml" "$root/saved.yaml"
start true
cmp "$state/config.yaml" "$root/saved.yaml"
for _ in {1..20}; do
  compgen -G "$state/backup/proxyhub-auto-*.db" >/dev/null && break
  sleep .25
done
compgen -G "$state/backup/proxyhub-auto-*.db" >/dev/null
stop
echo 'Portable first run, HTTP setup, online backup and restart passed'

custom="$root/my %u \$HOME data"
"$bin" service install --dry-run --data-dir "$custom" --port "$port" >"$root/proxyhub.service"
[[ ! -e $custom ]]
systemd-analyze verify "$root/proxyhub.service"
if [[ ${GITHUB_ACTIONS:-} == true && ${SMOKE_SYSTEMD:-} == 1 ]]; then
  # GitHub 托管 runner 可能没有交互式登录会话。只启动当前 runner 的用户管理器。
  export XDG_RUNTIME_DIR="/run/user/$(id -u)"
  export DBUS_SESSION_BUS_ADDRESS="unix:path=$XDG_RUNTIME_DIR/bus"
  sudo systemctl start "user@$(id -u).service"
  if systemctl --user cat proxyhub.service &>/dev/null; then echo 'unit already exists' >&2; exit 1; fi
  "$bin" service install --data-dir "$custom" --port "$port"
  installed=1
  "$bin" service start
  check_status false
  "$bin" service status
  "$bin" service restart
  check_status false
  "$bin" service stop
  "$bin" service uninstall
  installed=0
  [[ -s $custom/data/data.db && -s $custom/config.yaml ]]
  echo 'systemd --user install/start/status/restart/stop/uninstall passed'
fi
