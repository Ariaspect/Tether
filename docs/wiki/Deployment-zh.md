# 部署与运维

> 🌐 [English](Deployment.md) · **简体中文**

本页说明如何部署、配置、接入节点、备份、管理和升级 Tether 的 hub 与节点守护进程，面向自己托管和日常运维 Tether 的用户。

## 启动参数

hub 程序 `tether-hub` 默认只监听本机回环地址 `127.0.0.1:47900`，外网访问交由前方的 HTTPS 反向代理或隧道负责。所有启动参数定义在 `server/cmd/tether-hub/main.go`：

| 参数 | 默认值 | 作用 |
|---|---|---|
| `--listen` | `127.0.0.1:47900` | Web UI 与 API 的监听地址（同时支持 HTTP/1.1 与 h2c） |
| `--origin` | 无（可重复） | 浏览器访问 hub 的对外源地址（如 `https://code.example.com`）；本机 `http://localhost:<port>` 始终自动允许，不需要手动填 |
| `--data` | `~/.tether/hub` | hub 状态目录（同时被各管理子命令接受） |
| `--node-bin` | `<tether-hub 所在目录>/tether-node` | 本机节点使用的节点程序路径 |
| `--node-root` | 空（默认 `~/.tether/node`） | 本机节点的状态目录 |
| `--no-local-node` | `false` | 不注册也不拉起本机节点，用于只当入口的纯入口部署 |
| `--node-dist` | `<tether-hub 所在目录>/dist` | 跨平台节点程序目录，按 `tether-node_<os>_<arch>`（Windows 带 `.exe`）存放，用于 SSH、WSL、Windows 原生与反向节点更新 |
| `--remote-dir` | `.tether` | SSH 和 WSL 节点存放程序与状态的目录（相对远端家目录，也支持绝对路径） |
| `--ssh-config` | 空（默认 `~/.ssh/config`） | 指定解析主机列表与 SSH 连接所用的配置文件 |

配置多个 `--origin` 时，所有源地址都允许浏览器使用 passkey 登录和打开 WebSocket；其中**第一个** `--origin` 会写入入口在名册里的对外地址，供节点和客户端发现，见 [多入口与容灾](Multi-Entry-zh.md)。

## 数据目录布局

hub 与节点的状态彼此独立，分别默认保存在 `~/.tether/hub` 和 `~/.tether/node`，目录权限均为 `0700`。

### hub 目录（`~/.tether/hub`）

需要持久化备份的只有 `identity.pem` 和 `hub.db`，其余都是运行期文件（见 `server/hub/hub.go`）：

| 路径 | 权限 | 用途 |
|---|---|---|
| `identity.pem` | `0600` | hub 的 P-256 身份私钥（PKCS#8 PEM），也是单入口或首个入口的名册根密钥 |
| `hub.db` | SQLite | 存储名册声明、名册根、设备最近在线时间、节点传输配置、已注销票据和自定义模型价格 |
| `admin.sock` | Unix socket | 供本机 `tether-hub approve\|deny\|pairings\|devices\|revoke` 连接的管理通道 |
| `hub.lock` / `hub.pid` | `0600` | 单实例排他锁与当前进程号，防止同一数据目录启动两个 hub |
| `ssh/` | `0700` | OpenSSH `ControlMaster` 复用 socket 目录（`ControlPath=<data>/ssh/<主机名哈希>`，Windows 上不启用） |

### 节点目录（`~/.tether/node`）

节点守护进程的状态、智能体会话与本地 socket 都在 `--root` 下（见 `server/node/daemon.go`）：

| 路径 | 权限 | 用途 |
|---|---|---|
| `state.db` | SQLite | 工作区、会话、时间线、任务、用量记录、watch、终端元数据与名册副本 |
| `node_key.pem` | `0600` | 节点自身的 P-256 身份私钥（本机、SSH、反向节点都会生成） |
| `entries.json` | `0600` | 反向节点保存的名册根公钥与引导入口；旧版 `hub.json` 启动时自动迁移并删除 |
| `node.log` | `0600` | 后台守护进程的标准输出与错误日志 |
| `run/node.sock` | `0600` | 属主通道 Unix socket，供 `attach`、`stop` 与 `tether-node admin` 使用 |
| `run/node.lock` | `0600` | 守护进程排他锁，同时记录当前 PID |
| `run/tmux.sock` | Unix socket | 主机有 `tmux` 时用于终端持久化的专用 tmux socket |
| `orch/s.sock` | `0600` | 智能体编排专用通道，只开放 `/internal/orch/*` |
| `orch/tether-node` | `0700` | 守护进程启动时复制的自身副本，供沙箱内的智能体调用（Windows 带 `.exe`） |
| `bin/<build>/` | `0755` | 反向节点接收入口推送更新时的不可变构建目录 |
| `attachments/` | — | 会话消息附件存储 |
| `review/blobs/` | — | 审阅基线的内容寻址文件对象 |
| `browser/profile/` | — | 托管无头浏览器的持久化配置目录 |
| `probe/` | — | 探测智能体 CLI 能力的工作目录 |
| `scripts.json` | — | 节点级共享项目脚本清单 |
| `discussion-modes.json` | — | 可选的用户级自定义讨论模式清单 |

macOS 的 socket 路径最长 103 字节（Linux、Windows 是 107）。`--root` 太深放不下时，比如桌面端本机模式的数据目录 `~/Library/Application Support/io.github.kheesu.tether.desktop/standalone-node`，`run/node.sock`、`run/tmux.sock` 改放到 `~/.tether/run/<目录哈希>/`，`orch/s.sock` 另放一个这样的目录；hub 的 `ssh/` 同理。其余文件位置不变。

SSH 与 WSL 节点在远端机器的 `<remote-dir>`（默认 `~/.tether`）下分为两块：`bin/<build>/tether-node` 放不可变版本程序，`node/` 即上述节点状态目录。

## 一键安装

在 Linux、macOS 或 Windows 上部署 Tether，最简单的方式是直接运行 GitHub Release 里的统一安装脚本。

### Linux 与 macOS（`setup.sh`）

```bash
curl -fsSL https://github.com/kheesu/Tether/releases/latest/download/setup.sh | sh
```

在交互式终端运行时，`setup.sh` 会询问这台机器承担的角色，并只下载该角色必需的最小产物：
- **Hub + 本机节点**（`--role hub`）、**纯入口**（`--role entry`）或**备用入口**（`--role join`）：下载 `tether_<版本>_<os>_<arch>.tar.gz`，按 `SHA256SUMS` 校验后原子替换到 `~/.tether/app/`，在 `~/.local/bin/` 建立软链，然后进入 `tether-hub setup`。
- **反向节点**（`--role node`）：只下载单独的 `tether-node_<os>_<arch>` 到 `~/.tether/app/tether-node`，校验 `SHA256SUMS`，在 `~/.local/bin/tether-node` 建立软链，然后进入 `tether-node setup`。

无人值守 / 脚本参数示例：

```bash
# 反向节点：预填 Hub 地址并跳过交互提问
curl -fsSL https://github.com/kheesu/Tether/releases/latest/download/setup.sh \
  | sh -s -- --role node --hub https://code.example.com --yes

# 指定版本，并将 -- 之后的参数原样传给配置向导
curl -fsSL https://github.com/kheesu/Tether/releases/latest/download/setup.sh \
  | sh -s -- --role entry --version v0.11.0 --yes -- --origin https://code.example.com
```

### Windows 反向节点（`setup.ps1`）

```powershell
$env:TETHER_HUB="https://code.example.com"; irm https://github.com/kheesu/Tether/releases/latest/download/setup.ps1 | iex
```

`setup.ps1` 下载 `tether-node_windows_<arch>.exe`，按 `SHA256SUMS` 校验后安装到 `%LOCALAPPDATA%\Tether\bin\`、加入当前用户 `PATH`，再启动 `tether-node setup`（全程无需管理员权限）。

## 获取程序

每个版本的 GitHub Release 同时提供 Hub 归档包（`tether_<版本>_linux_amd64.tar.gz`、`linux_arm64`、`darwin_arm64`、`darwin_amd64`）、6 个平台的独立节点程序（`tether-node_<os>_<arch>[.exe]`）、`setup.sh`、`setup.ps1` 以及覆盖全部产物的 `SHA256SUMS`。Hub 归档包含 `tether-hub`、本机节点 `tether-node` 和 `dist/`（`tether-node_<os>_<arch>`，Hub 用它们给 SSH、WSL、Windows 和反向节点安装或升级节点程序）。三者要放在同一个目录：`tether-hub` 默认在自己旁边找 `tether-node` 和 `dist/`（对应 `--node-bin`、`--node-dist` 的默认值）。也可以从源码 `make build` 得到同样的 `bin/` 布局。

## 常驻服务与日志

`tether-hub` 和 `tether-node` 都内置了 `service` 和 `logs` 子命令，用于管理当前用户态的常驻服务，无需 root 或管理员权限：

```bash
# Hub：启动参数放在 -- 之后写入服务单元
tether-hub service install -- --origin https://code.example.com
tether-hub service status
tether-hub logs [-n 50] [-f]
tether-hub service uninstall

# 反向节点：固定注册为 `tether-node serve`（可选 --root DIR）
tether-node service install [--root ~/.tether/node]
tether-node service status
tether-node logs [-n 50] [-f]
tether-node service uninstall
```

重复执行 `service install` 会替换原有配置并重启服务。

| 平台 | 服务后端 | 单元 / 任务路径 | 日志来源（`logs`） |
|---|---|---|---|
| **Linux** | `systemd --user` | `~/.config/systemd/user/<name>.service` | `journalctl --user -u <name>.service` |
| **macOS** | `launchd`（`gui/<uid>`） | `~/Library/LaunchAgents/io.github.kheesu.<name>.plist` | `~/Library/Logs/Tether/<name>.log` |
| **Windows** | 计划任务（登录时启动、最低权限；不受电池和运行时长限制，崩溃后自动重启） | `\Tether\<name>` | `~/.tether/node/node.log`（Hub 为 `hub.log`） |

Linux 上建议开启用户 linger（`sudo loginctl enable-linger "$USER"`）以确保退出 SSH 后服务继续运行；未开启时 `service status` 会给出提示。如果宿主环境没有 `systemd --user`，`service install` 会报错并打印可直接运行的前台命令。

## 手动常驻服务模板

如果需要自行维护或定制服务文件，仓库 `deploy/` 仍提供 macOS（`launchd`）和 Linux（`systemd` 用户级单元）的常驻服务模板，按需复制并替换其中的域名与用户名即可。

### macOS（`launchd`）

模板为 `deploy/launchd/io.github.kheesu.tether-hub.plist`。把 `tether-hub`（以及需要的 `tether-node` 和 `dist/`）放到 `/usr/local/bin/`，然后复制到用户 LaunchAgents 目录：

```bash
mkdir -p ~/Library/LaunchAgents ~/Library/Logs
cp deploy/launchd/io.github.kheesu.tether-hub.plist ~/Library/LaunchAgents/
```

编辑 `~/Library/LaunchAgents/io.github.kheesu.tether-hub.plist`：
- 将 `--origin` 后的 `https://YOUR_DOMAIN_HERE` 改为对外 HTTPS 地址（可重复添加多组 `--origin`）。
- 将 `StandardOutPath` 和 `StandardErrorPath` 中的 `/Users/YOUR_USER/Library/Logs/tether-hub.log` 改为真实路径（`launchd` 不会展开 `~`）。
- 若只作入口不跑本机节点，在 `ProgramArguments` 中追加 `<string>--no-local-node</string>`。

模板默认配置了 `RunAtLoad` 与 `KeepAlive`。加载、查看日志与重载：

```bash
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/io.github.kheesu.tether-hub.plist
tail -f ~/Library/Logs/tether-hub.log

# 修改 plist 后重载
launchctl bootout gui/$(id -u)/io.github.kheesu.tether-hub
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/io.github.kheesu.tether-hub.plist
```

### Linux（`systemd` 用户级单元）

模板为 `deploy/systemd/tether-hub.service`，默认从 `%h/.local/bin/tether-hub` 启动，`Restart=on-failure`、`RestartSec=5`。把 `tether-hub`（以及需要的 `tether-node` 和 `dist/`）安装到 `~/.local/bin/` 后：

```bash
mkdir -p ~/.config/systemd/user
cp deploy/systemd/tether-hub.service ~/.config/systemd/user/
```

编辑 `~/.config/systemd/user/tether-hub.service`，替换 `https://YOUR_DOMAIN_HERE`；纯入口机器在 `ExecStart` 末尾追加 `--no-local-node`。随后启用服务并开启用户 linger（确保退出登录或重启后仍常驻）：

```bash
systemctl --user daemon-reload
systemctl --user enable --now tether-hub.service
sudo loginctl enable-linger "$USER"
journalctl --user -u tether-hub.service -f
```

## 提供 HTTPS 与纯入口部署

浏览器使用 passkey 要求处于安全上下文（HTTPS 或 `localhost`），因此远程访问 hub 必须前置 HTTPS 反代或隧道，并在启动参数中用 `--origin` 声明对应的对外地址。

- **Tailscale Serve（推荐，仅限 tailnet 内访问）**：运行 `tailscale serve --bg http://127.0.0.1:47900`，将分配到的 `https://<host>.<tailnet>.ts.net` 填入 `--origin`。
- **Cloudflare Tunnel（公网可达，无需公网 IP）**：在 `~/.cloudflared/config.yml` 或 Zero Trust 控制台将自定义域名指向 `http://127.0.0.1:47900`，启动 `cloudflared tunnel run`，把 `https://<你的域名>` 填入 `--origin`。
- **Caddy（有公网 IP 和域名）**：在 `/etc/caddy/Caddyfile` 中配置反代并关闭响应缓冲，确保事件流实时送达（WebSocket 由 Caddy 默认支持）：

```caddyfile
code.example.com {
	reverse_proxy 127.0.0.1:47900 {
		flush_interval -1
	}
}
```

**纯入口部署（`--no-local-node`）**：如果在低配 VPS 上只跑 hub 作为入口、不在这台机器上运行智能体，启动时加上 `--no-local-node`，此时既不需要安装本机 `tether-node`，也不会注册本机节点。如果希望该入口能够自动给反向节点推送更新，仍可在 `tether-hub` 同目录放一份 `dist/`。

## 添加节点

![Hub 主动连出与 NAT 后反向节点对比](../assets/node-modes-zh.svg)

Tether 支持五种节点接入方式：前四种由 hub 主动发起连接（在 Web 设置的「机器」页或通过 `NodeService.AddNode` 添加），第五种由节点主动出站连接 hub。

### 本机节点

不加 `--no-local-node` 时，hub 启动后会自动把自身所在机器注册为本机节点（ID 取主机名第一段的小写 slug，如 `Mac-mini.local` → `mac-mini`，持久化在 `hub.db` 的 `local_node_id` 中），通过 `LocalDialer`（`server/hub/nodes/dial.go`）执行 `<node-bin> attach` 拉起并连接本机守护进程。本机节点不能移除。

### SSH 节点（Linux / macOS）

hub 通过系统 OpenSSH 客户端连接远端主机，直接沿用 `~/.ssh/config`、`ProxyJump`、`ssh-agent` 和密钥，并开启 `ControlMaster=auto`（`ControlPersist=10m`，Windows 上的 hub 除外，见 `server/hub/sshx/sshx.go`）。添加时可在界面从 `ListSshHosts` 解析出的主机列表选择，或直接填 `[user@]host`。

`RemoteDialer`（`server/hub/nodes/remote.go`）在首次连接时自动完成全流程，无需在远端预装任何运行时，也不依赖 SFTP：
1. 执行 `uname -sm` 探测系统与架构（30 秒超时），从 `--node-dist` 选出 `tether-node_<os>_<arch>` 并计算 sha256 前 12 位作为构建号。
2. 用 `test -x` 检查 `<remote-dir>/bin/<build>/tether-node` 是否已安装；缺失时经 `dd of=….partial bs=65536` 流式上传（5 分钟超时）、`chmod 700`、校验 `sha256sum`（macOS 用 `shasum -a 256`）并原子 `mv` 到位。
3. 执行 `<remote-dir>/bin/<build>/tether-node attach --root <remote-dir>/node`，在其 stdio 上建立 h2c 连接。

### WSL 分发节点

WSL 分发作为独立节点接入，共用 `RemoteDialer` 的同一套安装与 `attach` 流程，仅在命令前加上 `wsl.exe -d <distro> --exec`：
- **hub 运行在 Windows 上**：添加节点时留空 SSH 目标、只填 WSL 分发名，hub 本地执行 `wsl.exe -d <distro> --exec …`（注入 `WSL_UTF8=1`）。
- **远端 Windows 机器上的 WSL**：同时填写 SSH 目标和 WSL 分发名，hub 执行 `ssh <host> wsl.exe -d <distro> --exec …`。

由于 Windows OpenSSH 会先经默认 shell 解析命令行，每一步只执行单个程序加纯字符参数（允许字符集 `A-Za-z0-9._/=-`），不跑 shell 脚本，并通过 `printenv HOME` 获取分发内的绝对家目录路径。分发名本身需符合 `^[A-Za-z0-9._-]{1,64}$`。

### Windows 原生节点

当添加了一台未填 WSL 分发的 SSH 节点、且远端执行 `uname -sm` 失败时（非 `ssh` 退出码 255 断连场景），hub 会自动调用 PowerShell 探测脚本（`server/hub/nodes/winprobe.go`）检查目标是否为 Windows，获取 CPU 架构、OpenSSH 的 `DefaultShell` 和已安装的 WSL 分发列表。确认为 Windows 后由 `server/hub/nodes/windows.go` 接管：
- **前提要求**：远端 OpenSSH 默认 shell 必须是 `cmd.exe`、Windows PowerShell 或 PowerShell 7（Git Bash 等会改写命令行，hub 会明确报错提示修改 `HKLM\SOFTWARE\OpenSSH\DefaultShell`），且 `sshd` 启用了 SFTP 子系统。
- **安装与启动**：通过 PowerShell `Test-Path` 检查构建是否已存在；缺失时用 `sftp -b -` 逐级 `-mkdir` 并上传 `.partial` 后 `rename` 为 `tether-node.exe`。随后执行 `.\.tether\bin\<build>\tether-node.exe attach --root .\.tether\node`（或绝对路径 `C:\…`），节点启动守护进程时会自动脱离 OpenSSH 会话的作业对象以常驻后台。
- **注意事项**：Win32-OpenSSH 公钥登录下 Windows 凭据管理器 / DPAPI 不可用（影响依赖 Git Credential Manager 的 `git push` 或 `gh`，不影响文件凭据类智能体）；Windows 无 `tmux`，终端不跨守护进程重启保留；`--root` 下 socket 路径须短于 108 字节。

### 反向节点（`tether-node join` + `serve`）

适用于位于 NAT 后、没有公网 IP 或不想开放 `sshd` 的机器，由节点主动向 hub 发起出站连接（见 `server/node/join.go`、`server/cmd/tether-node/main.go`）。

1. **首次注册**：在目标机器上运行

```bash
tether-node join https://code.example.com [--title 机器名] [--root ~/.tether/node]
```

默认仅允许 `https://`（本机 loopback `localhost` / `127.0.0.1` / `::1` 例外）；局域网明文 HTTP 须显式传入 `--allow-insecure-http`。命令会生成 `<root>/node_key.pem`，校验并钉住 hub 身份公钥，打印 6 位验证码。
2. **批准接入**：在已登录的 Web / 安卓端审批卡片中手动输入该 6 位码，或在 hub 本机运行 `tether-hub approve <6 位码>`。批准后节点将名册根与引导入口写入 `<root>/entries.json`（`0600`）。如果本机已钉住另一个 hub，重新 `join` 新 hub 前须先手动删除 `entries.json`。
3. **启动并常驻**：运行 `tether-node service install`（如指定过自定义目录加 `--root`），或按需使用 `deploy/systemd/tether-node.service` 模板手动配置：

```bash
tether-node service install
# Linux 上允许退出 SSH 后服务继续运行
sudo loginctl enable-linger "$USER"
```

`tether-node serve` 启动时会检查 `<root>/bin/<build>/` 下是否有入口推送过的更新构建（双方都是发布版本时取版本号更高的，否则取最近安装且不是自身的构建）并自动切过去，服务重启不会回退到最初安装的旧程序。旧版服务单元中的 `--connect` 参数已废弃（保留为空操作以兼容旧配置）；`serve` 会自动按 `entries.json` 与名册连接所有带地址的入口。

## 备份与恢复

hub 的全部持久化状态都在 `<data>/identity.pem` 和 `<data>/hub.db` 中，`tether-hub backup` 和 `tether-hub restore` 使用 `age` 的 scrypt 口令加密打包，支持 hub 运行中在线备份（`server/hub/backup.go`、`server/cmd/tether-hub/backup.go`）。

```bash
# 在线备份（SQLite VACUUM INTO 一致性快照 + age 口令加密）
tether-hub backup [--data ~/.tether/hub] --out ~/tether-hub.age

# 非交互环境（如定时任务）可通过环境变量传入口令
TETHER_BACKUP_PASSPHRASE='你的强口令' tether-hub backup --out ~/tether-hub.age
```

恢复前必须**先停止正在运行的 hub**（程序会检查 `admin.sock`，若 hub 仍在运行则拒绝恢复）：

```bash
# 目标目录为空时直接恢复；非空目录需加 --force（旧目录会被移到 <DIR>.bak-YYYYMMDD-HHMMSS）
tether-hub restore [--data ~/.tether/hub] --in ~/tether-hub.age [--force]
```

恢复流程会先校验文件头（`tether-backup-v1`）并用口令完整解密，口令错误或文件损坏时不会触碰现有数据目录。备份**不包含** `~/.ssh` 私钥、各节点上的会话状态（`~/.tether/node/state.db`）以及客户端本地配置。多入口部署时尤其要异地备份**根入口**，原因见 [多入口与容灾](Multi-Entry-zh.md)。

## 管理命令

hub 运行期间，本机属主可通过 `tether-hub` 的管理子命令经 `<data>/admin.sock` 管理设备配对、节点注册和已登录设备（`server/cmd/tether-hub/admin.go`）。所有子命令均支持 `--data DIR` 指定非默认数据目录：

| 命令 | 作用 |
|---|---|
| `tether-hub pairings` | 列出所有待批准的设备配对请求与节点/入口注册请求（含 6 位码、来源 IP、验证状态与剩余时间） |
| `tether-hub approve <CODE>` | 按 6 位码（或请求 ID）批准设备配对、反向节点注册或新入口加入 |
| `tether-hub deny <CODE>` | 拒绝对应的配对或注册请求 |
| `tether-hub devices` | 列出名册中所有已授权设备及其类型、配对时间和在本入口的最近在线时间 |
| `tether-hub revoke <DEVICE>` | 吊销设备（可写 `<ID>` 或 `devices/<ID>`），将其从名册移除并立即断开所有活跃连接 |

另外还有两个多入口离线/初始化子命令 `tether-hub entry join` 与 `tether-hub roster reset`，详见 [多入口与容灾](Multi-Entry-zh.md)。若所有入口都不可用，可在节点本机用 `tether-node admin` 应急查看会话和批准工具调用，详见 [节点内部](Node-Internals-zh.md)。

## 升级

在 hub 机器上执行：

```bash
tether-hub upgrade --check              # 查看是否有新版本
tether-hub upgrade                      # 安装最新发布版本并重启服务
tether-hub upgrade --version 0.1.0      # 安装指定版本（可回退）
```

它从 GitHub 发布页下载本平台的 Hub 归档，按 `SHA256SUMS` 校验，替换当前运行的 `tether-hub` 所在目录（`setup.sh` 安装时为 `~/.tether/app`），旧程序保留在 `<目录>.prev`，然后重启 `tether-hub` 后台服务并等待 Hub 恢复响应。数据目录不受影响，已配对的设备、通行密钥和名册都会保留，无需重新登录。`--no-restart` 只安装不重启；`--force` 重装同一版本或替换开发构建。重启会中断 hub 本机节点上正在运行的轮次，请在空闲时执行。如需回退，停止服务后把 `<目录>.prev` 移回原处。

也可以手动升级：替换 hub 机器上的 `tether-hub`、本机 `tether-node` 以及同目录 `dist/` 中的跨平台节点程序，再重启 hub 即可；无需逐台登录远端机器手动替换节点。hub 重连后会自动对比节点上报的版本号与构建哈希：双方都是发布版本（`MAJOR.MINOR.PATCH`）时**只升不降**，任一方是开发构建则按哈希替换（反向节点的开发构建仅由名册根入口推送）。节点空闲时会立刻完成升级（本机/SSH 节点由新构建接管重启，反向节点由入口推送后原地切换）；若有正在运行的轮次则先标记为待更新，等最后一轮结束后自动替换，旧构建目录由节点启动时自行清理。构建号、进程替换与回收细节见 [节点内部](Node-Internals-zh.md)。


## 相关页面

- [网络拓扑与数据路径](Network-Topology-zh.md) — 各类客户端与节点的连接路径、WebSocket 桥接与默认端口
- [多入口与容灾](Multi-Entry-zh.md) — 多入口部署、名册同步、自动故障切换与根入口恢复
- [安全模型](Security-zh.md) — 身份认证、配对机制、票据换发、代理隔离与威胁模型
- [节点内部](Node-Internals-zh.md) — 构建哈希、节点原地升级与 `tether-node admin` 应急管理
