# Tether 技术路线

> 状态：按 v0.8.0 修订。M1–M6 已完成，后来加的多智能体编排、用量统计、多入口容灾、自定义讨论模式与桌面端也已落地，见 §12。参考仓库调研见 [references.md](references.md)。多入口与容灾方案见 [decentralization.md](decentralization.md)，规范见 [decentralization-spec.md](decentralization-spec.md)。

## 1. 目标

一台常开的 Mac mini 作为中枢，统一管理分布在 Mac mini 本机和各台 VPS 上的编码智能体（Claude Code、Codex、Antigravity、Gemini CLI、OpenCode……）。不常开机的主力电脑通过浏览器访问 Mac mini 上的面板，安卓手机用 Kotlin 原生客户端远控。浏览器和手机看到的是同一份实时状态：任一端发消息、批准工具调用、回答提问，其他端立刻同步。

需求与落点对照：

| 需求 | 落点 |
|---|---|
| 1. 前端暴露在本地 web 端口，便于端口映射远程访问 | hub 直接在 `127.0.0.1:47900` 提供 Web UI 和 API，不需要像 ccd 那样给 Electron 打补丁。MyGo 桌面端用的也是同一份 Web 前端（§4.6） |
| 2. 会话中可自由启动多种智能体，协议参考 Moshi / paseo | node 上的驱动层：`claude`、`codex`、`acp`（覆盖 agy、opencode、copilot 等），每个驱动还能在终端里打开智能体的原生界面；会话里的智能体可以互相委派任务（§5） |
| 3. 必须有 GUI，设备管理学 t3code | Web UI fork 自 t3code `v0.0.22` 的 `apps/web`，层级为 设备 → 工作区 → 会话（§4.4） |
| 4. UI 风格接近 t3code | 保留 t3code 的布局、组件与交互；按其 `TRADEMARK.md` 换品牌名、logo 与主色（§4.4） |
| 5a. 新增机器时经 SSH 上传 server 并启动 | hub 通过系统 OpenSSH 引导，把 `tether-node` 装进不可变的版本目录并经 `attach` 接入（§6） |
| 5b. 以 API 为基础写 Kotlin 原生安卓端 | 用 Protobuf 定义单一契约，生成 Go、TS、Kotlin 三端代码，安卓端用 Compose 原生实现（§4.5、§7） |
| 6. 浏览器与安卓端授权，加设备指纹认证 | 照搬 ccd-android 的模型：浏览器用 passkey（Touch ID、指纹、Windows Hello），安卓用 Keystore 设备密钥，每次签名都过 BiometricPrompt（§8） |
| 实现方式：fork 早期提交，删功能但保留接口 | Web UI fork t3code 早期 tag 并保留其历史；后端用 Go 重写，并参考 paseo、t3code、orca 的实现；扩展点见 §10 |
| 不要防御性编程 | 工程原则见 §11 |

## 2. 总体架构

```
 主力电脑浏览器 ──┐
 Tether 桌面端 ──┼─ HTTPS（Cloudflare Tunnel / Tailscale Serve / 反代）
 安卓 Kotlin 端 ──┘          │
                             ▼
 ┌──────────────────── Mac mini（常开）─────────────────────┐
 │ tether-hub（hub）  127.0.0.1:47900 · 管理 socket           │
 │  ├ Web UI（go:embed 静态资源）                           │
 │  ├ API v1：Connect（unary + server-stream）+ WS 终端     │
 │  ├ 授权：身份密钥 · 配对审批 · passkey · 设备密钥        │
 │  ├ 节点管理：SSH 引导 · 安装 · 版本 · 连接监督           │
 │  ├ 事件总线：入口游标 · 按节点游标转发 · resync          │
 │  └ 控制桥：跨节点委派与交接 · 用量汇总                   │
 │        │ tether-node attach（stdio 跑 h2c）            │
 │ tether-node（本机节点）                                │
 └────────┼─────────────────────────────────────────────────┘
          │ ssh <host> ~/.tether/bin/<build>/tether-node attach
          │ （stdio ⇄ node 的 unix socket，其上跑 h2c）
   ┌──────┴───────────────┬─────────────────────┐
 VPS-1 tether-node    VPS-2 tether-node    …
   ├ driver/claude   stream-json 控制协议 ⇄ claude CLI
   ├ driver/codex    JSON-RPC ⇄ codex app-server
   ├ driver/acp      ACP ⇄ agy acp / opencode acp / copilot --acp / …
   ├ terminal        PTY（有 tmux 时持久化）· shell 与智能体原生界面
   └ files · git · worktree · 用量记录 · 委派端点
```

三类进程：

- **hub（`tether-hub`）**：只在 Mac mini 上运行。负责授权、对外 API、Web UI 静态资源、节点注册与连接、事件聚合，以及跨节点的委派转发和用量汇总。它不直接跑智能体。
- **node（`tether-node`）**：每台机器一个，Mac mini 自己也有一个。负责智能体进程、PTY、文件、git，以及会话的显示模型。它不对外开端口，只监听两个本机 unix socket：属主通道 `~/.tether/node/run/node.sock`（0600，供 `attach` 和 `admin` 应急 CLI 使用，`SystemService.Shutdown` 仅认此通道）和智能体编排通道 `~/.tether/node/orch/s.sock`（0600，同目录下放 `tether-node` CLI 副本，仅开放 `/internal/orch/*`，沙箱只挂载 `orch/`）。macOS 的 socket 路径最长 103 字节（Linux、Windows 是 107），root 太深放不下时（如桌面端本机模式在 `~/Library/Application Support/…` 下的数据目录），两个 socket 改放到 `~/.tether/run/<目录哈希>/`，各占一个目录（`internal/sockpath`）。
- **客户端**：浏览器里的 Web、MyGo 桌面端（内嵌同一份 Web 前端）和 Android。它们只连 hub。

## 3. 关键决策

### D1 后端用 Go，前端用 TypeScript，安卓用 Kotlin

hub 和 node 都是 Go 写的静态二进制（`CGO_ENABLED=0`）。

- **理由**
  - VPS 上零运行时依赖。orca 为了跑 Node 写的远端 runtime，要随包附带固定版本的 Node 24 和三套 libc 的 `node-pty` 预编译件。Go 交叉编译一条命令就能出 linux/darwin × amd64/arm64 四个产物。
  - 小 VPS 上内存占用低。
  - 智能体协议全是 stdio 上的 JSON（Claude stream-json、Codex JSON-RPC、ACP JSON-RPC），与实现语言无关。
  - Moshi Go 已经证明 Go 能把 transcript、PTY、mux、网关这一整套做好。
- **代价**：驱动层要用 Go 重写，参考 paseo、t3code、orca 的 TypeScript 实现（见 references.md）。
- **逃生口**：只有 TS SDK 的智能体，可以用一个小 TS sidecar 包成 ACP agent，经通用 `acp` 驱动接入。TS 只出现在 sidecar 里，不进入核心。
- **为什么不 fork t3code 或 paseo 的 server**：两者都要求每台 VPS 装 Node 运行时。t3code 的契约是 Effect Schema，只有 TS 能用，Kotlin 端只能手抄类型。paseo 的客户端是 Expo/RN，而且有一段 AGPL 时期。

### D2 Protobuf 作为单一契约，用 Connect 承载

- `proto/` 用 buf 管理，生成三端代码：Go（`connectrpc.com/connect/v2`，handler 直接收发 proto 消息）、TS（`@connectrpc/connect-web` + `@bufbuild/protobuf`）、Kotlin（`connect-kotlin` + protobuf-kotlin）。
- 对外 API 用 Connect 协议：unary 加 server-streaming 在 HTTP/1.1 上也能跑，对浏览器和隧道友好。默认 JSON 编码，抓包可读；安卓可以切 binary。
- 终端 I/O 与预览端口隧道：浏览器不支持 Connect 双向流，所以 hub 在 `/nodes/{node}/tether.node.v1.TerminalService/AttachTerminal` 和 `/nodes/{node}/tether.node.v1.PreviewService/Dial` 这两个过程路径上接受 WebSocket 升级。每条二进制消息就是一条 protobuf 编码的请求或响应（终端：`AttachTerminalRequest` / `AttachTerminalResponse`；预览隧道：`DialRequest` / `DialResponse`）。这样不用另定帧格式，各端共用同一套契约。hub 校验 `Origin`：要么与请求的 Host 相同，要么在 `--origin` 列表里。流结束时以 1000 关闭；重试也会同样失败的错误（终端不存在、端口未监听、被拒绝等）以 4400 加对应 HTTP 状态码关闭（如 4400、4404），客户端据此停止重连并提示，其余错误以 1011 关闭。终端客户端在建连前缓存输入帧，start 之后立即补发；预览隧道的接入约定见 §4.3 `PreviewService`。
- hub 到 node 走 HTTP/2（h2c 跑在 ssh stdio 上），双向流可用，终端和预览隧道在这一段直接用 bidi stream。
- 生成代码不手改。契约要变，只改 proto，并遵守 buf 的 breaking 检查。

### D3 按 URL 路径前缀路由到节点

- 契约分两层：
  - `tether.node.v1`：节点自己的 API，资源名在节点内部，如 `sessions/{id}`、`workspaces/{id}`。
  - `tether.hub.v1`：hub 自己的 API，包括授权与设备、节点列表、合并后的事件流、跨节点交接和用量汇总。
- hub 把 `/nodes/{node}/<procedure>` 原样反向代理到该节点，只去掉路径前缀，不解码消息体，所以 unary、server-stream 和以后的接口都自动可用，路由层不随方法增加。节点上的几个普通 HTTP 端点也走同一前缀：上传附件（`/attachments`）、读写原始文件（`/raw`）、图片预览（`/media`）。
- 客户端为每个节点建一个 base URL 为 `/nodes/{node}` 的 Connect transport。全局唯一的键是 (节点 id, 资源名)。
- hub 的事件流用 `NodeEvent{node, event}` 包装节点事件，客户端由此知道每条事件属于哪个节点。

### D4 显示模型在 node 端归一化，客户端是薄渲染器

这是 ccd-android 的经验：版本相关的知识留在服务端，客户端只画 item。

- **归一化模型**：node 把各驱动的事件统一成一套模型，设计参考 paseo 的 `AgentStreamEvent`、`AgentTimelineItem`、`ToolCallDetail`、`AgentPermissionRequest`。
- **事件**：
  - `items{session, rev, upsert[], remove[]}`
  - `delta{session, rev, item, text}`：流式文本，追加到文本、思考或工具输出 item 上。智能体一次只吐几个字符，而且常常一次吐出几十段，所以节点先攒 50 ms，每个 item 合成一条再发；期间有别的事件或请求就提前发出，保证顺序和快照一致
  - `session`：会话本身的状态（空闲、运行中、出错）和排队消息。一轮结束体现在状态变化上；"等你回应"由时间线里未决的批准或提问 item 推出，没有单独的 turn、attention 事件
  - 其他：`workspace`、`agents`、`terminal`、`task`、`commands`（斜杠命令）、`settings`，以及对应的 removed 事件
- **rev**：每个会话一个单调递增的 `rev`。客户端发现 `rev` 断档，就重拉该会话视图。

### D5 hub 到 node 的传输：OpenSSH 加 `attach`

- 用系统 `ssh`，自动沿用用户的 `~/.ssh/config`、ProxyJump、ssh-agent、FIDO 密钥。开 ControlMaster 复用连接，ControlPath 放在 hub 的数据目录下，文件名是主机名的 16 位哈希；目录太深放不下时同样改放到 `~/.tether/run/<目录哈希>/`。
- 连接命令是 `ssh <host> ~/.tether/bin/<build>/tether-node attach --root ~/.tether/node`。`attach` 把 stdio 桥接到 node 守护进程的 unix socket，守护进程不在就先拉起再桥接。hub 把这个 ssh 子进程的 stdin/stdout 当作 `net.Conn`，在上面跑 h2c。
- 网络断开时 ssh 的连接可能不关闭，只是不再收发数据；ssh 自己的保活要将近一分钟才放弃。所以 hub 给这条 h2c 连接开了心跳：空闲 10 秒发 ping，5 秒内没有回应或写不出数据就关闭连接，进行中的请求随之失败，hub 重新拨号。连接意外断开后，hub 先结束这台主机的 ControlMaster 再重连，免得新的 ssh 又卡在失效的 TCP 连接上。
- 好处：远端不开端口，也不要求 sshd 允许端口转发。这是 orca 的 "stdio bridge" 思路，但由同一个 Go 二进制完成，不依赖远端有 Node。
- Mac mini 本机的 node 也走同一条 `attach` stdio 路径（`LocalDialer` 与远端共用 `attachCommand`，在 stdio 上跑 h2c），只少了外层 `ssh`。
- WSL 分发里的 node 走同一条 stdio 路径，只是 `attach` 前面换成 `wsl.exe -d <distro> --exec`（本机）或 `ssh <host> wsl.exe -d <distro> --exec`（远端 Windows），见 §6。

### D6 不可变的版本化安装

- 每个构建装进 `~/.tether/bin/<sha12>/tether-node`（目录名是可执行文件 sha256 的前 12 位，也就是"构建指纹"）；守护进程的状态在 `~/.tether/node/`。
- 流程：
  1. 流式上传到 `.partial`。
  2. 校验 sha256。
  3. 原子 `mv` 到位，所以目录里要么什么都没有，要么是完整的构建。
- 连上后比较守护进程上报的版本/构建指纹（`NodeInfo.version`、`NodeInfo.build`）和 hub 带的程序：两边都是发布版本（`MAJOR.MINOR.PATCH`）时**只升不降**（更高版本才替换，版本相同或更低不降级也不设 `pending_build`），任一边为开发构建时按哈希替换。判定需要替换且没有正在进行的对话时，调 `SystemService.Shutdown` 让旧守护进程退出，再用新构建 `attach` 拉起。有对话在进行就先沿用旧的，`Node.pending_build` 记下要换成的构建，客户端显示「待更新」；hub 在事件流里每看到一个会话不再运行（或被删除）就用 `ListSessions` 复查，最后一个对话结束时当场替换，不等下次连接。替换期间节点处于连接中，阶段为「更新节点程序 …」。
- 旧构建目录由守护进程启动时自己回收，只保留当前构建和最近的一个旧构建，以便回退（hub 不再为此跑远端脚本，WSL 和 Windows 上也一样）。
- 这是 orca orcad 安装模型的精简版，去掉了它的 activation journal 和 fence 层。

### D7 会话存活与恢复

- **结构化驱动**（claude、codex、acp）：智能体进程归 node 管。node 升级或重启后，用原生句柄恢复：`claude --resume <id>`、codex thread resume、ACP `session/load`。node 持久化每个会话的 `native_handle`。
- **终端**（shell 和智能体原生界面）：主机上有 tmux 时，终端跑在节点专用的 tmux socket（`~/.tether/node/run/tmux.sock`）里，独立于守护进程存活，守护进程升级或重启后重新 attach；没有 tmux 时随守护进程结束。

### D8 授权模型沿用 ccd-android

详见 §8。远程浏览器访问必须走 HTTPS 源，因为 WebAuthn 和 WebCrypto 只在 secure context 下可用。纯 IP 加端口映射的 http 不在支持范围内。

### D9 Web UI fork t3code `v0.0.22`，保留设计系统，重写业务组件

- 基点：t3code `v0.0.22` = `f4c9418d40`（2026-05-04，MIT）。
- 导入方式：`git subtree split --prefix=apps/web` 拆出 `apps/web` 的 824 个提交，再用 `git subtree add --prefix=web` 带历史并入（合并提交 `a6ebdf8`）。以后可以按路径从上游 cherry-pick。
- 原计划是换掉数据层、保留业务组件。实际看过代码后改了策略：t3code 的业务组件直接依赖它自己的 orchestration 读模型（`ChatView.tsx` 138KB、`Sidebar.tsx` 125KB、`store.ts` 68KB，处处引用 `@t3tools/contracts` 的类型），给它们写适配层等于在前端重建一遍 t3code 的服务端模型。
- 现在的做法：
  - 保留：`components/ui/*` 原语（Base UI + shadcn 风格）、`index.css` 主题 token、侧栏布局与可拖拽宽度、主题切换。
  - 重写：侧栏、新建会话页、会话时间线、Composer、权限卡片、工作区目录选择，按 t3code 的结构与样式实现，直接用我们的契约。
  - 删除：t3code 的其余业务代码和品牌资源，都留在历史里可以找回。
  - 换品牌：名称、图标、配色和字体都换掉，不用 T3 的资源。配色是内置的多套预设，默认 `codex`，另有 `claude`、`claude-code`、`oled` 等，也可以自定义（见 `web/src/hooks/useTheme.ts`）；默认字体是 Maple Mono。
- `web/LICENSE-t3code` 按 MIT 要求保留 t3code 的版权与许可声明。

### D10 桌面端用 MyGo

原计划从 t3code 的 `apps/desktop` 精简出一个 Electron 壳，实际用 MyGo（`desktop-go/`，品牌 Tether），复用系统原生 WebView（macOS WKWebView、Windows WebView2、Linux WebKitGTK），不用随包带 Chromium，安装包小，且与后端同为 Go，`CGO_ENABLED=0` 交叉编译。桌面端和浏览器用同一份 Web 前端，有两种模式：

- **standalone**：直接引用 `server` 模块在进程内运行 hub，并拉起随包附带的本机 `tether-node` 节点，同时给本机浏览器提供完整的 Web 界面。
- **remote**：连接已有的 hub（比如 Mac mini 上的那个），可以保存多个 hub 并切换。
- standalone 模式下，设置的「设备与登录」页有「切换到网址」：选已保存的 hub 或填新网址，切过去后停止本机的 hub 和节点（节点经 `node.Stop` 停掉所有智能体后退出）。这个入口只在桌面端出现。

Mac mini 上的 hub 仍由 launchd 托管，不依赖桌面端。细节见 §4.6。

## 4. 组件设计

### 4.1 hub（`server/cmd/tether-hub`）

| 模块 | 职责 |
|---|---|
| `hub`（`hub.go`） | 组装各服务；把 `/nodes/{node}/` 反向代理到节点；为每个客户端的 `Watch` 按节点转发各节点的事件流（`events.go`），回放缓冲用 `internal/eventlog`（字节数加时间窗上限：hub 只装入口自己的事件，4 MiB、1 小时；节点 16 MiB、1 小时）。入口或某个节点续不上时，对应的 `hello` 的 `resumed` 为 false，客户端只重拉那一部分（即下文的 resync）。`roster.go` 持有入口的名册：升级时从旧的 `devices`、`nodes` 表生成第 1 纪元，之后配对、节点注册和移除都签条写进名册，并经节点的 `SyncRoster` 双向补齐（[decentralization-spec.md](decentralization-spec.md) S8） |
| `hub/auth` | 身份密钥，hello 签名，配对，passkey（`go-webauthn/webauthn`），设备密钥登录，会话票据的签发、校验、续期与注销，吊销 |
| `hub/nodes` | 节点注册表（来源是 `~/.ssh/config`、手动添加与节点主动注册）与连接监督；`Dialer`：`LocalDialer`（本机）、`RemoteDialer`（ssh、本机 WSL 分发、经 ssh 到 Windows 的 WSL 分发，§6）和 `ReverseDialer`（节点经 WebSocket 出站接入，§6.1）；安装与构建替换；终端与预览隧道 WebSocket 桥；控制桥（§5.5） |
| `hub/sshx` | 用系统 OpenSSH 执行命令，ControlMaster 复用连接，ControlPath 是 `<data>/ssh/<主机名哈希>`，路径太长时改放 `~/.tether/run/<目录哈希>/`（`internal/sockpath`）。hub 在 Windows 上时不复用：Win32-OpenSSH 不支持 ControlMaster |
| `hub/store` | SQLite `hub.db`（`modernc.org/sqlite`，无 CGO）：名册的条和根、设备在本入口的最近在线时间、节点的传输配置（kind、ssh 目标、WSL 分发、反向节点公钥与指纹、last_seen）、旧 token 哈希、本入口注销的票据、自定义模型价格。旧的 `devices` 表只在升级生成名册时读取。配对与节点注册请求只在内存里 |
| `hub/webui` | 用 `go:embed`（`-tags embedweb`）提供 Web 的构建产物，`/assets/*` 设 `private, immutable`。Web 收到入口换了 `boot` 的 `hello`（hub 重启过）时重新取 `index.html`，入口脚本和页面正在跑的不同就常驻提示“Tether 已更新”并给刷新按钮（`web/src/lib/webBuild.ts`）；桌面端自带 Web 资源，不会触发 |
| `orch.go`、`usage.go` | 跨节点交接（`OrchestrationService`）和委派转发；汇总各节点的用量与费用（`UsageService`） |
| 管理 socket | `<data>/admin.sock`，数据目录是 0700，所以只有 hub 所在的用户能连。挂载 `DeviceService` 与 `NodeService`，`tether-hub pairings / approve / deny / devices / revoke` 走它，同时支持审批设备配对和节点注册，不需要另外的管理令牌 |

端口选 47900，避开 ccd bridge 在同一台 Mac mini 上已占用的 47800/47809。

### 4.2 node（`server/cmd/tether-node`）

| 模块 | 职责 |
|---|---|
| `node`（`daemon.go`、`node.go`、`join.go`、`connect.go`、`admin_cli.go`、`health*.go`、`svc_*.go`） | `serve`（守护进程，监听属主通道 `run/node.sock` 与智能体通道 `orch/s.sock`，复制 CLI 到 `orch/tether-node`，按 `entries.json` 和名册向每个带地址的入口各维护一条出站反向 WebSocket，`--connect` 已废弃）、`join`（交互式注册到 hub）、`attach`（stdio 桥）、`stop`（让守护进程停掉智能体后退出）和 `admin`（直连 `run/node.sock`、不经 hub 的属主应急 CLI：`sessions`、`show`、`prompts`、`answer`、`send`、`cancel`，只输出给人看的文本；关闭守护进程用 `stop`）；各 Connect 服务的实现（`Shutdown` 仅允许属主通道）；控制桥（`bridge.go`）和独立于主路由的委派端点 `/internal/orch/*`（`orch_http.go`）；节点设置与单 owner 主机探针采样器（`healthSampler`：按需运行，2 秒采样、150 点/5 分钟环形缓冲、最后一个订阅者离开后宽限 30 秒停采，Linux/darwin/Windows 全无 CGO 手写采集，仅 `detail=true` 订阅时采集磁盘/网卡/Top 进程明细） |
| `node/session` | 每个会话一个 actor goroutine，是该会话状态的唯一所有者；维护显示模型（items 和 rev），持久化 native handle。时间线只在用到时留在内存里：节点启动时只读会话行，有请求要用时间线才从库里载入；没有智能体进程的会话闲置 5 分钟后把它放掉（列出会话、置顶、归档、改名不会载入）。智能体进程在会话不在轮次中、也没有运行中的后台任务时，闲置 30 分钟（期间既无智能体输出也无对会话的请求）就关掉，下次发消息再从 native handle 拉起，免得委派出去的子会话长期占着进程、内存和 inotify 实例。会话管理器负责智能体探测（结果按 CLI 版本缓存）、排队与插话、fork 与 rewind、交接、watch、原生会话导入（Claude Code、Codex 读 transcript，ACP 智能体经 `driver.Importer`，§5.3）、标题生成和用量回填（§5.4） |
| `node/driver/*` | 智能体驱动，见 §5 |
| `node/terminal` | PTY（`creack/pty`）上的登录 shell 和智能体原生界面；有 tmux 时持久化（将来可加 zellij、herdr，接口参考 Moshi 的 mux drivers） |
| `node/ports` | 按需发现节点本机监听的开发服务器（Linux 读 `/proc/net/tcp{,6}` 与 `/proc/*/fd`，macOS 用 `lsof`，Windows 用 `netstat -ano` 加进程表），排除节点自身与托管 Chromium，仅保留归属工作区或 `GET /` 返回 `text/html` 的端口（探测结果按 `(port, pid)` 缓存），按 `<title>` / 工作区+框架 / 入口脚本起名；支持发 SIGTERM 停止进程 |
| `node/browser` | 单一所有者 actor goroutine 管理节点浏览器状态：按需探测系统 Chromium/Chrome/Edge（不自动下载）并以 `--headless=new` 拉起（`sysproc` 托管进程树，0 标签 60 秒或无观察者 10 分钟关闭以省资源，休眠保留标签 URL）；自写基于 `coder/websocket` 的轻量 CDP 客户端（单连接 `flatten` 多路复用），支持 `Page.startScreencast` 2 帧背压串流、输入合批、自动应答 JS 弹窗、`window.open` 接管为新标签，以及 `go:embed` 嵌入的页内批注脚本（穿透 open Shadow DOM、Moshi 优先级源码定位、区域元素摘要、CDP 裁剪截图复用 `/attachments`） |
| `node/files` | 浏览目录、读文件、写文件（含工作区外智能体目录 `WriteExternalFile`）、模糊搜索、上传附件；所有路径经 `os.Root` 限制在允许目录内，符号链接也越不出去。附件随会话走：消息发出或排队时在库里记下它属于哪个会话（fork 共享源会话的），删会话时删掉只有它有的附件；上传后一天还没随消息发出的，节点启动时清掉 |
| `node/knowledge` | 按工作区管理项目笔记、项目待办（同计划依赖防环校验）、工作区 `.tether/plans/<slug>-<id>.md` 计划文件（按修改时间缓存 `# ` 标题与 `## Steps` 勾选进度），以及各已探测智能体的原生指令/规则/记忆文件列表；每次变更发 `KnowledgeChanged` |
| `node/git` | 经 git CLI 读写：status、diff、log、分支、暂存、提交、推送、worktree |
| `node/store` | SQLite：工作区、会话（含挂接状态 `pinned_state`）、items、任务、智能体目录、设置、watch、用量记录、终端、附件归属、项目知识（笔记/待办/计划索引）。行里存 protobuf 编码的消息，表结构不随字段变。时间线每条 item 单独提交，所以用 WAL 加 `synchronous=NORMAL`：提交不等落盘，断电可能丢最后几条，节点进程崩溃不会 |

### 4.3 契约（`proto/`）

```
proto/tether/hub/v1    AuthService · NodeEnrollmentService · EntryService · DeviceService · NodeService · EventService · OrchestrationService · UsageService
proto/tether/node/v1   WorkspaceService · SessionService · AgentService · TerminalService · PreviewService · PortService · BrowserService
                         FileService · GitService · ReviewService · KnowledgeService · SystemService · UsageService · EventService；item.proto 是时间线的显示模型
proto/tether/roster/v1 名册声明与会话票据（Signed · Statement · Member · Ticket，无 RPC 服务）
```

hub 自己的服务（`tether.hub.v1`）：

- **AuthService**：`Hello`、`Me`、`StartPairing`、`FinishPairing`、`AwaitPairing`、`StartLogin`、`FinishLogin`、`Logout`
- **NodeEnrollmentService**（公开，仅服务节点入网与连接握手）：`StartNodeEnrollment`、`FinishNodeEnrollment`、`AwaitNodeEnrollment`、`StartNodeConnect`
- **EntryService**（公开，入口间凭名册公钥签名鉴权）：`SyncRoster`（§14）
- **DeviceService**：`ListDevices`、`RevokeDevice`、`ListPairings`、`DecidePairing`、`ListEntries`
- **NodeService**：`ListNodes`、`ListSshHosts`、`AddNode`、`RemoveNode`、`ListNodeEnrollments`、`DecideNodeEnrollment`。`AddNode` 收 ssh 目标和可选的 WSL 分发（§6）；主动注册节点通过 `NodeEnrollmentService` 发起并经 `DecideNodeEnrollment` 批准（§6.1）。`Node` 带 `kind`（`LOCAL`/`SSH`/`REVERSE`）、`key_fingerprint` 和 `last_seen_time`。探测、安装和升级在连接时自动完成，没有单独的接口
- **OrchestrationService**：`HandoffSession`（跨节点交接，§5.5）
- **UsageService**：`GetUsageSummary`（汇总各节点）、`GetPricing`、`SetPricing`（自定义模型价格）
- **EventService**：`Watch{entry, nodes}` server-stream，带入口事件的游标和每个节点的游标（§7）。事件有 `hello{resumed, boot}`、`node`、`node_removed`、`node_event`（包着节点事件）、`pairings`、`node_enrollments`、`heartbeat`

**路径约定**：节点给出的绝对路径一律用正斜杠，Windows 上写作 `C:/Users/me/app`（工作区、家目录、浏览目录、worktree、原生会话、技能、智能体程序路径，以及智能体报来的文件改动和命令目录，都在节点出口转换）；节点收的路径两种分隔符都认。旧版本存下的 `C:\…` 工作区和 worktree 路径在加载时转换。客户端把 `/`、`~/` 和 `C:/` 开头的路径当作绝对路径，智能体正文里写的 `C:\…` 先转成正斜杠再打开（Web 的 `lib/paths.ts`）。

节点的服务（`tether.node.v1`，经 `/nodes/{node}/` 访问）：

- **WorkspaceService**：`ListWorkspaces`、`CreateWorkspace`（已有目录，可带显示名；路径已是工作区时原样返回，不改名）、`UpdateWorkspace`、`DeleteWorkspace`、`BrowseDirectory`（路径可写成 `~` 或 `~/…`；每个条目带绝对路径 `path`；Windows 上 `"/"` 列出各盘符，盘符根的上一级就是它）、`CreateDirectory`（在已有目录里新建一级子目录，名字照原样使用；重名返回 `ALREADY_EXISTS`；Windows 上拒绝以点或空格结尾的名字，因为系统会悄悄去掉它们）、`ListScripts`（列出工作区配置与自动探测的脚本）
- **SessionService**：
  - 基本：`ListSessions`、`CreateSession`（传入 `discussion` 配置即可创建 `agent = "discussion"` 的多智能体讨论室，§5.6；可传 `worktree_branch` 新建隔离 worktree 或互斥的 `worktree_path` 绑定该工作区仓库下已有非 prunable worktree）、`GetSessionView`（可以只取最后几轮，并告知前面省略了几轮）、`SendMessage`（立即发送、排队或插话；讨论室支持 `/summarize` 立即总结）、`Interrupt`、`AnswerPrompt`（批准、提问、计划卡片以及讨论室冒泡的代理批准回应）、`UpdateSession`（标题、模型、模式、选项、置顶、归档、`knowledge_pins` 会话挂接；归档不在运行的会话会关掉其智能体进程并放掉时间线，归档讨论室连带归档参与者；讨论室拒绝修改模型/模式/计划/选项）、`DeleteSession`（删除讨论室时默认归档参与者子会话）
  - 排队消息：`UpdateQueuedMessage`、`DeleteQueuedMessage`
  - 后台任务：`ListTasks`、`StopTask`、`GetTaskOutput`
  - 历史：`ForkSession`、`RewindSession`、`DiscoverNativeSessions`、`ImportNativeSession`
  - 编排：`BuildHandoffContext`、`HandoffSession`、`ReadSessionSummary`、`WatchSession`、`UnwatchSession`、`ListWatches`、`DeliverWatchNotice`
  - 其他：`ListSkills`、`ListDiscussionModes`（列出内置、用户级、仓库级讨论模式，坏模式带错误原文，§5.6）、`PreviewDiscussion`、`CreateDiscussionMode`、`DeleteDiscussionMode`、`RegenerateSessionTitle`
  - 显示模型（`item.proto`）：思考带 `duration`（节点在思考由流式转为结束时按创建时间补上，导入或回放的没有）；`ToolKind` 有 `SKILL`；`SubagentDetail` 的 `node_id` / `session` 指向委派出的子会话，此类工具项只是指针，状态以子会话自身为准；`Task.stoppable` 由驱动声明能否单独停止（Claude 全部可以，Codex 只有后台 shell，ACP 不支持）。除消息、思考、工具、提示卡片、用量外，新增 `DiscussionEntry`（群聊发言、阶段名、立场、置信度、投票状态与模式自定义的输出字段）和 `DiscussionProgress`（本批就地刷新的参与者进度卡）
- **AgentService**：`ListAgents`（节点上可用的智能体及其探测到的模型、模式和选项）。守护进程启动时把登录环境的 PATH 并入自己的 PATH（Unix 读交互式登录 shell 的 `$PATH`，Windows 读注册表里系统和用户的 `Path`）；`refresh` 重新探测时再并一次，守护进程启动后才装的 CLI 也能找到
- **TerminalService**：`ListShells`（实时探测节点上可用的交互式 shell）、`CreateTerminal`（可选 shell、智能体原生界面或脚本）、`ListTerminals`、`UpdateTerminal`、`KillTerminal`、`AttachTerminal`（双向流；浏览器经 hub 走 WS）。终端是 node 守护进程里的 PTY，保留最近 256KB 输出；进程环境补齐 `TERM=xterm-256color`、`COLORTERM=truecolor` 及（Unix 未配置显式 locale 时的）UTF-8 `LANG`。新接入的客户端先收到这段输出作为快照（Web 端回放快照期间过滤 xterm.js 产生的查询应答，避免重复 DA/DSR 字节落入 shell；已知边界：多客户端同时在线时，实时输出中的终端查询仍可能被多个客户端各自应答一次）；跟不上输出的客户端会被断开，重连后从快照重新开始。多个客户端可以同时接入，尺寸以最后一次 resize 为准（注：OpenCode 等自适应 TUI 的侧边栏需要约 ≥120 列才会显示，实测 resize 后 tmux 内层 pane 与 xterm 尺寸一致，侧栏窗格较窄时可最大化窗格或打开全屏终端页）。有 tmux 时以 `-u` 启动并幂等配置 `escape-time 10`、24-bit Truecolor 与探测得到的 `default-terminal`，终端在守护进程升级替换后仍在，没有时随之结束
- **PreviewService**：`Dial`（双向流；桌面端和安卓经 hub 走 WS）。用途：把远端节点 `127.0.0.1:<port>` 上的开发服务器通过字节隧道映射到客户端本机同号端口 `127.0.0.1:<port>`，让桌面端（本地 WebView / iframe 或系统浏览器）与安卓（本地 WebView）原生渲染与调试，节点不开端口、客户端只连 hub。桌面端与安卓接入约定：
  - **连接映射**：客户端在本地监听 `127.0.0.1:<port>`，每个 accepted 本地 TCP 连接独立打开一条到 `/nodes/{node}/tether.node.v1.PreviewService/Dial` 的 WebSocket（沿用已登录设备鉴权与 Origin 校验），每条二进制帧是一条 protobuf 编码的 `DialRequest` 或 `DialResponse`。
  - **首帧与半关闭**：客户端建连后的第一帧必须是 `DialRequest{open: {port, annotate}}`（`port` 范围 `1–65535`，节点只拨自身 `127.0.0.1:<port>`，调用方不能指定主机）；之后双方收发 `data` 字节块。任意一方写完（TCP FIN）发送 `close_write` 做半关闭，另一方仍可继续读取，直到双方均关闭才正常结束（HTTP keep-alive 复用与 WebSocket 升级均原样工作）。
  - **批注注入与转发桥（`annotate=true`）**：当 `DialOpen.annotate` 为 true 时，节点通过 `net.Pipe` 接单连接 `http.Server` 跑 HTTP/1.1 反向代理（WebSocket 升级透传，文档/iframe 请求去掉 `Accept-Encoding`）；对未压缩的 `text/html` 响应在 `<head>` 后（无 `<head>` 则在最前）注入 `<script src="/__tether/annotate.js"></script>`，并移除 `Content-Length` 与 `Content-Security-Policy`。`GET /__tether/annotate.js` 由节点直接返回 `annotate.js` 加转发桥 `preview_bridge.js`（仅在 `window.parent !== window` 时生效）：父窗口发 `{tether: 1, id, op: "hit" | "region", ...}` 时返回 `{tether: 1, id, result}`；支持 `op: "back" | "forward" | "reload" | "location"`；页面加载及 `pushState`/`replaceState`/`popstate`/`hashchange`/标题变化时主动向父窗口推送 `{tether: 1, type: "location", url, title, canGoBack, canGoForward}`。
  - **关闭码**：`1000` 表示双方正常半关闭完成；`1003` 表示客户端发来的帧不是 `DialRequest`；`4400`–`4404`（`4400` 加 HTTP 状态码）表示重试无意义的错误（如 `4400` 端口未监听或首帧/端口非法、`4401` 未认证、`4403` 无权限、`4404` 节点不存在），客户端应直接关闭本地 TCP 连接并提示原因、不重试；`1011` 表示瞬态或传输错误（如节点离线、上游连接中断）。
- **PortService**：`WatchPorts`（server-stream，只在有流打开时每 3 秒扫描，首帧全量、变化再推）、`KillPort`（SIGTERM / Windows 终止进程）
- **BrowserService**：`ListTabs`、`CreateTab`（无浏览器返回 `FailedPrecondition` 加安装提示）、`CloseTab`、`AttachTab`（双向流；浏览器经 hub `/nodes/{node}/tether.node.v1.BrowserService/AttachTab` 走 WS 桥接，帧带 seq 与 ack 背压、输入合批、锁定预设或跟随活跃操作者视口）、`CaptureAnnotation`（点选或框选元素元数据 + 长边 ≤ 1024px 的裁剪 PNG 附件）；标签变化经 `EventService.Watch` 广播（`BrowserTabChanged` / `BrowserTabRemoved`）
- **FileService**：`ListDirectory`、`ReadFile`（文本带 `sha256`）、`WriteFile`（带期望哈希，对不上返回 `FailedPrecondition`；临时文件加改名，保留权限位）、`SearchFiles`（模糊搜索）、`SearchContent`（工作区内文本内容搜索，支持大小写、全词、正则和 glob 过滤）、`ReadExternalFile`（只读打开工作区外的智能体产物，文本带 `sha256`：符号链接解析后须落在工作区、会话 Worktree 或 `~/.claude`、`~/.codex`、`~/.gemini`、`~/.agents`、`~/.config/opencode`、`/tmp` 内，未命中时再按 `git rev-parse --git-common-dir` 放行与任一工作区同属一个仓库的关联 worktree，仍拒绝 `~/.ssh`、`*.pem`、`*.key`、`.env*` 等凭据，限 1 MiB）、`WriteExternalFile`（仅允许写入 `~/.claude`、`~/.codex`、`~/.gemini`、`~/.agents`、`~/.config/opencode` 下的非凭据文本文件；`expected_sha256` 校验乐观锁，为空时要求文件不存在并自动建目录，临时文件加原子改名）
- **KnowledgeService**：`GetKnowledge`、`CreateNote`、`UpdateNote`、`DeleteNote`、`CreateTodo`、`UpdateTodo`、`DeleteTodo`、`ReorderTodos`、`ClearDoneTodos`、`CreatePlan`、`ReadPlan`、`WritePlan`、`DeletePlan`、`SetPlanSession`、`ListAgentMemory`。笔记和项目待办按工作区资源名存节点 `state.db`（worktree 会话归属其工作区），`GetKnowledge` 将已完成待办排在后面；待办的 `depends_on` 仅允许指向同一计划下的其他待办且禁止自依赖与成环（违者 `INVALID_ARGUMENT`），删待办时自动从其他待办的 `depends_on` 中清除，删计划时解除其笔记与待办关联并清空对应待办依赖。计划正文存于工作区 `.tether/plans/<slug>-<id>.md`，数据库仅存 id、文件名、关联会话与创建时间，标题取首个 `# ` 标题，进度只统计 `## Steps` 小节下的 `- [ ]`/`- [x]`（按文件 mtime 缓存），`WritePlan` 用 `expected_sha256` 乐观锁加临时文件原子改名。每次变更推送 `KnowledgeChanged{workspace}`。`ListAgentMemory` 仅列节点上已探测到的智能体（Claude、Codex、Antigravity、OpenCode、Copilot）的全局与项目原生指令、规则和记忆文件（主指令文件不存在也以 `exists=false` 列出，通配文件仅列已存在的），节点不复制也不额外注入。
  - **会话挂接机制**：通过 `UpdateSession.knowledge_pins` 将本工作区的笔记或计划挂到单个会话（持久化在 `Session.knowledge_pins`）。发送消息（含排队消息真正发出及原生 steer）时，节点解析当前挂接项及正文并计算摘要，若与该会话上次附上的摘要（持久化在 `sessions.pinned_state`）不同，则在发给智能体的文本前插入 `<tether-pinned>` 块（含 `<note>`、`<plan title="..." path="...">` 以及取消挂接时的 `No longer attached: ... (stop relying on them)`），同时时间线里的 `UserMessage.text` 只存用户原文、`UserMessage.pinned` 记录本次附上的条目及 `attached=false` 的取消条目；内容未变则不再重复附带。
- **ReviewService**（docs/ide.md §5、§6）：`GetReview`、`GetReviewFile`、`AcceptFiles`、`RejectFiles`、`SetReviewBase`、`ResetReview`。按工作区目录跟踪“磁盘相对审阅基线”的改动，与是谁改的（编辑工具、shell、别的编辑器）无关。基线在一轮开始且没有待审阅改动时推进，多轮累积到用户接受；接受只动基线，不碰 git 暂存区；拒绝把基线写回磁盘。git 目录的基线是“提交号 + 建基线时已脏文件的覆盖表”（取内容用 `git cat-file --filters`），非 git 目录或没装 git 时用 Go 遍历快照，超过上限返回 `TOO_LARGE`。每个目录一个 owner goroutine（`server/node/review`），状态在 SQLite 和 `<root>/review/blobs/`。
- **GitService**：`GetGitStatus`、`GetGitDiff`（含 `GIT_DIFF_SCOPE_BRANCH`：`merge-base base_ref HEAD` 到工作树及未跟踪文件）、`GetGitDiffSummary`（与 `GetGitDiff` 分段同序的文件清单与行数，不受 4 MiB 限制）、`ListCommits`（带 `parents`、`all_refs` 全分支拓扑图及 `skip`/`has_more` 分页）、`ListBranches`、`SwitchBranch`（运行中会话护栏精确到目标 worktree）、`StageFiles`、`UnstageFiles`、`DiscardFiles`、`CommitChanges`、`PushBranch`、`ListWorktrees`（主树在前、其余按路径排序，附轻量状态、最长前缀归属的 `workspaces` 与 `default_base_ref`）、`RemoveWorktree`（支持 `force`、`delete_branch` 和 prunable prune，拒绝主树、锁定或存在运行中/未归档会话的 worktree）。单树请求均带可选 `worktree`：空字符串为工作区自身，非空须在入口精确命中该工作区仓库 `git worktree list --porcelain -z` 中的非 prunable 路径，否则返回 `INVALID_ARGUMENT`
- **SystemService**：`GetInfo`（含静态主机信息 `kernel`、`os_name`、`cpu_model`、`cpu_cores`、节点公钥 `public_key` 与最新健康快照）、`Shutdown`（构建替换用）、`GetSettings`、`UpdateSettings`、`GetHealth`、`WatchHealth`（server-stream，首帧回放 5 分钟环形缓冲历史，之后每 2 秒推送；`detail=true` 时附带网卡速率、各挂载点磁盘、Top CPU/内存聚合进程）、`OpenControlBridge`（hub 与节点之间的双向控制流，§5.5）、`SyncRoster`（与入口双向补齐名册条：节点收下自己没有的条，返回自己持有的全部条；根由属主通道首次设定，反向连接只能设定 `entries.json` 钉住的根，之后根不同返回 `PermissionDenied`；有新条时发 `RosterChanged` 事件，节点从名册里公钥等于自己的成员得知自己的 ID，被名册移除时停止全部反向连接器。见 [decentralization-spec.md](decentralization-spec.md) S7、S8.6）、`InstallBuild`（客户端流，入口在反向节点空闲时推送新构建，节点校验落盘后原地重启，§14）
- **UsageService**：`QueryUsage`（按轮次记录的 token 和费用）、`GetRateLimits`（各智能体账号的订阅额度窗口：用量百分比、窗口长度、重置时间，`refresh` 时先重新问一遍；API 计费账号为 `USAGE_BILLED`；只有能经 CLI 报额度的驱动出现在结果里）
- **EventService**：`Watch{since, boot}` server-stream，事件见 D4

### 4.4 Web（`web/`，fork 自 t3code）

- **技术栈**：沿用 `v0.0.22` 的 React 19、Vite、TanStack Router、Tailwind v4、shadcn 风格组件、zustand。包管理从 bun 换成 pnpm。
- **信息架构**：
  - 侧栏：主导航（新会话、用量统计、机器节点 `/machines`）与 设备（在线状态、轻量 30 秒健康摘要）→ 工作区 → 会话；原生会话导入保留在新会话页顶栏，机器增删编辑仅保留在「设置 → 机器」
  - 机器总览页（`/machines`）：只读拓扑树（此设备 → Hub → 机器 → 远端 Windows 下的 WSL 第三层，标明本机 / SSH / WSL / `← 主动接入`，窄屏自动退化为带连线的缩进列表）与对标 Moshi 的实时探针详情（手写 SVG 折线/面积图、每核 CPU、内存与交换明细、网卡下行青/上行紫曲线、挂载点可用空间、Top 进程；经 `WatchHealth` 流式订阅，离页即断开，旧节点 `Unimplemented` 错误直接展示）
  - 主区：ChatView，包括时间线（对齐 Cursor：进行中的一轮全部平铺，连续同类工具按 shell / 探索（读+搜）/ 编辑 / 联网 / 技能合并成一行并实时计数，进行中用现在时加闪烁、结束后改过去时，思考显示“已思考 N 秒”，轮底一行闪烁状态（正在思考 / 正在规划下一步 / 等待子代理）；一轮结束就收进“已工作 …”（待办也收进去），只留最后一条回复，读者不在底部时折叠那一帧恢复滚动锚点，视口不跳；输入框上方“待办 n/m / 已完成 n/n”显示最后一条真实用户消息之后的根层待办，点开是完整列表；watch 回调触发的续跑轮以“已完成 N 个子代理”为轮头；用户消息按轮吸顶）、子代理两行行（标题、类型、此刻在做的事，悬停可停止，点开在对话区上方的浮层里看它的完整时间线，委派子会话还能在浮层里继续对话；输入框上方“运行中 N”）、工具调用分组、计划/提问卡片、讨论室群聊时间线（智能体品牌头像、角色、立场与置信度胶囊、点击跳到参与者子会话、就地刷新的轮次进度卡）、Composer（选智能体、模型、模式，排队与插话，`/` 命令和技能，`@` 文件或讨论室参与者，附件，讨论室"立即总结"）。新建会话页支持在单智能体与讨论室之间切换；讨论室从节点的 `ListDiscussionModes` 选模式（标出来源和可写角色，坏模式置灰并显示错误原文）、配置参与者，也可以一键开普通会话让智能体帮忙写新模式。待批准的工具调用只在 Composer 上方的审批卡里操作（多条时可逐条切换，Enter 允许一次、Esc 拒绝），时间线里对应位置只显示一行只读状态，点击跳到审批卡
  - 右侧：仿 Codex App 渐进式披露的标签化工作台（无常驻右缘图标轨，收起态 0px 边缘占位）。会话顶栏右上角放面板开关与事件驱动的 `+N −M` 改动胶囊；展开后开关移至最右列顶栏右上角，标签栏带 `+` 新标签按钮与布局菜单，空布局或点 `+` 时显示瞬态「新标签页」启动页（搜索文件或直接输入 URL 打开浏览器、快速打开卡片、最近文件、工作区脚本与开发服务器列表）。默认一列，打开的窗格（后台任务、终端、Git（含「变更」「Worktrees」「提交图」子标签）、文件、侧栏对话、服务、浏览器）都是这一列的标签；需要并排时可以把标签拆到第二列（最多两列）。终端、文件、侧栏对话、浏览器切到其他标签或启动页时保持挂载（终端与浏览器连接不断），Git、后台任务、服务切回时重新挂载。浏览器窗格支持节点多标签切换、地址栏/导航、自动与预设视口（手机/平板/桌面）、隐藏 textarea 处理中文 IME 与粘贴、手机触控单击/拖滚，以及仿 Codex App 的批注模式（悬停高亮、点选元素或拖框选区、按住空格临时操作网页、编号图钉、批注卡片攒在 Composer 上方并可单条去掉截图，发送时拼成结构化文本连同图片附件一并发出）。聊天区与工作台合计宽度不少于 900px 时并排停靠，否则浮在聊天上方；1024–1360px 的窗口打开工作台时临时收起左侧栏（不改保存的偏好），关闭后恢复。拖拽列宽和分屏比例期间直接改 DOM，松手才写入状态
  - Esc 由统一的浮层栈仲裁（`web/src/state/overlay.ts`），每次只关闭最上面一层；Base UI 的弹窗、菜单、浮层自己处理 Esc，排在所有层之上。运行中的回合在输入框里按 Esc 直接停止，焦点不在输入框时要 1.5 秒内按两次
  - 终端也有全屏终端页
  - 用量页：按节点、智能体、模型和日期汇总 token 和费用（不再混放主机健康遥测）
  - 命令面板和可自定义的快捷键
  - 设置：常规、外观、对话、新会话、智能体、机器、IDE、工作区、终端、Diff、编辑器、快捷键、设备、归档、关于。IDE 一节的布局与内置编辑器偏好和 IDE 里的虚拟 `tether-settings://settings.json`（VS Code 键名，懒加载 Monaco JSON Schema 校验，不认识的键原样保留）是同一份本机设置
  - 多屏：Agents 窗口是一棵分屏树（`state/split.ts`，最多 4 块，叶子是会话或内嵌的新建会话，存 localStorage），`/` 与 `/s/$node/$session` 由同一个 `SplitStage` 渲染，网址只镜像聚焦的那块；每块顶栏「…」菜单与 `mod+alt+d` / `mod+alt+shift+d` / `mod+alt+x` 向右、向下分屏和关闭；从侧栏拖会话进来按落点分屏或替换；同一会话不重复开；手机或窄于 900px 只显示聚焦块
  - 普通终端：终端只挂在（机器，工作区）上，新建会话页「终端」和侧栏工作区菜单直接开 shell，侧栏按工作区列出存活的独立终端；右侧终端窗格、IDE 底部面板和运行脚本开的终端带 `Terminal.docked`，只在窗格里列出，不进侧栏；智能体原生 CLI 入口叫「原版 CLI」
  - 桌面端标题栏：MyGo 在 Windows/Linux 用 `TitleBarHidden`（按钮区高 36px），网页按 `--mygo-titlebar-inset-left/right` 给贴窗口边缘的顶栏留白并挂拖动区，`/_desktop/window-theme` 让系统窗口按钮随应用深浅色
- **视觉**：沿用 t3code 的 `index.css` token 结构、布局变量（topbar 高度、`--chat-content-max-width`）和组件密度。t3code 的 `TRADEMARK.md`（2026-11-23）主张名称、logo 和 visual trade dress，所以要换品牌名、logo、主色，字体也自选，不照抄 T3 标识（现状见 D9）。
- **状态同步**：全局只有一条 `EventService.Watch` 流，所有视图从 store 派生。store 每次变化都会立即通知普通订阅者（如通知），而 React 视图每个任务只收到一次通知，一批事件只渲染一次。断线后带入口和各节点的游标重连；`resync` 时只重拉正在显示的时间线，其他打开过的时间线直接丢掉，等再次显示时加载。节点断线又续上后，补拉正在显示却没加载成功的时间线。
- **时间线加载**：打开会话只拉最后 2 轮，顶部点「显示更早的 N 轮对话」可加载更早轮次；时间线搜索与上下文弹窗里的产出文件需要全部轮次，用到时补拉（Git 面板的“待审阅”范围读 `ReviewService`，不触发补拉）；输入框上方的改动汇总用节点随视图返回的省略轮次改动合计（`earlier_changes`），不必补拉。轮次按节点编号，前面省略的轮数作为偏移，回滚、分叉用的轮次编号不受影响。store 里已有的时间线由事件流保持最新，再次打开同一个会话时不重新拉取。
- **IDE 窗口**（docs/ide.md）：独立全窗口路由 `/ide`（欢迎页）与 `/ide/$node/$workspace`（无应用侧栏，经顶栏「IDE ↗」进入，不设 `⌘E` 快捷键），按 VS Code 工作台布局组织：一侧活动栏与主侧栏（文件树、搜索、源代码管理、审阅、扩展），中间是编辑区（懒加载的 Monaco，单独分包，Shiki 出颜色）叠在底部终端面板之上，另一侧是智能体对话栏，底部为状态栏；待审阅文件支持单栏红绿视图、逐块接受/拒绝与审阅条。智能体改文件时编辑器跟随；输入框上方的摘要条显示待审阅文件数和“查看 / 全部接受 / 全部拒绝”；Git 面板「变更」视图的“待审阅”范围读 `ReviewService`。手机不加载 Monaco。
- **通知**：会话等你回应、一轮完成或出错时，在页面内提示，并按设置发系统通知（浏览器用 Notification API，桌面端走 §4.6 的原生通知）。

### 4.5 Android（`android/`）

- Kotlin 加 Jetpack Compose（原生界面，仅在开发服务器预览页用 WebView 渲染本机转发页面）。单个 `app` 模块，包 `io.github.kheesu.tether`，minSdk 31（例如 HarmonyOS 4.3 对应 Android 12）。
  - AGP、Kotlin、Compose 的版本和 ccd-android 一致，构建时尽量复用同一份 Gradle 缓存。
- 契约：Gradle 的 protobuf 插件直接从仓库的 `proto/` 生成 java-lite、kotlin-lite 和 connect-kotlin 客户端，与 Go、TS 同源。生成器 `protoc-gen-connect-kotlin` 是一个自带依赖的 jar，经单独的 Gradle 配置解析后按路径交给插件。connect-kotlin 用 0.9.0，这是基于 Kotlin 2.2 的最后一个版本。
- 网络层（`net/Hub`）：OkHttp 加 protobuf 二进制编码。拦截器把每个请求改发到当前入口；本进程第一次向某个入口发请求前先调 `Hello`，公钥等于列表里这个入口的 key、时间戳与本机相差不超过 5 分钟，才在 `Authorization` 上带票据，否则这次请求失败。响应头里有 `X-Tether-Token` 就替换保存的票据。
  - 普通调用读超时 40 秒，容得下 25 秒的配对长轮询；事件流读超时 25 秒，hub 每 10 秒有心跳，超时就说明连接已死（留出一次心跳迟到的余量）。
  - connect-kotlin 默认给每次调用 10 秒期限，已关掉，否则事件流和长轮询都会被它截断。
- 账户（`auth/Account`）：
  - 保存入口列表 `[{id, title, origin, key}]`、当前入口和票据；旧版保存的 `hub_url`、`hub_key` 升级时变成列表里唯一的一项。配对时列表里只有配对的入口，之后每次连上入口、收到 `RosterChanged` 都用 `ListEntries` 刷新：已经认识的入口保留手机用的地址，当前入口没被列出（名册里没有 origin）时留在最前面。
  - Hello 验签，并钉住配对时 hub 的公钥。
  - 设备密钥配对，签名前要过指纹或锁屏；token 失效后用设备密钥在当前入口重新登录。
  - 所有连得上的入口都拒绝票据时才退回"需要登录"，因为某个入口可能还没同步到这台设备的加入条。
  - 签名和存储都是接口：`DeviceKey`（Keystore，BiometricPrompt）和 `SecureStore`（Keystore AES-GCM 加密的 SharedPreferences）是手机上的实现。
- 同步（`state/Store`）：Web 端 `sync.ts` 和 `timeline.ts` 的直接移植。登录后由 `ConnectionService` 前台服务在前后台持续保持事件流，按入口和每个节点的游标续传（§7），按 `rev` 合并时间线，有缺口就重载。和 Web 一样，打开会话只拉最后 2 轮，顶部可以显示更早的轮次。节点事件流里的串流浏览器事件（`browser_tab`、`browser_tab_removed`）安卓端直接忽略。
  - 换入口：当前入口连续两次失败，或者拒绝票据、Hello 对不上，就按列表顺序换下一个（纯函数 `state/Failover`）。状态和游标都不动，事件流经新入口续上；全程不签名，不弹指纹。
- 界面：
  - 首页：机器、工作区、会话，以及待批准的配对卡片。
  - 会话页：Markdown 回复、可展开的工具调用和 diff、批准卡片、待办、输入框、模型和模式切换。
  - 新建会话页、设备与登录页。
  - 配色与 Web 一致，跟随系统深浅色。
- release 构建开启 R8 缩减，约 5MB。connect-kotlin 通过反射调用消息类的 `getDefaultInstance`，所以 `proguard-rules.pro` 要保留它，否则事件流一条也解不出来。
- 后台：登录后启动 `ConnectionService` 前台服务（低优先级的常驻通知），由它保持事件流。`Store` 归应用所有，界面和服务共用同一份。App 不在前台时：
  - 会话进入"等你回应"，就发一条高优先级通知。工具批准和计划类通知直接带"允许 / 拒绝"按钮，其中"允许"要求手机已解锁；提问类要打开 App 回答。
  - 一轮结束或出错，发"已完成 / 出错了"通知。
  - 在任何一端回应后，提醒都会自动撤掉。点通知直接打开对应会话。
- 后来加的：流式 Markdown、工具调用分组、排队与插话、斜杠命令与技能、原生会话导入、用量页（顶栏「用量 | 服务器」分段切换，首页「N/M 台机器在线」与机器头可直达服务器总览；多机横向胶囊联动 `HorizontalPager`，按当前页与 `STARTED` 生命周期流式订阅 `WatchHealth(detail=true)`，Compose Canvas 绘制对标 Moshi 的折线/面积图）、图片查看、Git diff 与文件预览、品牌智能体图标、打包在 `assets/clawd/` 中的官方 Clawd 动画（整像素矩形块渲染）、仿 Claude Desktop 的右侧栏（环境与 Git 分支、上下文分类明细与文件展开、待办、后台任务与子代理详情页；手机为覆盖抽屉，宽度 ≥ 840dp 为常驻分栏），以及多智能体讨论室（新建页单智能体/讨论室切换与参与者配置、群聊发言与进度卡片、输入框 `@` 参与者补全与"立即总结"，参与者直连侧栏的子代理和任务区）。
- 转发预览、服务列表与网页批注（`net/PreviewForwarder`、`state/WebAnnotations`、`ui/PreviewScreen`、`ui/PreviewAnnotationOverlay`、`ui/PreviewCapture`、`ui/SessionSidePanel`）：
  - 转发器：在 `127.0.0.1:<port>` 严格按同号端口开 `ServerSocket`（被占用直接报错，不换随机端口），每条连接经 OkHttp WebSocket 连 hub 的 `/nodes/{node}/tether.node.v1.PreviewService/Dial`（沿用当前入口与票据鉴权），首帧发 `DialOpen{port, annotate: true}` 并双向转发及处理 `close_write` 半关闭；隧道异常关闭或拨号失败且尚未向本地 socket 写过数据时返回含中文原因的 `HTTP/1.1 502` 错误页；转发按引用计数持续到该端口全部预览页关闭，不扩展前台服务。`network_security_config.xml` 沿用原有配置，已允许明文。
  - 服务列表：会话右侧栏新增「服务」分区，仅在侧栏展示且处于 `STARTED` 生命周期时通过无读超时的 `PortService.WatchPorts` 流列出节点上的开发服务器（当前工作区置顶，显示名称、`:port` 及工作区名或 cwd 末级目录），支持「打开」预览和带二次确认的「停止」（`KillPort`）。会话页快捷栏与菜单也可直接选服务或输入端口打开预览。
  - 预览页与批注：全屏 Compose 页面用 WebView 加载 `http://127.0.0.1:<port>/`，顶栏提供返回、后退、前进、刷新、URL/标题展示（取自 `WebViewClient`/`WebChromeClient`）、系统浏览器打开（`ACTION_VIEW`）与批注开关。批注模式下覆盖一层 Compose 手势层，单击调 `window.__tetherAnnotate.hit(x, y)`，长按拖动框选调 `region(rect)`（结合 WebView 缩放与 `visualViewport` 换算为 CSS px），选中后高亮并将 WebView 绘制成 Bitmap 裁剪（长边 ≤ 1024px）经 `/attachments` 上传；待发批注卡片挂在会话输入框上方，可单条去截图或删除，发送时按与 `web/src/lib/webAnnotations.ts` 一致的格式拼入正文和附件。
- 尚未做：终端、添加工作区。
- 用户的华为机没有 GMS，所以不依赖 FCM 和 passkey，后台通知完全靠前台服务保持的事件流。

### 4.6 桌面端（`desktop-go/`，MyGo）

ccd 补丁要解决的是：Claude Desktop 的前端被锁在 Electron 里。本项目从一开始就把前端做成 hub 托管的 Web 应用，桌面端只是同一份前端的又一个载体。`desktop-go/` 是独立 Go 模块（`replace` 引用 `../server`），用 MyGo 创建原生窗口和系统 WebView（macOS WKWebView、Windows WebView2、Linux WebKitGTK），支持 `CGO_ENABLED=0` 交叉编译。

- **数据目录（`internal/store/paths.go`）**：应用标识固定为 `io.github.kheesu.tether.desktop`（沿用早先 Tauri 版桌面端，已有 `device_key.pem`、`hubs.json`、`standalone-hub/` 和 `standalone-node/` 可以直接读）。
- **本地代理（`internal/proxy/proxy.go`、`upstream.go`）**：在固定的 loopback 端口 47801 上起一个本地 HTTP 服务，窗口加载它。端口固定是因为 WebView 按 origin 保存 Web 端的本机设置和布局；被占用时退回随机端口。代理会给转发的请求加上票据，所以只接受窗口自己的页面发来的请求：`Host` 不是它自己的（DNS rebinding）或 `Origin` 是别的站点的一律 403。它做三件事：
  - 提供复用 `server/hub/webui`（`-tags embedweb`）内嵌的 Web 构建产物（`server/hub/webui/dist`）。
  - 提供 `/_desktop/*` 控制 API：模式与 hub 列表、standalone 启停与自动审批、设备密钥签名、系统通知及其权限、角标、打开外部链接、窗口聚焦、标题栏按钮主题、窗口拖动，以及本机端口转发（`GET /_desktop/forwards`、`POST /_desktop/forwards/start`、`POST /_desktop/forwards/stop`）。请求要带每次启动随机生成的 secret（经 `PreloadScript` 注入 `window.__TETHER_DESKTOP_INFO__`，请求头 `X-Tether-Desktop-Secret`），Web 侧的封装在 `web/src/lib/desktop.ts`。
  - **本机端口转发（`internal/forward/forward.go`）**：桌面端打开开发服务器或 loopback URL（`http://127.0.0.1:<port>` / `localhost:<port>`）时走转发而非串流。转发器固定监听同号 `127.0.0.1:<port>`（端口被占用直接返回 409 报错，不换随机端口，保证 Host/CORS/OAuth 回调一致），每个本地 TCP 连接经当前入口打开一条带票据的 `PreviewService.Dial` WebSocket（首帧 `annotate=true`，直接使用 `server/gen` 的 `nodev1.DialRequest`/`DialResponse` 编解码，支持 `close_write` 半关闭与中文 502 错误页），持续到关闭标签或退出应用。浏览器窗格以客户端本地内存标签用 iframe 渲染，复用批注覆盖层（经转发桥 `postMessage` 命中/框选，仅发文本不附截图），并提供一键在系统浏览器打开；非 loopback 的外部 URL 在桌面端仍走节点串流。
  - 把 `/tether.*` 和 `/nodes/*`（含三条 WebSocket）反向代理到当前的 hub，注入保存的票据，并把 `Origin` 换成上游入口的。远端 hub 是一组入口：用户填的地址排第一，名册里的其他入口排在后面，当前入口连不上就按顺序换下一个（建连或故障恢复时错开 250 ms 竞速 `Hello`）；本进程第一次把票据发给某个入口之前先验它的 Hello，公钥要等于配对时钉住的或名册列出的；入口续期的 `X-Tether-Token` 由代理保存，不转给页面。入口列表在登录后、每次验过新入口后，以及 Watch 流里出现 `RosterChanged` 时，经 `ListEntries` 刷新（[decentralization-spec.md](decentralization-spec.md) S11.2）。
- **登录**：用设备密钥。P-256 密钥存在应用数据目录的 `device_key.pem`（`internal/store/crypto.go`），签名格式与安卓相同（§8）。standalone 模式下，配对码由桌面端直接经进程内 `h.AdminHandler()` 调用 `DecidePairing` 批准，不需要外部子进程。
- **standalone（`internal/standalone/standalone.go`）**：`Manager` 选端口（默认 47910，被占用时向上顺延探测最多 25 个），直接在应用进程内调用 `hub.New` 起 hub 并拉起随包的本机 `tether-node`，数据放在应用数据目录下各自的子目录（`standalone-hub/`、`standalone-node/`）。默认只监听 127.0.0.1，可选监听 0.0.0.0 供局域网访问。停止 standalone 时先停进程内 hub，再经 `node.Stop` 停掉它拉起的节点守护进程（守护进程本来会比 hub 活得久）；应用退出和改设置重启时只停 hub。hub 运行时持有数据目录里的 `hub.lock`，并把进程号写进 `hub.pid`；启动 standalone 前发现锁被占着（上次崩溃或被强杀留下的进程），就按 `hub.pid` 结束那个进程，等锁释放后再启动。Windows 上节点守护进程用 `CREATE_NO_WINDOW` 启动，拥有一个没有窗口的控制台，它拉起的智能体及其子进程共用这个控制台，不会弹出黑框。
- **外壳、托盘与通知（`cmd/tether/`）**：应用通过 `mygo.App.RequestSingleInstanceLock()` 保证单实例，窗口关到托盘后再次打开只会唤出已有的窗口。托盘显示待确认和运行中的会话数，有待确认时设应用角标；系统通知通过 `mygo.NewNotification` 发送（macOS 通过 `purego/objc` 调用 `UNUserNotificationCenter` 管理通知权限），点击通知聚焦窗口。预载脚本注入 CSS 把 `[data-drag-region]` 映射为 `--app-region: drag` 实现自定义标题栏拖动。
- **构建**：推 `v*` 标签时，CI（`.github/workflows/desktop.yml` 调用 `.github/workflows/desktop-go.yml`）为 macOS arm64、Windows x64、Linux x64 构建安装包，通过 `desktop-go/scripts/stage-resources.sh` 随包附带本机 `tether-node` 和全部 6 平台节点程序（`dist/tether-node_{linux,darwin,windows}_{amd64,arm64}`，Windows 带 `.exe`，`-s -w` 控制体积），供 standalone 的 hub 安装远端节点。

托管在 Mac mini 上的 hub 只绑 127.0.0.1，对外暴露由用户自选的隧道或反代完成，推荐 Cloudflare Tunnel 或 Tailscale Serve，因为它们自带 HTTPS。ccd 的经验照用：静态资源设 `private`，避免被 CDN 边缘缓存后绕过登录；事件流设心跳和断线回放；单 host 连接数要控制，所以事件只走一条流。

## 5. 智能体驱动层

### 5.1 接口

形状参考 paseo 的 `AgentClient`/`AgentSession` 和 t3code 的 `ProviderAdapter`，定义在 `server/node/driver/driver.go`：

```go
type Driver interface {
    Agent(ctx context.Context) *nodev1.Agent           // 安装情况：id、标题、版本，或不可用的原因；每次刷新都调
    Probe(ctx context.Context) (*nodev1.Agent, error)  // 不开轮次地问 CLI：模型及其选项、模式、默认值；按 CLI 版本缓存
    Start(ctx context.Context, spec Spec) (Conn, error) // spec.Resume 非空时续接原生会话，再加 spec.Fork 时分叉
    Interactive() []string                             // 原生交互界面的命令行
}

type Conn interface {
    Events() <-chan Event // 归一化事件；进程退出后关闭，Err 说明原因
    Err() error
    Send(in Input) error  // 开始一轮，Input 可带附件
    Interrupt() error
    Answer(prompt *nodev1.Item, option string, text string) error // 回应批准、提问、计划
    Apply(s Settings) <-chan error // 模型、模式、计划、选项；只能换进程生效时返回 ErrRestart
    Close() error
}

// 可选：智能体自己保存对话、能列出和读回时实现，用于导入面板外的会话（§5.3）
type Importer interface {
    Conversations(ctx context.Context, cwd string) ([]Conversation, error)
    Read(ctx context.Context, cwd, handle string) ([]*nodev1.Item, error) // 按 Upsert 的形状给出，不带轮次和时间
}

// 可选：能经 CLI 查询账号订阅额度窗口的驱动实现（§5.4）
type RateLimitReader interface {
    ReadRateLimits(ctx context.Context) (*nodev1.AgentRateLimits, error)
}
```

会话层和节点层用类型断言检测可选能力接口：`Driver` 可选实现 `Importer`、`RateLimitReader`；`Conn` 可选实现 `Tasks`（停止后台任务、读输出）、`Steerer`（轮次中插话，如 Codex `turn/steer`、Claude `priority="now"`、讨论室插话与 `/summarize`）、`WatchReceiver`（直接接收 `watchManager` 投递的监控事件，供讨论室驱动参与者轮次）、`Forker`（如 Codex `thread/fork`）、`Rollbacker`（如 Codex `thread/revert`）。

### 5.2 内置驱动

| 驱动 | 对接方式 | 参考实现 |
|---|---|---|
| `claude` | 直接启动 `claude` CLI，走 stream-json 输入输出，加 `control_request`/`control_response` 控制协议（`initialize`、`can_use_tool`、`set_permission_mode`、`set_model`、`interrupt`…）。这正是 Claude Agent SDK 在底层做的事 | orca `src/main/claude/claude-stream-json-connection.ts`、paseo `providers/claude/agent.ts`、t3code `ClaudeAdapter` |
| `codex` | 启动 `codex app-server`，走 stdio 上的 JSONL JSON-RPC。类型照 `codex app-server generate-json-schema` 打印的 JSON schema 手写，只声明用到的字段 | paseo `codex-app-server-agent.ts`、t3code `CodexAdapter`、orca `src/main/codex/app-server/` |
| `acp` | 通用 ACP 客户端（协议版本 1），类型照 ACP schema 手写，只含用到的部分。预置的智能体在 `acp.go` 的 `Agents` 里注册：`{ID, Title, Command, Args, Env, ProbeEnv}`，可执行文件可在节点设置里换 | orca `src/main/acp/`（含 `acp-dialects/*`）、paseo HEAD `acp-agent.ts`（Apache-2.0） |
| 原生界面 | 不是单独的驱动，而是"智能体终端"：每个驱动用 `Interactive()` 声明自己的交互式 CLI（`claude`、`codex`、`agy`、`opencode`、`copilot`），`CreateTerminal{agent}` 在工作区的 PTY 里启动它。从会话菜单打开时还传入 `session`，节点校验工作区和智能体，用会话的原生 ID 和工作目录恢复对话（远程工作区复用会话的临时目录），没有原生 ID 时返回错误。节点在 `Terminal.session` 中保留来源会话名，侧栏按节点和会话将原版 CLI 排在对应会话下方，独立终端仍按工作区显示。支持的 Unix 版 Codex 通过会话专属 Unix socket 运行 App Server，终端用 `resume --remote` 接入同一进程，依靠 `clientId` 区分 CLI 消息与 Tether 的回显。支持的 OpenCode 2.x 会话在首次打开原版 CLI 时从空闲 ACP 进程切换到会话专用的本地服务。终端用 `--server` 接入，节点通过 HTTP 和 SSE 按会话 ID 收发消息并过滤回显。关闭最后一个关联终端后，下一轮恢复 ACP。节点通过 `NativePolicyFor` 选择连接策略，由会话串行管理终端引用和释放，`Terminal.native_mode` 仅发布实际协商的模式。本地 agy 1.6.1 起的 1.x 版本支持从指定会话的只读记录补齐已结束的轮次；无法读取时仅续接。Claude Code 未开启 Remote Control 时同样走历史模式，读取 `projects/*/<会话 ID>.jsonl`，跳过 `promptSource: sdk`（Tether 经 stream-json 发出）的轮次，只导入终端输入的提示和最终回复。实时和历史连接随节点结束，独立终端仍可使用 tmux 持久化。 | orca `src/shared/agent-launch/catalog/tui-agent-config.ts` |

`acp` 驱动的实现要点：

- Codex 和 ACP 共用 `node/driver/rpc`：JSON-RPC 请求与应答配对、通知分发，Codex 不带 `"jsonrpc"` 字段，ACP 带 `"2.0"`。
- 客户端不声明文件系统和终端能力，智能体用自己的工具，需要授权时走 `session/request_permission`，映射成提示卡片；中断时按协议把未决的授权回复为 cancelled。
- 恢复会话用 `session/load`；它会重放历史，这期间的 `session/update` 全部忽略，因为节点已经存着这些 item。
- 模型和模式按会话协商（`configOptions` 里 category 为 model 的选项，或旧的 `models`），驱动发出 `driver.Catalog`（可用目录）和 `driver.Selection`（当前选中值）事件；节点记住每个智能体最近一次的目录，用 `AgentsChanged` 推给客户端，之后新建会话就能直接选模型。

`acp` 预置的注册项：

| 智能体 | 命令 |
|---|---|
| Antigravity | `agy acp`（agy ≥ 1.5 原生支持） |
| OpenCode | `opencode acp` |
| GitHub Copilot | `copilot --acp` |

Qwen Code（`qwen --acp`）、Grok（`grok agent stdio`）等也说 ACP，但还没预置。Claude 和 Codex 也能经 ACP 适配器（`@agentclientprotocol/claude-agent-acp`、`codex-acp`）接入，作为原生驱动出问题时的备选。

### 5.3 原生会话发现与导入

Codex 的本机会话列表可以跨整个节点检索。导入选定会话时，节点根据原生记录中的工作目录找到或注册本地工作区，并使用 Codex 会话索引里的显示标题。Claude Code 和 ACP 的发现仍按工作区执行。

**云端和外部客户端会话**：Codex Cloud 通过原生 ThreadService 枚举、提交、停止和读取由 Cloud 执行的原会话，绑定 Node 的 Codex 文件凭据及 ChatGPT 工作区。`Attach` 通知驱动分页历史同步，断线时仍定期读取。Tether 以服务端提供的轮次和条目 ID 更新时间线。Claude 则通过正在运行的 stream-json 进程启停 Remote Control，按用户消息 UUID 去除本地回显。桥接启用时保留空闲进程，进程退出后重新开启才会建立新的桥接。用户主动开启远程控制后，本地 Claude Code 2.x（从 2.1.337 起）终端可尝试通过 `--cloud` 和经过校验的会话页面地址接入原会话。该实验功能依赖账号权限，仍需真实账号验证。桥接失效时关闭对应终端，不自动启动另一份 `--resume`。

当前没有实时旁观面板外会话的 `observe` 模式，实现的是发现与导入（`DiscoverNativeSessions` / `ImportNativeSession`），把在面板外启动的原生会话导入成面板里可续聊的会话：

- **Claude Code 与 Codex**：借鉴 Moshi 读取本地 transcript 的思路，`DiscoverNativeSessions` 只读扫描 `~/.claude/projects/**/*.jsonl` 与 `~/.codex/sessions/**` 中属于该工作区的记录，不起子进程；`ImportNativeSession` 把选中的会话按各自 reducer 归一化成 items 导入（或刷新），之后用原生句柄 resume。

ACP 智能体（OpenCode、Antigravity 等）不读它们的私有存储（OpenCode 的 SQLite 表结构随版本变），而是走协议：驱动实现 `driver.Importer`，起一个智能体进程，用 `session/list` 列出该目录的会话（有的智能体连父目录的也列，会话层按工作区过滤），用 `session/load` 让它回放历史，回放经过和实时会话同一套转换成 items，用户消息开启一轮。智能体没声明 `list` 和 `loadSession` 就没有可导入的；要先登录的也不列（登录提示由探测给出）。回放里智能体没命名的 item 按位置命名，所以“同步最新”再读一遍时旧的 item 编号不变。导入后续聊走 `session/resume`。

### 5.4 会话层功能

这些功能在 `node/session` 里实现，对所有驱动一致，驱动有原生能力时优先用原生的：

- **排队与插话**：会话忙时新消息排在节点上（`Session.queued_messages`），所有端同步可见，可以编辑、删除或提升为插话。插话优先用 `Steerer`；驱动不支持时，校验轮次 id 后中断当前轮次再重发。
- **fork 与 rewind**：从某个已完成的轮次分叉出新会话，或把空闲会话退回到某一轮。Claude 用 `--fork-session`，Codex 用 `thread/fork` 和 `thread/revert`（先用 `thread/turns/list` 数出要退到哪一轮之前）。Web 的"侧栏对话"可以从主会话 fork 出一个旁支会话；在助手回复里划词后选"在侧栏对话中提问"，片段会挂在侧栏输入框上方（"N 个已选文本片段"），随下一条问题发出，还没有侧栏会话时新建一个（讨论室不提供这个入口）。
- **后台任务**：CLI 在后台跑的 shell、子智能体等映射成 task，可以列出、停止、读输出的末尾。Claude 的一轮在主 `result` 时若还有后台**子代理**（`TASK_KIND_AGENT` 且 `background`）在跑，驱动不结束这一轮：子代理完成后 CLI 会以 `origin=task-notification` 自动续写，续写的 `result` 到来且已无存活后台子代理时才发 `TurnEnded`，用量按各次 `result` 累加。所以会话、watch 和讨论室看到的结束就是真正的结束；等待期间可以插话，中断会连带 `stop_task` 停掉后台子代理，我们自己停掉最后一个后台子代理时当场结束本轮。后台 shell 不挡本轮结束。一轮以中断或失败结束时，节点把本轮仍是 RUNNING、且没绑在运行中 task 上的工具项收口为 CANCELED / FAILED，时间线不会一直显示“正在运行”。
- **Codex 原生子代理**：同时支持旧版 `collabAgentToolCall` 和新版 `subAgentActivity`。同一 `agentThreadId` 的活动共用一张卡片。子线程的实时事件挂在原卡片下，完成后以 `thread/turns/list` 补齐最近一轮的结果和状态。
- **标题**：新会话自动生成简短标题，可以在节点设置里关掉或追加指令，也可以手动重新生成。
- **技能**：`ListSkills` 发现全局和工作区内的 `SKILL.md`，供 Composer 的 `/` 菜单使用。
- **额度**：驱动可选实现 `driver.RateLimitReader`：Claude 用短命 CLI（与探测同参数，`disableAllHooks`）发 stream-json `get_usage`，运行中会话收 `rate_limit_event`；Codex 用短命 `codex app-server` 调 `account/read` + `account/rateLimits/read`，运行中会话收 `account/rateLimits/updated`；Antigravity 跑 `agy usage --json`，每个模型组各有 5 小时和每周窗口（`acp` 驱动只给 antigravity 包一层实现该接口）。节点的 `rateLimits`（`node/rate_limits.go`）是唯一 owner，节点启动、每轮结束、收到被动事件、`GetRateLimits{refresh}` 时更新，内容变了才发 `RateLimitsChanged`；读取失败保留上次窗口并置 `ERROR`。不定时轮询、不读钥匙串、不调未公开 HTTP。客户端按（智能体，`account_key`）跨节点合并，侧栏底部和 IDE 状态栏显示配速条，浮层与用量页列全部窗口。
- **用量**：节点按轮次记录 token、费用和耗时（`usage_records`），旧会话在启动时从历史 item 幂等回填。价格来自离线内置的价格快照（`internal/pricing`），可以在 hub 上自定义覆盖；hub 的 `UsageService` 汇总所有在线节点。

### 5.5 多智能体编排

会话里的智能体可以把子任务委派给本机或其他机器上的智能体：

- **注入**：节点给每个智能体进程注入 `TETHER_CLI`（`<root>/orch/tether-node` 副本）、`TETHER_SOCKET`（`<root>/orch/s.sock`）、`TETHER_SESSION`、`TETHER_SESSION_TOKEN`，接入 hub 后还有 `TETHER_NODE`。token 是绑定会话和跳数的 HMAC。节点还会把托管的 `tether-delegation` 技能写进 `~/.claude/skills` 和 `~/.agents/skills`，用户改过的不覆盖。
- **入口**：智能体调用 `tether-node nodes|delegate|thread ...`，或经 `tether-node mcp`（stdio 上的 MCP server）调用同样的命令，可以查看机器与智能体、派生子会话、读取子会话的轮次和结果、跟进消息、回答子会话的批准和提问、等待、取消、归档（`thread archive` / `tether_thread_archive`：只能归档自己派生且不在运行的子会话，跨节点由 hub 凭桥接来源节点核对 `parent`；`thread list` 默认不列已归档）。这些请求只发到智能体通道 `<root>/orch/s.sock` 上的 `POST /internal/orch/{method}`（`node/orch_http.go`，主通道和反向连接均不再挂载该路由），方法和消息定义在 `internal/orch`。ACP 沙箱仅挂载 `<root>/orch/`，`unsafeSubcommands` 把 `tether-node` 的 `serve|attach|stop|join|admin` 排除在会话级自动泛化之外。hub 的反向代理对外拒绝 `/nodes/{node}/internal/*`、`SystemService/Shutdown`、`SystemService/OpenControlBridge`、`SystemService/SyncRoster` 和 `SystemService/InstallBuild`（403）。
- **跨节点**：节点连上 hub 后，hub 打开一条 `SystemService.OpenControlBridge` 双向流。目标是其他节点的调用经这条流交给 hub，再由 hub 调用目标节点；目标节点暂时不在注册表时返回可重试的 `Unavailable`（不误判为永久消失）。节点按入口各保留一条控制桥（以 hello 的 `entry_id` 区分，同一入口重开只替换自己那条），出站调用按 hello 从新到旧依次尝试，某个入口返回 `Unavailable` 就换下一个。跨节点最多一跳（`MaxCrossNodeHops`），防止委派成环。
- **权限与隔离**：子会话的权限模式由 `ResolveDelegationMode`（`node/session/policy.go`）按优先级决定：显式 `--mode` > 节点设置里该智能体的委派默认模式 > 目标智能体的 `PostureAuto` / `PostureAutoEdit`（不会静默升级到 `PostureFullAuto`）> 目标默认模式，不再按父会话模式映射；节点设置里也可以指定委派时的默认模型。多个子会话并行改同一仓库时，可以各开一个 git worktree（`<repo>.worktrees/<branch>`）。
- **watch**：委派或跟进时带 `--watch`（先 `SendMessage` 拿到单调 `turn_seq`，再按 `armed_turn` 订阅），节点以按状态对账（level-triggered reconcile）的方式持续跟踪该轮直到结束（含自动排队的后续轮次），并支持 `thread unwatch` / `UnwatchSession` 主动退订。中途的批准/提问（`needs_input`，回调详情里直接带问题与选项 ID）和 15 分钟无进展（`stalled`，按会话进展时间判断，不再按墙钟硬超时）都只是中间通知，不消耗订阅，回答后无需重挂；仅在终态（`completed`/`failed`/`interrupted`）送达后删除订阅。watch 存在节点库里，超过 6 小时投递窗口或遇永久错误时标为 `undeliverable` 保留最近 50 条。
- **父时间线里的子代理**：`delegate.start` 成功后（本机和跨节点两条路径），节点往父会话当前轮写一条 `TOOL_KIND_TASK` 工具项（`SubagentDetail.node_id` / `session` 指向子会话、状态 COMPLETED），客户端据此把委派子会话和原生子代理画成同一种子代理行，实时状态读子会话本身；托管技能要求智能体在回复里用 `[任务名](tether-session://<node>/sessions/<id>)` 指代子会话，客户端渲染成带状态图标、点开浮层的链接。
- **交接（handoff）**：不调用 LLM，按确定的规则把会话已完成的轮次打包成不超过 16KB 的 `<handoff_context>`，在同一节点或另一节点上用另一个智能体开新会话（`OrchestrationService.HandoffSession`）。

### 5.6 多智能体讨论室

让多个智能体在同一工作区围绕同一议题进行多轮结构化讨论，同时复用会话层、事件流、watch 和客户端渲染。讨论怎么进行由模式决定：我们只提供一小组原语，模式用内嵌的 Starlark 脚本把它们组合起来，内置模式也是这样写的（issue #5，设计见 [discussion-modes.md](discussion-modes.md)）：

- **虚拟会话模型**：讨论室是一条 `agent = "discussion"` 的普通 `Session`（配置存在 `Session.discussion`）。它不进入驱动 `factories`、`ListAgents` 和 `Probe`，而是由 `node/session/discussion` 实现 `driver.Conn`、`driver.Steerer` 以及新增可选接口 `driver.WatchReceiver`（接收底层 `watchManager` 投递的参与者状态回调）。
- **模式 = 清单 + 脚本**：清单 `discussion-modes.json`（JSONC）只写元数据：标题、描述、角色（`label`、`prompt`、`canEdit`、`isChair`、人数上下限）、默认预算（`maxRounds` 必填）和脚本路径。用户级放 `<node-root>/discussion-modes.json`，仓库级放 `<workspace>/.tether/discussion-modes.json`，按 id 覆盖：仓库 > 用户 > 内置。内置 `committee`（圆桌会诊）、`oxford`（正反辩论）、`review`（方案评审）、`knockout`（方案淘汰赛：选手两两对决、裁判判胜负、胜者晋级，裁判没给出有效胜者时转问用户）和 `moderated`（主持人点名：主持人每步点一位成员发言，直到主持人宣布结束）用 `go:embed` 打包在 `discussion/modes/`。每次列模式、建讨论室时重读，每个条目单独校验（JSONC 语法、字段、Starlark 语法与 resolve、顶层 `def run(room)`，`load` 只允许内置辅助库），坏一个不影响其他，也不按来源限制能力。建讨论室时把清单条目和脚本源码冻结进 `DiscussionConfig.mode_snapshot`；旧房间在节点加载会话时按 `preset` 补上内置快照。
- **原语**：脚本定义 `run(room)`，可选 `finale(room)`。只读成员有 `topic`、`participants`、`chair`、`by_role()`、`entries`、`rounds`、`cost`、`elapsed`、`budget`、`steers`；动作有 `ask(who, prompt, see=, outputs=, parallel=, group=)`、`ask_user(question, options=)`、`say(text)`、`stage(name)`，显示用的有 `link(a, b, label=, kind=)`（`kind` 为 `link` 或 `advance`）和 `mark(entry, state)`（`winner`、`eliminated`、`highlight`）。`see` 决定每个参与者能看到哪些发言（`"none"`、`"new"`、`"all"`、条目列表或 `fn(participant)`），引擎按参与者记 `seen_entry_ids`，所以先藏后放的暗信息不会漏发。`outputs` 声明发言末尾要交的字段（文本、数字、布尔或枚举），引擎在 prompt 里提要求，并用 `ParseMeta` 的容错（全角冒号、代码块包裹、列表前缀、单独 `PASS`、中文键名）解析；解析不出的字段为 `None`，所以不会误触发提前收敛。辅助库 `@tether//discussion.star` 提供 `all_pass`、`converged`、`majority`、`count`、`can_stop`。
- **执行**：`Conn.loop()` 仍是全部状态的唯一 owner。每个 run 起一个脚本 goroutine，原语经 channel 投递给 loop 并阻塞等回复；`ask` 统一走 `Send → Watch(armed_turn)`，派发前冻结可见范围，同批并行发言互不可见（P1 仅支持同节点，经 `discussion.Backend` 抽象隔离，留给以后接跨节点 `controlBridge`）。每批结束后检查轮数、费用、墙钟预算，超限、`run` 返回或收到 `/summarize` 时，先取消 run 的 context 并 `thread.Cancel`，等脚本退出后在新线程里跑 `finale`（5 分钟宽限）；进入「停止中」状态后迟到的回答、回调和计时器都按状态丢弃。`ask_user` 在讨论室发一道提问，等待期间暂停墙钟。脚本报错带 Starlark 回溯冒泡到时间线；节点重启时进行中的 run 标为中断。插话随下一次 `ask` 送达，run 结束时没送出去的插话随 `TurnEnded.UnconsumedSteers` 交回会话排队。发言的旧字段照旧回填（`STANCE`/`CONFIDENCE`/`STATUS`），kind 自动推导：`finale` 里的为 SYNTHESIS，`see="none"` 的为 BLIND，其余为 CROSS_EXAMINE。
- **讨论树**：每个 run 在时间线开头有一条原地 upsert 的 `DiscussionGraph` item（`dgraph-<run id>`，`@` 单人定向不发）。节点端按执行轨迹建树：议题 → 阶段访问 → 分组（显式 `group` 或同阶段多次 `ask` 时才有，同名合并，默认名为「第 N 轮」）→ 发言和 `ask_user`；正在发言的人先占 `active` 节点，中断或失败当场标 `failed`。交叉边有 `reply`（按 `@` 推断，连到被提及者在本条可见范围内最近的一条）、`link`、`advance`。`layout.go` 算从左往右的整齐树（固定 200×56 方框、所有叶子对齐到同一列，右侧给外凸弧线留边距），每次变化整体重算；客户端只负责画：时间线里是阶段胶囊加「查看讨论树」的收起卡片，弹窗里 Web 用 SVG、安卓用 Compose Canvas 画全图，支持平移缩放，点发言节点跳回时间线条目，点「子会话」打开参与者会话。`--dry-run` 末尾用同一棵树打出 ASCII 版；建房页通过 `PreviewDiscussion` RPC 复用 `DryRunConfig`（固定种子、清空 `item_id`/`session`）返回流程示意树。
- **编辑入口**：建房页负责发现和启动，IDE 负责编辑和验证（设计见 [discussion-modes-editing.md](discussion-modes-editing.md)）。模式网格末尾有「新建自定义模式」卡片（「让智能体帮我写」或「手动从模板创建」），每张卡片的「⋯」菜单提供「自定义此模式」（`CreateDiscussionMode` 的 `override`：在仓库 `.tether/` 写同 id 覆盖版，`overrides_builtin` 时角标显示「已自定义」）、「基于此新建模式」、「在 IDE 中编辑」、「恢复默认」/「删除模式」（`DeleteDiscussionMode`）。节点用 hujson Patch 追加或删除清单条目，保留注释和格式，脚本写到 `.tether/modes/<id>.star`，空白骨架是内置的 `modes/skeleton.star`。IDE 路由支持 `?file=&mode=&line=`；编辑器打开仓库清单或其引用的 `.star` 时，面包屑下方的模式预览条在打开和每次保存后重跑 `ListDiscussionModes` 与 `PreviewDiscussion`，显示阶段链或错误原文（可点击跳行），并提供「查看流程图」和「去建房试用 ↗」（新建会话页 `?kind=discussion&mode=`）。第一期只编辑仓库级模式；安卓只提供「让智能体修改此模式」。
- **只读与可写角色**：默认只读，只读参与者建成 `Session.read_only` 的子会话，`ResolveDiscussionMode` 优先选真只读模式（Codex `read-only` 沙箱、OpenCode `plan`），没有就选逐项询问模式（Claude `default`、Antigravity `default`），不开计划模式；Claude 另加 `--disallowedTools Edit,Write,NotebookEdit`。`canEdit` 角色的子会话不设只读，模式取参与者指定的或智能体默认的，批准照常冒泡。
- **只读会话的审批由节点代答**：`read_only` 会话的待批准项在 session 层同步处理，不翻 `Attention`、不打扰用户：读、搜索、抓取类工具和 `internal/shellro` 判定为只读的 shell 命令（引号感知切段，白名单程序加危险参数黑名单，拒绝重定向、命令替换、越沙箱）选「允许一次」；编辑、写类命令、未知工具和计划确认自动拒绝并附说明；只有提问透传给用户。自动拒绝按轮次计数，讨论室在该参与者交卷时发一条轻提示。`read_only` 会话不能切到可写或自动放行模式；讨论室参与者和 `read_only` 会话不能经编排接口委派、监听或控制其他会话（`delegate`、`discuss start|post|stop`、`thread send|answer|cancel|archive|watch` 返回 PermissionDenied）。
- **批准冒泡与插话**：参与者触发批准或提问时，讨论室收到 `needs_input` 回调并在自身时间线发出一条代理 `Prompt`；用户在讨论室回答会转发回子会话，若用户直接在子会话回答，代理 `Prompt` 自动作废。讨论进行中支持随时插话（`SendMessage` + `SEND_MODE_STEER`，支持 `@参与者` 仅唤醒被提及成员）或发送 `/summarize` 立即跳转主席总结。
- **边界约束**：讨论室跳过 `RewriteDelegationMentions`（包含投喂给参与者的 `<discussion_context>` 提示）；讨论室自身轮次不写 `usage_records`（避免与参与者子会话重复计费，仅实时聚合费用与 token 用于展示与预算上限）；`ExtractTurns` 识别 `DiscussionEntry` 以支持向编码智能体 handoff；明确拒绝 `ForkSession`、`RewindSession`、原生终端以及 `UpdateSession` 修改 `model`/`mode`/`plan`/`options`；删除讨论室时默认归档参与者子会话而不硬删。
- **编排入口**：除 Web/Android 直接调 `CreateSession` 外，还经 `/internal/orch/discuss.{start,post,read,stop}`、CLI（`tether-node discuss start|post|read|stop`）与 MCP（`tether_discuss_{start,post,read,stop}`）开放给其他智能体调用（`start` 和 `post` 支持 `--watch`），并在托管技能 `tether-delegation` 中附带用法说明。`tether-node discuss modes` 在本地运行、不需要会话 token：列出模式；`--check` 静态校验用户级和当前目录的清单与脚本；`--dump <id>` 打印清单条目和脚本；`--dry-run <id>` 用真实引擎配假参与者跑完整个脚本，按 `outputs` 随机作答，打出阶段轨迹、每人看到的条目和结束原因，不花 token；`--guide` 打印写法说明。写法说明随二进制按需读取，不进托管技能。

### 5.7 插件

插件是节点上的一个目录（`<node-root>/plugins/<id>/`，开发时可用 `TETHER_PLUGIN_DIRS` 追加目录），由 `plugin.json` 描述，`node/plugins.go` 每次列插件、改设置时重读。启用与设置值存在 `NodeSettings.plugins`，hub 的 `FleetConfig.plugin_defaults` 给出全局默认，节点设置覆盖它。插件可以提供三样东西，任意组合：

- **MCP 与技能**：`mcp` 声明的 stdio 服务器加进新会话智能体的 MCP 配置，`skill` 写进 `~/.claude/skills/<id>` 和 `~/.agents/skills/<id>`。它们只在智能体调用时才运行，只能给智能体加工具。
- **服务（service）**：`service` 声明一个进程，插件启用且必填设置齐全时由节点启动、退出后按 1 秒起、最长 1 分钟的退避重启（运行满 1 分钟后退避复位），停用或设置变化时先吊销 token 再 SIGTERM（Windows 上直接结束），5 秒后强杀（`node/plugin_host.go`）。设置值按各自的 `env` 传入；另有 `TETHER_PLUGIN_SOCKET`、`TETHER_PLUGIN_TOKEN`、`TETHER_PLUGIN_ID`、`TETHER_PLUGIN_DATA`（`<node-root>/plugin-data/<id>`，也是工作目录）。进程的输出逐行写进节点日志。`ListPlugins` 返回 `service_state`（STOPPED、RUNNING、FAILED）和 `service_error`，设置页据此显示。
- **权限（permissions）**：服务经第三个 unix socket `<root>/run/plugins.sock`（0600，与 `node.sock` 同目录）调用节点 API（`tether.node.v1`，h2c 上的 Connect），每个请求带 `X-Tether-Plugin-Token`。token 每次启动随机生成，只在进程活着时有效。`permissions` 列出允许的过程，写成 `Service`（整个服务）或 `Service/Method`，解析时按 protobuf 描述符校验，写错或写了禁用过程的插件带 `error`、不会运行。hub 对外拒绝的 `SystemService/Shutdown`、`OpenControlBridge`、`SyncRoster`、`InstallBuild` 对插件也一律拒绝；`/raw`、`/attachments`、`/internal/*` 不对插件开放。插件请求不带 owner 身份。

服务能订阅 `EventService.Watch` 的全部事件，也能调用声明过的任何 RPC，所以插件能改变的行为不限于给智能体加工具；它看到的状态和客户端相同，变更也走同一套 RPC，状态的 owner 仍是节点。Go 写的服务用 `server/plugin` 包：`plugin.Connect()` 返回带 token 的 Connect 客户端，不依赖 `node` 包。第一期没有同步钩子（插件在节点动作之前拦截或改写，例如审批策略），也不能往客户端加界面；以后加钩子时沿用同一个 socket 和 `permissions`。

**用量上限与自动续跑**：驱动把账号用量上限导致的失败报成 `driver.UsageLimitError{Reset}`。Claude 驱动看本轮的 `rate_limit_event` 里有没有 `status: "rejected"`（`resetsAt` 取最晚的一个），Codex 驱动看错误的 `codexErrorInfo: "usageLimitExceeded"`，重置时间取最近一次 `account/rateLimits/updated` 里用满（100%）窗口中最晚的 `resetsAt`。会话收到后在 `Session.usage_limit` 记下 `reset_time`，只在 `SESSION_STATE_FAILED` 期间存在，下一轮开始即清除；客户端在输入框上方显示「已达用量上限 · N 后重置」。`plugins/auto-resume` 是第一个服务插件：权限只有 `EventService/Watch`、`SessionService/ListSessions`、`SessionService/SendMessage`；它在每次连上事件流（hello 之后）先 `ListSessions` 对账，再跟踪 `SessionChanged`，到 `reset_time` 加上设定的延迟时给会话发一条消息（默认「Continue where you left off.」）。不知道重置时间，或续跑后又撞上限时，至少隔 `retry_minutes` 再试（设 0 则不再试），避免过期的重置时间造成循环。它的状态全部从会话推出，不需要自己持久化，节点重启后照常续跑。

## 6. 多机管理（SSH 引导）

新增机器的流程：

1. `ListSshHosts` 解析 `~/.ssh/config`，用户选择或填写一个 host。Windows 机器上节点运行在它的 WSL 分发里，这时还要填分发名（`AddNode.wsl_distro`）；hub 在 Windows 上时，只填分发名就是 hub 这台机器的分发。
2. 每一步都只执行一个程序加几个参数，不跑 shell 脚本，由 `RemoteDialer` 按节点的位置包一层：
   - ssh：`ssh <host> <argv>`，参数按 POSIX shell 加引号；
   - 本机 WSL：`wsl.exe -d <distro> --exec <argv>`（带 `WSL_UTF8=1`，wsl.exe 自己的报错才是 UTF-8）；
   - 经 ssh 的 WSL：`ssh <host> wsl.exe -d <distro> --exec <argv>`。Windows 上 OpenSSH 先把命令行交给默认 shell（通常是 cmd.exe）再由 wsl.exe 解析，不存在对两者都成立的引号写法，所以每个词只能用字母、数字和 `._/=-`；分发名在 `AddNode` 处按同样的字符集校验。
3. 探测（30 秒超时）：`uname -sm` 得到 os/arch，选出对应的 `tether-node` 并算出构建指纹。WSL 分发里再用 `printenv HOME` 取家目录，把 `--remote-dir` 变成绝对路径：wsl.exe 前面的 shell 可能把 `--cd ~` 的 `~` 展开成 Windows 的家目录。然后用 `test -x` 看 `<remote-dir>/bin/<build>/tether-node` 装了没有（退出码 1 表示没装）。
4. 安装（缺这个构建时，5 分钟超时）：
   1. `mkdir -p`，再用 `dd of=….partial bs=65536` 从 stdin 流式上传（块大小写纯数字，macOS 的 BSD dd 不认 `1M`），不依赖 SFTP。
   2. `chmod 700`，用 `sha256sum`（macOS 是 `shasum -a 256`）校验。
   3. 原子 `mv` 到位。
   4. 旧构建由节点自己回收：守护进程启动时，若程序所在目录名正是自己的构建号，就删掉同级的其他构建目录，只留最新的一个以便回滚（D6）。Windows 上正在运行的程序删不掉，留到下次。
5. 连接：`<remote-dir>/bin/<build>/tether-node attach --root <remote-dir>/node`（同样按上面的方式包一层），在它的 stdio 上跑 h2c，然后：
   1. `SystemService.GetInfo` 取守护进程的构建指纹，不一致就按第 7 步替换。
   2. 订阅 `EventService.Watch`（从当前开始），用来判断在线和在 turn 结束时触发第 7 步的替换。客户端的事件由各自的 `Watch` 另开节点流转发（§7）。
   3. 打开控制桥 `SystemService.OpenControlBridge`（§5.5）。
6. 监督：断线后指数退避重连（1 秒起，最长 30 秒，连接稳定一段时间后重置），状态（connecting、online、offline）作为 `node` 事件推给客户端；替换构建时以 connecting 状态显示"更新节点程序"。
7. 升级：hub 带的构建变化后，在连接时安装新版 node。该 node 没有运行中的 turn 时让守护进程退出，由新版 `attach` 拉起；有就先沿用旧的（`pending_build`，客户端显示「待更新」），等最后一个运行中的 turn 结束时再换。结构化会话按 D7 恢复，终端在有 tmux 时不受影响。

**Windows 机器**：经 ssh 的探测失败（cmd.exe 和 PowerShell 不认识 `uname`，比如中文系统的 cmd.exe 用 GBK 回答"'uname' 不是内部或外部命令"；Git Bash 回答 `MINGW64_NT`），或 WSL 节点安装失败时，hub 再执行一次 `powershell -NoProfile -NonInteractive -EncodedCommand <UTF-16LE 的 base64>`。脚本把输出设成 UTF-8，打出带标记的几行：架构、`HKLM\SOFTWARE\OpenSSH` 的 `DefaultShell`、注册表 `HKCU\…\Lxss` 里的 WSL 分发（读注册表不会启动分发，也没有 `wsl --list` 的 UTF-16 输出，Docker Desktop 的分发不列）。只在失败后探测，正常连接不多启动一次 PowerShell；ssh 以 255 退出（根本没连上）的普通 ssh 节点不再探测，免得离线机器每次重连多等一轮超时。然后：

- 填了分发：分发不存在时列出可用的分发，否则报原来的错误。
- 没填分发：节点直接运行在 Windows 上（`hub/nodes/windows.go`）。
  1. 默认 shell 必须是 cmd.exe、Windows PowerShell 或 PowerShell 7。CI 实测这三种下 4 MiB 随机二进制 stdio 原样往返；Git Bash 之类会按自己的规则拆命令行，明确报错。
  2. 按架构（AMD64、ARM64）选 `tether-node_windows_<arch>.exe`，用 PowerShell 的 `Test-Path` 看装了没有。
  3. 安装走 SFTP（`sftp -b -`）：`-mkdir` 各级目录，`put` 到 `.partial`，再 `rename`。Windows 没有 dd 这样把 stdin 写进文件的程序，SSH 通道本身保证完整，所以不再算 sha256。sftp 子系统没开时明确报错。sftp-server 的路径相对家目录，绝对路径写作 `/C:/…`；`--remote-dir` 只能用字母、数字和 `._-`，可以带盘符。
  4. 连接：`.\.tether\bin\<build>\tether-node.exe attach --root .\.tether\node`（绝对路径则是 `C:\…`）。必须带 `.\`：PowerShell 不按裸相对名运行程序，还会把 `.tether` 读成数字；必须用反斜杠：cmd.exe 把命令名里的 `/` 当开关。
  5. Win32-OpenSSH 把每个会话放进 `KILL_ON_JOB_CLOSE | BREAKAWAY_OK`（`0x2800`）的作业对象，会话一结束其中的进程全被杀掉。`attach` 拉起守护进程时用 `CREATE_BREAKAWAY_FROM_JOB` 脱离（`sysproc.SetDetached`）；只有所在作业会在关闭时杀进程才脱离，不允许脱离就明确报错。GitHub Actions 的 step 也在作业里，但限制位是 0，不杀进程也不许脱离，所以不用脱离。
  6. 连上后，连接监督协程在内存里记住这是台 Windows 机器，重连直接走这条路，不再先问 `uname`；拨号失败就忘掉，下次重新探测。

**Windows 上的节点运行时**：

- 每个智能体进程和 hub 拉起的 ssh、`attach` 都由 `sysproc.Start` 放进自己的作业对象：先挂起启动，进了作业再恢复，它启动的进程逃不出去；结束或进程退出后关闭作业，留下的子进程一并结束。作业允许脱离（和 Win32-OpenSSH 一样），只有明确要求脱离的进程（守护进程）能离开。
- 批处理文件（npm 装的 `claude.cmd` 之类）由 Windows 经 cmd.exe 运行，参数会被 cmd.exe 再解析一遍（BatBadBut）：任何位置的 `%`、换行，或引号外的 `& | < > ^` 都拒绝，并提示安装原生 .exe。
- 终端跑在 ConPTY 伪控制台上（`node/terminal/pty_windows.go`、`shells_windows.go`），`ListShells` 探测可用的 PowerShell 7（`pwsh`）、Windows PowerShell、Command Prompt（`%ComSpec%`）、Git Bash（注入 `CHERE_INVOKING=1` 保留工作目录）以及注册表 `Lxss` 中的非 Docker Desktop WSL 分发，默认按 pwsh → powershell → cmd 顺序选取。伪控制台的输出要等控制台关闭才结束，所以程序退出时关闭它；挂断就是关闭控制台，关了还不退出的程序过一段宽限期后连同作业一起结束。
- 健康数据来自 `GetSystemTimes`、`GlobalMemoryStatusEx`、`GetDiskFreeSpaceEx`；Windows 没有平均负载。

**已知限制**：

- Win32-OpenSSH 用公钥登录时是 S4U 登录，没有密码，DPAPI 和凭据管理器不可用。原生 Windows 节点的会话里，`git push` 走 Git Credential Manager、`gh` 读 token 会失败。Claude Code 和 Codex 的凭据是文件，不受影响。
- Windows 上没有 tmux，终端不会跨守护进程重启保留。
- 守护进程的 unix socket 在 `--root` 下，路径要短于 108 字节（Windows 的 AF_UNIX 限制）。

**WSL 的 PATH**：WSL 给程序继承的 PATH 里带着 Windows 的目录（`/mnt/c/...`），排在登录 shell 加的目录（nvm、`~/.local/bin`）前面，Windows 上装的同名 npm shim 会抢先。节点在 WSL 里（有 `WSL_DISTRO_NAME`，或内核版本带 microsoft/WSL）时，合并完 PATH 后把 `/mnt/<盘符>` 下的目录挪到最后；其他系统仍是继承的 PATH 优先。

hub 发布包和桌面安装包内附带 `tether-node` 的 linux-amd64、linux-arm64、darwin-amd64、darwin-arm64、windows-amd64、windows-arm64 六个产物（Windows 的带 `.exe`）（§4.6）。

### 6.1 主动注册与反向连接

除由 hub 主动经 SSH/WSL 连接外，NAT 后或未开 sshd 的机器可以主动出站连接 hub（不引入独立中继；要求节点能访问 hub 的 HTTPS 入口、Cloudflare Tunnel、Tailscale Serve 或局域网地址）：

- **传输与内层双向 TLS**：标准 WebSocket（`github.com/coder/websocket`），通过 `websocket.NetConn` 在 WebSocket 二进制帧内再跑一层**钉住公钥的双向 TLS 1.3**（ALPN `tether-node-h2`，两端均用各自的长期 P-256 身份密钥生成临时自签证书，并在 `VerifyPeerCertificate` 中对对端 SPKI DER 做常量时间比对），其上再承载既有 h2c 双向流，不引入 yamux。即使局域网使用 `--allow-insecure-http` 或外层 TLS 经反向代理/隧道终结，通道本身仍受端到端加密和双向身份绑定保护。两端均设置 `SetReadLimit(-1)`，且 `NetConn` 的 context 生命周期与连接绑定。保活由 hub 侧 `http2.Transport` 既有的 `ReadIdleTimeout`（10 秒）/ `PingTimeout`（5 秒）加上节点侧每 30 秒一次 `ws.Ping`（10 秒超时）共同保证，可穿透 Cloudflare 约 100 秒的空闲断开。
- **身份隔离与代理剥离**：
  - 新增公开服务 `NodeEnrollmentService`（限制单次请求体 ≤ 8 KiB），节点永远拿不到 `store.Device` 的登录 token，也无法调用 `DeviceService`、`NodeService` 或其他 `/nodes/*` 路径；它只能凭自己的 P-256 节点密钥接成单个 `Node` 的后端。审批接口 `ListNodeEnrollments` / `DecideNodeEnrollment` 归属 `NodeService` 并同步挂到 `admin.sock`，因此 Web、安卓和 `tether-hub approve <code>` 均可批准节点。
  - hub 反向代理 `/nodes/<id>/*` 到任何节点（含本机、SSH、反向节点）前一律剥离 `Authorization` 与 `Cookie` 请求头，响应端一律移除 `Set-Cookie` 和 `X-Tether-Token` 并强制设置 `X-Content-Type-Options: nosniff`、`Content-Security-Policy: sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'`、`Cross-Origin-Resource-Policy: same-origin`，防止被攻陷的节点窃取设备 token 或在 hub 同源下注入脚本。
- **交互式注册（`tether-node join <url>`）**：
  1. 在 `<root>/node_key.pem`（0600，原子写并 fsync 文件与父目录）生成或读取 P-256 节点密钥。默认仅允许 `https://`（loopback 地址 `localhost`/`127.0.0.1`/`::1` 例外）；局域网明文 HTTP 必须显式传 `--allow-insecure-http`。若本地已有 `entries.json`（旧版的 `hub.json` 先迁移过去），按钉住的名册根严格校验（不允许静默切换 hub，读取损坏文件直接报错）。
  2. 调用 `StartNodeEnrollment`，响应携带 hub 用自身身份密钥签发的 `tether-hello-v1` 证明；节点校验并钉住 hub 公钥，首次连接打印 hub 指纹。
  3. 节点用自身私钥签名绑定 hub 公钥的 `tether-node-enroll-v2\n{enrollment}\n{b64(challenge)}\n{sha256(hub_spki)}` 调用 `FinishNodeEnrollment`（若同一公钥已注册为活跃反向节点，则幂等直接返回原 `node_id`；重复提交已证明的注册直接幂等返回，不重复广播事件）。
  4. 终端显示 6 位验证码和机器信息。为防跨页面误点与钓鱼审批，公开 `ListNodeEnrollments` 和 `NodeEnrollmentsChanged` 事件流不携带 6 位码（仅本机 `admin.sock` 保留供 `tether-hub pairings` 查看）；你在 Web/安卓审批卡片中**手动输入节点终端的 6 位码**或在本机运行 `tether-hub approve <code>` 批准（连续输错 5 次自动作废）。节点通过 `AwaitNodeEnrollment` 长轮询拿到 `node_id`，以 0600 权限原子写入 `<root>/entries.json`：`root` 是该 hub 的公钥，`bootstrap` 记下 origin、hub 公钥和 `node_id`（名册同步下来之前，节点用这个 ID 连接）。
  5. 限速与防滥用：待审批槽位（最多 5 个）和全局注册速率（20 次 / 10 分钟）仅统计已证明的注册，未证明请求单独限制（内存上限 64、单 IP 10 次 / 10 分钟），防止单方刷 `StartNodeEnrollment` 耗尽配额；6 位码在设备配对与节点注册间互斥去重。
- **连接握手与重连（`tether-node serve`）**：
  1. `serve` 启动时若只有旧的 `<root>/hub.json`，先迁移成 `entries.json` 再删掉它。之后按名册里全部有效、`origin` 非空的入口各起一个反向连接器（还没有名册时只连 `bootstrap`），名册变化时启停相应的连接器；某个入口的控制桥正经属主通道连着本节点时（hello 的 `entry_key` 等于它的公钥），暂停对它的反向连接器，那条控制桥断开后恢复（`--connect` 保留为无效果的已废弃参数，兼容已有服务单元；经 `attach` 拉起的守护进程同样会恢复反向连接）。节点使用守护进程启动时生成或读取的 `<root>/node_key.pem`（所有节点都有节点密钥）并调用 `StartNodeConnect{node_id, client_nonce}`（单节点最多 8 个、全局最多 1024 个未消费 challenge，单 IP 每分钟最多 60 次）；hub 为该节点签发一次性 32 字节 challenge（30 秒有效，并记录当前节点 SPKI）并用 hub 身份密钥签名 `tether-connect-hub-v1\n{connect_id}\n{b64(client_nonce)}\n{b64(challenge)}`。
  2. 节点先用目标入口的公钥验签（不匹配直接拒绝连接），再以节点私钥签名绑定 hub 公钥的 `tether-connect-node-v2\n{node_id}\n{connect_id}\n{b64(challenge)}\n{sha256(hub_spki)}`，携带 `X-Tether-Connect-Id` 与 `X-Tether-Node-Signature` 请求 `GET /nodes-connect`。
  3. hub 在 WebSocket `Upgrade` 之前原子消费 challenge、校验数据库中的节点仍存在且公钥与签发 challenge 时一致，并验签：缺失/畸形头返回 `400`，challenge 未知/过期（如 hub 重启或慢网超时）返回可重试的 `409 Conflict`，数据库错误返回 `500`，节点已删除或类型/公钥不匹配返回 `403` 并附带 `X-Tether-Revoked: 1`；**签名无效仅返回 `403`（不带 `X-Tether-Revoked`）**，避免时钟、代理改写或 bug 误触发永久停连。Upgrade 完成后再执行内层双向 TLS 1.3 握手（15 秒超时），通过后接入该节点的 `ReverseDialer`。
  4. 节点侧在 `DISCONNECTED`、`HANDSHAKING`、`CONNECTED` 间切换，断线按 1 秒到 30 秒指数退避加 ±25% 抖动重连，稳定在线 60 秒后重置退避；**仅**在 `StartNodeConnect` 返回 `NOT_FOUND` 或 `/nodes-connect` 返回 `403` 且携带 `X-Tether-Revoked: 1` 时进入 `REVOKED`，只对这个入口退避 5 分钟再试，不再永久停止（普通 WAF 403、签名错误 403、代理 401、409、5xx 均按瞬态错误退避重试）；名册把本节点移除时停止全部反向连接器，守护进程继续服务本机 socket。
- **hub 侧监督与限制**：
  - `ReverseDialer` 无连接时保持 `OFFLINE`（不显示“连接中”），仅在新连接到达后的握手阶段短暂显示“握手中”；新连接到达时立即关闭旧连接，防止两条 h2c 并发抢占节点上同一个入口的控制桥。
  - 移除节点时先取消节点监控循环再关闭当前 WebSocket，并清空未消费的 connect challenge；分配新节点 ID 时同时检查内存注册表与数据库避免碰撞。发现反向节点构建与 hub 不同时，按同一套只升不降规则自动更新：有进行中的对话时在 `Node.pending_build` 里记下目标构建，等空闲后由入口经 `SystemService.InstallBuild` 推送新程序，节点校验落盘并原地重启（见 §14）。
  - hub 所在本机仍固定使用 `LocalDialer`，拒绝将本机同一 `--root` 再次 `join` 到本机 hub（避免双连接争抢 `node.sock`）。
- **安全与委派信任边界**：**批准一个节点，就等于信任它能通过跨节点委派编排其他节点**（跨节点控制桥的 `MaxCrossNodeHops=1` 防成环，不阻止已批准节点向本机或其他节点发起一跳委派）。Web 和安卓审批卡片与本节均明确提示此边界。第二期预留预授权 join key 与一键安装脚本，第三期预留 `supervise`。

## 7. 事件与同步

- **游标**：一个事件日志里的位置，`{boot, seq}`。`boot` 是进程每次启动随机生成的标识，`seq` 是最后应用的事件的序号。`boot` 对不上（进程重启过）或者 `seq` 之后的事件已经出了回放窗口，就续不上。`seq` 起点取进程启动时的微秒时间戳（ccd 的做法，hub 和 node 都这样）。
- **node**：每个会话由 actor 产生事件，带会话内 `rev`，流式文本按 50 ms 合批（见 D4）。node 级别还有一个 `node_seq`，配一个本地回放窗口（1 小时、16 MiB）。`Watch{since, boot}` 的第一条是 `hello{resumed, boot}`，它的 `seq` 和 `boot` 就是调用方之后的游标。
- **hub（入口）**：
  - 回放缓冲只装入口自己的事件：节点状态和移除（`node`、`node_removed`）、配对、注册请求，窗口 1 小时、4 MiB。节点事件不进这个缓冲，hub 也不给它们分配 `seq`。
  - hub 对每个节点开一条常驻的 `Watch`（从当前开始），只用来判断在线和在 turn 结束时触发构建替换，不转发。
  - 客户端调用 `Watch{entry, nodes}`：`entry` 是入口事件的游标，`nodes` 按节点资源名（`nodes/<id>`）给出每个节点的游标。hub 先按 `entry` 发入口的 `hello{resumed, boot}` 和回放；再为每个在线节点开一条节点 `Watch`，从该节点的游标续，收到的事件（包括节点自己的 `hello`）包成 `node_event` 转发，外层 `seq` 为 0。这条 `Watch` 自己记着每个节点转发到哪里：节点流断了而节点还在线就接着续，节点重新上线时从记下的位置续，节点被移除就停掉并忘掉它的游标。各节点的事件各自有序，节点之间不排全序。
  - 没有事件时 hub 每 10 秒发一次 `heartbeat`，`seq` 为 0，客户端只用它判断连接是否还活着。
- **客户端**（Web 的 `state/sync.ts`、安卓的 `state/Store`）：在内存里记入口游标和每个节点的游标，重连时原样带上，随本地状态一起清空。每应用一个事件就把对应的游标往前挪，心跳不挪。入口续不上时只重拉入口状态（节点列表、配对、注册请求）；某个节点续不上，或者上次重拉它失败了，就重拉这个节点，重拉只取正在显示的时间线的最后几轮；节点续上了就只补拉正在显示却缺了的时间线。所以 hub 重启或换一个入口后，节点事件照样续上，只有入口状态重拉；浏览器或手机休眠一小时以内回来，只要节点的事件没超过它的回放窗口，也能续上。
- **任意端操作，全端同步**：消息发送、排队消息、权限应答都以 node 上的状态为准，经事件流广播。一个设备上的批准会让其他设备上的同一张卡片消失。
- **审阅**：节点在带 `FileChange` 的工具条目完成后（同一目录 300 毫秒内合并）、一轮结束、`WriteFile`、接受/拒绝/设基线/重建基线、节点自己执行的 git 操作之后检查工作区目录，待审阅列表变了就发 `ReviewChanged`（只带计数和 `rev`）；客户端只为正在显示的工作区用 `GetReview` 取完整列表。安卓端忽略这个事件。
- **大负载**：附件和图片不进事件，经节点的 `/attachments`、`/raw`、`/media` 端点另行拉取。长工具输出目前仍完整放在 item 里，按引用拉取还没做；长会话靠只加载最后几轮来减轻首次打开的负担（§4.4）。

## 8. 授权

| 环节 | 设计 |
|---|---|
| hub 身份 | P-256 密钥，存在 `<data>/identity.pem`（PKCS#8，0600）。`instanceId = sha256(spki)` 的前 16 个十六进制位。hub 通过 `Hello` 签发 `tether-hello-v1\n{base64url nonce}\n{ts}` 证明自身身份；安卓和桌面端在配对时验签并钉住公钥，此后第一次向每个入口发送票据前都先验它的 `Hello`（公钥对得上、时钟相差不超过 5 分钟）；浏览器依赖 HTTPS 同源，不做这一步（见 [decentralization-spec.md](decentralization-spec.md) S11） |
| 配对 | `StartPairing{title, passkey 或 device_key}` 返回配对 id、6 位码和证明要求（passkey 的创建参数，或设备密钥要签的 challenge）；`FinishPairing` 交上证明；你在已登录设备的批准卡片或 hub 上的 `tether-hub approve <code>` 核对码后批准；客户端用 `AwaitPairing` 长轮询（每次最多 25 秒），批准后直接拿到会话票据。只有交过证明的配对能被批准。设备在取走登录的那一刻才签进名册，批准了却没取走的配对不留痕迹。限制：3 分钟有效，同时最多 3 个待处理，10 分钟内最多发起 10 次 |
| 首台设备 | 和其他设备一样配对，由你在 hub 所在机器上运行 `tether-hub approve <code>` 批准。hub 日志会打印待批准的码和这条命令。不设免审批的引导码 |
| 浏览器 | WebAuthn passkey，要求 user verification 和 resident key，由平台认证器完成指纹、Touch ID、Windows Hello 验证。每个 passkey 单独算一台设备，user handle 就是设备 id，登录用可发现凭据，不需要先输入用户名。名册里保存批准时的凭据，登录后不再写回签名计数。rpId 取 origin 的主机名；允许的 origin 由 `--origin` 配置，默认只有 `http://localhost:<port>`。IP 地址不能做 rpId，所以本机要用 localhost 打开 |
| 安卓 | Keystore secp256r1 密钥，`setUserAuthenticationParameters(0, BIOMETRIC_STRONG or DEVICE_CREDENTIAL)`，每次登录签名都走 BiometricPrompt 的 CryptoObject。配对签 `tether-pair-v1\n{pairing}\n{base64url challenge}`，登录签 `tether-login-v1\n{login}\n{base64url challenge}` |
| 桌面端 | 同样用设备密钥：P-256 密钥存在应用数据目录的 `device_key.pem`，签名格式与安卓相同，没有生物识别。standalone 模式下由桌面端直接经进程内管理 handler 批准自己的配对（§4.6） |
| 会话票据 | 入口用 `identity.pem` 签发的 `tether.roster.v1.Ticket`（设备 ID、签发入口的公钥、签发与过期时间、16 字节随机 ID），字符串形式 `tt1.<body>.<sig>`，放在 `SignIn.token` 里，30 天有效。每个请求都验签，并要求签发入口和设备都在当前名册里、没过期、没在本入口注销过，所以同一名册下任何入口签发的票据都通用。签发超过 24 小时的票据由本入口换发一张，放在响应头 `X-Tether-Token` 里，请求带 cookie 时同时 `Set-Cookie`；事件流和终端 WS 在建立时续期。`Logout` 把票据 ID 记进本入口的 `ticket_logouts`（启动时清掉过期的），只在本入口生效。用 `Authorization: Bearer` 或 `HttpOnly; SameSite=Strict` cookie 携带；登录和配对的响应会设置 cookie，安卓忽略它（[decentralization-spec.md](decentralization-spec.md) S10） |
| 旧 token | P1c 之前签发的 32 字节随机数，库里只存其 sha256，30 天滑动续期，最多每小时续一次。兼容分支仍在（`hub/auth/auth.go`），每次请求都在 `X-Tether-Token` 里换发一张票据，待后续清理 |
| 吊销 | 吊销设备时签一条名册移除条；设备一从名册消失（本入口移除的，或从节点同步来的），它的票据在所有入口都校验不过，本入口删除它的旧 token，并取消它所有进行中的请求，事件流和终端 WS 立即断开 |
| 设备类型 | `passkey`、`device key`。管理身份不是设备，而是能打开管理 socket 的本机用户。反向注册的节点在名册里是节点成员而不是设备，永远拿不到设备 token，只能凭 P-256 节点密钥经 `NodeEnrollmentService` 和 `/nodes-connect` 接成单个 `Node` 的后端（§6.1） |
| 公开路径 | 只有 `AuthService`、`NodeEnrollmentService`、`EntryService`、`GET /nodes-connect` 和 Web 静态资源不需要设备登录；其余 hub API 和 `/nodes/` 下的节点 API 都要（代理到节点前一律剥离 `Authorization` 与 `Cookie`）。其中 `EntryService` 校验入口在名册中的 P-256 签名（§14），`/nodes-connect` 在 WebSocket Upgrade 前完成单次 challenge 消费与节点 P-256 验签，Upgrade 后再做钉住公钥的双向 TLS 1.3。来源 IP 提取仅当 TCP 对端为 loopback（本机反代/隧道）时信任 `X-Forwarded-For` 最右侧合法 IP，直连非 loopback 时一律忽略所有转发头；且来源 IP 仅用于显示与限速，不参与任何授权判断 |

远程访问：hub 仍只监听 `127.0.0.1:47900`，由 Cloudflare Tunnel、Tailscale Serve 或反向代理提供 HTTPS，并在启动 hub 时加上对外地址，例如 `tether-hub --origin https://code.example.com`。

## 9. 仓库布局

```
tether/
├─ proto/                       buf 模块：tether/hub/v1、tether/node/v1、tether/roster/v1
├─ server/                      Go module：github.com/kheesu/tether/server
│  ├─ cmd/tether-hub/             hub 与管理子命令（approve/deny/devices/revoke/backup/restore；-tags embedweb 时内嵌 Web）
│  ├─ cmd/tether-node/        节点守护进程（serve / attach / join / stop / admin）与委派 CLI（nodes / delegate / thread / discuss / mcp）
│  ├─ hub/                      hub.go · enrollment.go · backup.go · orch.go · usage.go · auth · nodes · sshx · store · webui · testdata（假 CLI）
│  ├─ node/                     守护进程与各服务 · join / connect / admin_cli · session（含 discussion 引擎）· driver/{claude,codex,acp,rpc,proc,diff,elicitation} · terminal · browser · ports · review · files · git · store
│  ├─ internal/                 nodeauth（共享加密/内层 mTLS/原子写）· roster · shellro · orch（委派消息）· eventlog · pricing · buildid · ids · sysproc · version
│  └─ gen/                      buf 生成的 Go 代码
├─ web/                         fork 自 t3code v0.0.22 的 apps/web（保留历史），构建到 server/hub/webui/dist
├─ packages/proto-ts/           buf 生成的 TS 代码
├─ android/                     Kotlin + Compose
├─ desktop-go/                  MyGo 桌面端
├─ deploy/                      launchd 与 systemd 用户级常驻服务模板及反代指南
├─ docs/
└─ references/                  参考仓库（已 gitignore）
```

## 10. 删减时保留的接口

| 扩展点 | 现有实现 | 预留 |
|---|---|---|
| `driver.Driver`，以及 `Conn` 的可选能力接口 | claude、codex、acp | cursor、opencode 专用驱动、pi、observe |
| `nodes.Dialer`（node 连接） | local（本机 `attach`）、remote（ssh、WSL、ssh 加 WSL、ssh 到原生 Windows）、reverse（出站 WebSocket） | relay、tailscale |
| 登录方式 | passkey、设备密钥、管理 socket（还没抽成接口） | oidc、agent 设备 |
| 通知 | 由事件流里的会话状态和未决 item 推出：Web 和桌面端的系统通知、安卓前台服务的通知（还没抽成接口） | FCM、ntfy、webhook |
| 终端持久化 | tmux（还没抽成接口） | zellij、herdr |
| Web 侧 | 保留 t3code 的 command palette、设置分区、多 provider 选择器结构 | 删掉 marketing、托管配对、Clerk、桌面专属环境代码 |

## 11. 工程原则（不写防御性代码）

- **只在信任边界校验**：网络入口（授权、资源名、proto 字段约束）校验一次，内部代码信任类型，不重复判空，不写"以防万一"的分支。
- **失败显式上报**：错误带 code 一路冒泡到 UI。不吞错误，不静默降级，不用默认值掩盖缺失。
- **单一所有者**：每块状态只有一个 owner（会话 actor、节点连接 supervisor），只通过消息修改，不靠锁去兜并发。
- **外部字节进 proto string 前转成 UTF-8**：proto3 的 string 必须是合法 UTF-8，一条非法字符串会让序列化失败，打断整条事件流和回放。所以外部进程写出的字节（ssh 和远端 shell 的 stderr、智能体 CLI、git、终端里的 OSC 文本）在进入 proto string 的地方用 `strings.ToValidUTF8(s, "\uFFFD")` 转一次；按字节截断的文本要切在字符边界上。不猜编码（远端代码页无从得知），我们自己发出的 Windows 命令在源头就让它输出 UTF-8。
- **重试只放在连接层**：SSH 重连、事件流续传有上限，并有可见状态。业务层没有隐式重试。
- **契约驱动**：类型从 proto 生成，生成代码不手改。
- **能力从 CLI 探测，不写死**：模型、思考力度、Fast、模式和其他选项一律由驱动在 `Probe` 时从各 CLI 探测，按 CLI 版本缓存，客户端只渲染探测结果。代码里不写死任何模型或模式列表。
- **按需抽象**：先做 3 个驱动和 2 种 Dialer（`RemoteDialer` 用同一套引导覆盖 ssh、WSL 和 ssh 加 WSL），不为想象中的需求加层。

## 12. 里程碑

| 阶段 | 交付 | 验收 |
|---|---|---|
| M0 立项 ✅ | 需求、技术路线、参考调研、git 库 | `d8e6bd0` |
| M1 骨架与契约 ✅ | buf 和 proto v1；Go 的 hub 与 node；本机 node 走 `attach` 加 unix socket；`claude`、`codex` 驱动；导入 t3code web 并重写业务组件 | 端到端测试和无头浏览器演练（用模拟 `claude` CLI）通过：新建会话、流式输出、批准工具调用、多轮对话。真实智能体需要目标机器上 CLI 已登录 |
| M2 多机 ✅ | SSH 探测、安装、attach，节点监督与升级，多节点侧栏，添加/移除机器；终端（node 上的 PTY，hub 把 WS 桥接到 bidi 流，Web 端 xterm 抽屉） | 已通过：用临时 sshd 的端到端测试和浏览器演练，覆盖添加机器、自动安装、远端会话、换构建后自动替换守护进程且会话保留。终端的端到端测试经 hub 的 WS 驱动真实 shell，覆盖命令执行、resize、第二个客户端的快照、退出码、关闭，以及未登录和跨站 Origin 被拒；浏览器演练覆盖多标签、切换恢复、收起再打开、shell 退出 |
| M3 授权 ✅（隧道实测待做） | 身份密钥与 Hello 签名，配对审批（Web 卡片和 CLI），passkey 与设备密钥登录，token 与 cookie，吊销断流，管理 socket，Web 登录/配对/设备管理界面 | 已通过：Go 端到端测试走完设备密钥的整套流程（验签 Hello、CLI 批准、再次登录、cookie、吊销断流、退出）；无头 Chromium 用虚拟认证器演练两个浏览器的 passkey 配对、浏览器内批准、吊销与重新登录。经真实 HTTPS 隧道登录还没实测 |
| M4 多智能体 ✅（tmux 持久化后来在 M6 做了） | `acp` 通用驱动（Antigravity、Gemini CLI、OpenCode、Copilot），智能体探测，按会话协商的模型/模式；提问卡片：Claude 的 AskUserQuestion 渲染成可多题、可多选、可自由作答的卡片，答案按工具约定放进 `updatedInput.answers`，Web 与安卓都能回答；原生界面：任一智能体的交互式 CLI 可以直接跑在终端里（每个驱动声明自己的 `Interactive()` 命令，`CreateTerminal{agent}` 启动），侧栏与会话并列，有全屏终端页 | ACP 的 fixture 测试通过；用本机 OpenCode 的免费模型实测过一轮完整对话。提问卡片：端到端测试从 hub 回答两道题（含多选），确认答案以正确格式到达 CLI，答案数不符时被拒；Kotlin 契约测试和浏览器、模拟器演练也各答过一次。原生界面：端到端测试经 hub 的 WS 与假 claude 的交互模式往返并正常退出，未知智能体被拒；浏览器演练从新建页打开、交互、关闭 |
| M5 Android ✅ | Kotlin Compose 客户端：设备密钥加指纹配对与登录，Hello 钉住 hub 公钥，事件流同步，会话浏览与对话，批准工具调用与回答提问，新建会话，批准其他设备的配对，设备管理；前台服务保持连接，待批准与完成通知，通知内允许/拒绝，点通知打开会话 | 已通过：JVM 契约测试用 Kotlin 客户端驱动真实 hub（软件密钥配对后由 CLI 批准、同步、会话与批准、退出再登录、吊销后停止同步）；模拟器实测 debug 和 R8 缩减后的 release 包，覆盖指纹/锁屏配对、长轮询超过 25 秒后批准、浏览与回应、发消息、新建会话、批准另一台设备、深色模式；后台时新会话等待批准会弹出带按钮的通知，通知里"拒绝"直接生效并换成"已完成"通知，点通知打开对应会话 |
| M6 打磨 ✅（实时旁观未做） | v0.3.0：节点的文件、git、后台任务、设置与脚本，Web 的设置、侧边面板、终端、文件、Diff 与任务面板。v0.4.0：排队与插话、原生会话导入（observe 的只读部分）、tmux 持久化终端、git 写操作（暂存、提交、推送、切分支）、fork 与 rewind、技能、节点健康、文件与图片上传、旧构建回收；安卓同步跟进排队与插话、斜杠技能和原生会话导入。v0.4.x：自动标题、配色预设与自定义、Maple Mono 字体 | 各功能随 Go 单元测试与端到端测试、web vitest 一起提交 |
| M7 多智能体编排与用量 ✅ | v0.4.0：委派 CLI 与内置 MCP server、跨节点控制桥、watch 回调、零 LLM 交接、worktree 隔离与清理；按轮次的用量与费用、hub 汇总、自定义价格、历史回填；Web 用量面板与安卓用量页 | `hub/orch_e2e_test.go`：经 hub 让假 claude 用注入的 CLI 委派一个带 watch 的子会话，并确认从外部经 hub 访问 `/nodes/{node}/internal/*` 被拒（403）；用量汇总和价格估算有单元测试 |
| M8 桌面端 ✅ | v0.4.x–v0.5.3 起推出桌面端（早期为 Tauri v2，v0.7.0 起迁至 MyGo `desktop-go/` 并后续移除 Tauri 版），standalone 与 remote 双模式，设备密钥登录，托盘、角标与系统通知；品牌改为 Tether；推 `v*` 标签由 CI 构建 macOS、Windows、Linux 安装包 | CI 上跑三平台 `go vet` / `go test -race` 并出安装包；Mac mini 上装 dmg 实测 |
| M9 多智能体讨论室（P1） ✅ | 契约新增 `DiscussionConfig` / `DiscussionEntry` / `DiscussionProgress`（零新增 RPC）；确定性讨论引擎（`committee`/`oxford`/`review` 声明式预设、增量游标、`ResolveDiscussionMode` 只读安全边界、批准冒泡与自动作废、`/summarize` 立即总结）；`discuss.start\|post\|read\|stop` CLI/MCP 与技能说明；Web 与 Android 双端新建配置、群聊时间线、`@` 补全与安卓侧栏参与者集成 | 讨论引擎单元测试与节点集成测试、hub 端到端测试（`fakeclaude` + `fakecodex` + `fakeacp` 完整跑完圆桌会诊、批准冒泡与 CLI `--watch`）、Web `tsc` + `vitest`、Android 编译与单元测试、以及浏览器与安卓模拟器实机截图验证 |
| M10 多入口与容灾（P0–P2 ✅） | hub 降为可丢弃的入口角色，节点同时连所有入口；入口签名的名册（只增的加入、移除声明，按集合合并）让各入口对设备、节点、入口的看法一致；会话票据跨入口通用；事件按节点游标续传。分 P0、P1a、P1b、P1c、P2 五期，计划见 [decentralization.md](decentralization.md)，规范见 [decentralization-spec.md](decentralization-spec.md) | P0 已落地：通道隔离、代理拦截、只升不降替换、反向连接错误分类、`--no-local-node`、`tether-node admin`、`tether-hub backup/restore` 与 `deploy/` 单元，以及“hub 停掉后节点会话照常运行、待批准条目不被自动拒绝”的回归测试；P1a 已落地：事件按节点 `{boot, seq}` 游标续传，hub 或节点重启后都有端到端测试；P1b 已落地：所有节点有节点密钥，入口从旧表自动生成名册、配对和移除改写名册，入口与节点互相补齐名册（端到端测试 `TestRosterReachesTheNode`），本机节点改用主机名第一段作 ID；P1c 已落地：第二个入口经 `tether-hub entry join` 加入，节点连所有入口、控制桥按入口分槽，会话票据各入口通用，安卓和桌面端保存入口列表、连不上自动切换，总验收是双入口端到端测试 `TestTwoEntries`（关掉入口 A 后续传、批准、跨节点委派都经 B 完成）；P2 已落地：安卓和桌面端（重新）连接时让当前入口和下一个入口错开 250 毫秒赛跑 Hello，入口之间经 `EntryService.SyncRoster` 直接补齐名册，入口在反向节点空闲时推送新构建、节点原地切换，`deploy/README.md` 写了 VPS 入口的部署步骤；桌面端完整构建待在 CI 上跑 |
| M11 自定义讨论模式（P1a–P1c） ✅ | issue #5：讨论模式改为「`discussion-modes.json` 清单 + Starlark 脚本」，内置三个模式改写成脚本；原语 `ask`/`ask_user`/`say`/`stage` 与 `see`、`outputs`；用户级与仓库级清单、建房快照、旧房间迁移；`ListDiscussionModes`；`discuss modes --check/--dump/--dry-run/--guide`；`canEdit` 角色；Web 与安卓改从节点读模式列表、渲染自定义字段、「让智能体帮我写模式」（P1a）。讨论树：`group`/`link`/`mark`、节点端轨迹与布局、`DiscussionGraph`、Web SVG 与安卓 Canvas 卡片和弹窗、dry-run 的 ASCII 树（P1b）。新内置模式 `knockout` 与 `moderated`，`GUIDE.md` 附红蓝审计示例（P1c）。后续：建房页流程预览（`PreviewDiscussion`）与编辑入口（`CreateDiscussionMode`/`DeleteDiscussionMode`、卡片菜单、IDE 模式预览条）。设计见 [discussion-modes.md](discussion-modes.md)，实施计划见 [discussion-modes-p1a.md](discussion-modes-p1a.md) 和 [discussion-modes-p1bc.md](discussion-modes-p1bc.md) | 原有讨论测试不改断言全部通过；脚本引擎单测与停止路径的三个回归测试；清单校验表驱动测试；dry-run 轨迹测试；布局单测（不重叠、列递增、结果确定）、讨论树节点与交叉边测试；4 人、5 人淘汰赛与主持人点名的 dry-run 测试、裁判无效胜者转问用户；hub 端到端跑仓库级自定义模式；Web `tsc` + `vitest`、Android 编译与单测；浏览器实机截图 |

## 13. 风险

| 风险 | 应对 |
|---|---|
| Claude 的 stream-json 控制协议不是公开承诺的稳定 API | 按 Claude Code 版本录制 fixture 做回放测试；备选走 `claude-agent-acp`（ACP） |
| Codex app-server 协议演进快 | 类型从官方 JSON schema 生成，升级时重新生成，并跑 fixture 回放测试 |
| Connect 流式响应经过 Cloudflare Tunnel 时可能被缓冲 | M1 就实测。如果有问题，事件流改用 SSE 承载同一套 proto JSON 消息，契约不变 |
| t3code 商标与 trade dress | 换品牌名、logo、主色，只借鉴结构和交互 |
| paseo 的 AGPL 窗口（2026-02-25 至 08-26） | 只参考 MIT 窗口或 Apache-2.0 之后的代码，详见 references.md |
| agy 闭源，其 ACP 行为随版本变化 | 用 dialect 配置隔离差异，并在注册项里写明最低版本 |

## 14. 容灾与网状

单入口（hub）宕机时，各节点上的智能体会话与终端仍在运行，但你会失去所有远控入口。多入口与容灾路线把 hub 降为可随时增减的可丢弃入口角色，分 P0、P1a、P1b、P1c、P2 五期推进；完整方案见 [decentralization.md](decentralization.md)，协议与实现细节见 [decentralization-spec.md](decentralization-spec.md)。

### P0 落地结果（修补与基建）

P0 不改持久化格式，在单入口形态下完成了安全边界收紧、运维基建与多入口前置改造：

- **本地通道与沙箱隔离**：智能体编排 socket 迁至 `<root>/orch/s.sock`，守护进程启动时原子复制自身到 `<root>/orch/tether-node`（0700），`OrchHandler()` 只开放 `POST /internal/orch/{method}`，主 Handler 与反向连接均移除该路由；ACP 沙箱仅挂载 `<root>/orch/`，`unsafeSubcommands` 将 `tether-node` 的 `serve|attach|stop|join|admin` 排除出自动泛化。
- **代理拦截与属主关闭权限**：hub 反向代理拒绝客户端调用 `SystemService/Shutdown`、`SystemService/OpenControlBridge` 与 `SystemService/SyncRoster`（403）；节点仅在属主 unix socket（`run/node.sock`）上接受 `Shutdown`，反向连接与 `orch/s.sock` 返回 `PermissionDenied`。
- **反向连接与跨节点容错**：`/nodes-connect` 签名无效仅返回 `403`（不再附带 `X-Tether-Revoked`），节点退避重试而不永久停连；`serve` 只要发现 `<root>/hub.json` 就自动启动反向连接器（`--connect` 保留为已废弃的空操作参数），经 `attach` 重启后反向连接不会丢失；跨节点控制桥遇到未知目标节点时返回可重试的 `Unavailable`，使 watch 投递留在 6 小时重试窗口内。
- **版本注入与只升不降**：`Makefile` 与桌面端 CI 通过 `-ldflags` 统一注入 `internal/version.Version`；发布版本（`MAJOR.MINOR.PATCH`）之间只升不降，避免不同版本的入口来回降级替换节点守护进程；开发构建继续按哈希替换。
- **纯入口模式、应急 CLI 与加密备份**：`tether-hub --no-local-node` 支持不挂本机节点的纯入口部署；`tether-node admin` 直连 `run/node.sock`，在所有入口不可用时查看会话和待批准的条目、回答、发消息、取消当前轮次（关闭守护进程仍用 `tether-node stop`）；`tether-hub backup` 打包 `identity.pem` 和用 SQLite `VACUUM INTO` 拷出的 `hub.db` 快照，这就是数据目录里的全部状态（其余是 `hub.lock`、`hub.pid`、`admin.sock` 和 `ssh/`），用 `age` scrypt 口令加密，hub 运行中也能备份；`tether-hub restore` 在 hub 运行时拒绝执行，先解密再动数据目录（口令错误时数据目录不变），`--force` 时把旧目录改名为 `<DIR>.bak-<时间>`；`deploy/` 提供 macOS launchd、Linux systemd 用户级单元和 Tailscale Serve / Cloudflare Tunnel 配置说明。

### P1a、P1b 落地结果

- **事件按节点续传**：节点事件流带每次启动随机生成的 `boot`，续传要求 `boot` 一致；入口的日志只装自己的事件，客户端的 Watch 带入口游标和各节点游标，入口为每个在线节点另开一条节点流转发（`hub/events.go`）。入口重启或换入口后节点事件照样续上，只有入口状态重拉。
- **节点密钥**：所有节点（SSH、本机、反向）启动时都生成或读取 `node_key.pem`，`NodeInfo.public_key` 上报公钥。
- **名册**：入口升级时用 `devices`、`nodes` 表自动生成第 1 纪元名册（根是本入口的 `identity.pem`），之后配对、注册节点、移除设备和节点都改为签名册条；设备列表、登录校验以名册为准，`devices` 表只留作迁移来源，`nodes` 表只存本入口的传输配置。入口和节点经 `SystemService.SyncRoster` 互相补齐名册，节点有新条时发 `RosterChanged`，入口据此再同步；节点从名册得知自己的 ID，被移除时停掉反向连接。hub 代理拒绝客户端调用 `SyncRoster`。
- **本机节点改名**：入口的本机节点不再叫 `local`，而是取主机名第一段的 slug（`Mac-mini.local` 得到 `mac-mini`），第一次算出后存进 hub store；控制桥 hello 带上 `{"local": 新 ID}`，节点把会话、条目和 watch 里持久化的旧 ID 改写一次。客户端改看 `Node.entry_host` 识别本机节点。

### P1c 落地结果（多入口）

- **第二个入口加入**：新机器运行 `tether-hub entry join <已有入口的 URL> [--origin <对外地址>]`，走节点注册的同一套流程（角色为入口），在已有入口上批准后拿到名册的根和全部条，此后用 `tether-hub` 启动即可。批准入口等于信任它签名册，审批卡片上有提示。
- **节点连所有入口**：节点的配置从 `hub.json` 换成 `entries.json`（名册的根和注册时经过的入口，旧文件启动时自动迁移），按名册向每个带地址的入口各起一个反向连接器；某个入口正经本机或 SSH 管着这个节点时，暂停对它的反向连接。入口按名册接纳别的入口批准过的节点，但不会把自己的本机节点当反向节点。名册移除本节点时停掉全部连接器，某个入口不认它时只对那个入口退避 5 分钟。
- **控制桥按入口分槽**：`BridgeHello` 带入口身份，节点为每个入口保留一条控制桥，出站的跨节点调用按最近的 hello 依次尝试，某个入口返回 `Unavailable` 就换下一个。
- **会话票据**：登录得到入口签发的票据（`tt1.` 前缀），名册里任何入口都认；超过 24 小时的请求在响应头 `X-Tether-Token` 里换发新票，带 cookie 的同时更新 cookie；注销只在本入口生效；旧 token 在过渡期内仍可用并自动换成票据。hub 代理会剥掉节点响应里的 `X-Tether-Token`。
- **客户端切换入口**：安卓和桌面端保存入口列表（来自 `DeviceService.ListEntries`，名册变化时刷新），第一次向某个入口发票据前先验 `Hello`，连不上就换下一个，切换时状态和事件游标都保留，不需要重新签名。
- **名册换代**：`tether-hub roster reset [--drop devices/ID|nodes/ID|entries/ID ...]` 在根入口上开新纪元（hub 须停止），用于某个入口被攻破后的恢复。

### 威胁模型

1. **入口对浏览器完全可信**：恶意入口能让浏览器执行已登录用户的任何操作，因此入口只部署在自己信任的机器上。
2. **入口之间互相信任**：多入口下任何入口都能签名册与票据；单个入口被攻破后需在其余入口上移除，若其已签入其他成员则需使用根密钥（首个入口的 `identity.pem`）开新纪元。
3. **智能体等同于本机属主**：守护进程与智能体同以普通用户运行，无沙箱智能体仍可直接访问本机文件与 `run/node.sock`。`orch/` 隔离防的是**沙箱内**被提示注入的智能体越权关闭守护进程或改配置。
4. **SSH 连接可被复用**：`sshx` 启用了 `ControlMaster=auto` / `ControlPersist=10m`，同用户进程可复用该控制连接。
5. **每台已登录设备都是管理员**：可批准配对、移除设备、注册节点与修改模型价格。
6. **会话凭证是持有者凭证**：被窃取的 token / 票据在过期前（30 天）有效，补救办法是移除该设备；注销只在当前入口生效。
7. **名册最终一致**：分区中的入口可能稍晚获知移除事件，同步到位后立即切断相关连接。
8. **连通性边界**：入口需通过公网、Tailscale 或 Cloudflare Tunnel 被节点和客户端访问。

### P2：入口之间同步名册

- 入口开放 `EntryService.SyncRoster`（`server/hub/entry_sync.go`，请求体上限 4 MiB，不需要设备登录），入口之间直接补齐名册，不再依赖节点转达。
- 接收方依次校验时间戳（±5 分钟内）、绑定接收方公钥 SHA-256 的 P-256 签名（不通过返回 `Unauthenticated`），以及调用方公钥是否为当前名册中的有效 `ROLE_ENTRY` 成员（否则返回 `PermissionDenied`）；通过后调用 `entryRoster.merge` 合并并返回本入口持有的全部条。
- 调用方对名册里除自己以外、`origin` 非空的每个有效入口发起同步并合并响应，时机为 hub 启动后一次、名册条集合变大时，以及之后每 10 分钟一次；失败只记警告日志，依赖集合只增的幂等性避免同步成环。

### P2：反向节点自动更新

- **入口推送**：反向节点按同一套 `shouldReplace` 规则与 `running`/`endsTurn` 检查判断更新（任一方是开发构建时仅由名册的根入口推送，免得两个入口来回替换）。有进行中的 turn 时显示 `pending_build` 等它结束；空闲时入口经 `SystemService.InstallBuild` 客户端流按 1 MiB 的块推送 `dist/` 里对应平台的程序，然后断开，等节点用新程序重连。
- **节点安装与切换**：节点把收到的程序写进 `<root>/bin/` 下的临时文件，大小、`sha256` 和由 `sha256` 得出的构建 ID 都与声明一致才按构建 ID 改名到 `<root>/bin/<build>/tether-node`（0755），否则返回 `InvalidArgument`。随后按 `Shutdown` 流程停掉会话与控制桥，`Serve` 清理完锁和数据库后返回 `node.Restart{Exe}`，`cmd/tether-node` 在 Unix 上原地 `syscall.Exec`（进程号不变，systemd、launchd 察觉不到），在 Windows 上用新程序拉起分离的守护进程后退出。hub 代理拒绝客户端调用 `InstallBuild`（403），旧构建目录由新进程启动时的 `pruneBuilds` 回收。

### P2：多入口的界面

- 「设置 → 连接 → 设备与登录」新增「入口」区（Web、桌面、安卓）：列出名册里带地址的入口并标出当前连接的那个；Web 和桌面有“添加入口”弹窗，给出 `tether-hub entry join` 命令和批准方式。不改 proto（规范 S18）。
- 运行中换了入口时提示一次“已切换到入口「B」”（桌面 toast、安卓 Snackbar，冷启动不提示）；桌面侧栏显示当前实际入口；浏览器所在入口断线 10 秒后，顶部横幅列出其他入口的链接。
- 修掉的问题：没有本机节点的入口上拓扑图一直转圈（改为以当前入口为根）、添加节点表单查改名前的 `nodes.local`、Web 不处理名册变化事件、桌面切换入口后仍显示手填地址、安卓锁屏重登只试当前入口；反向节点的“待更新”文案改为自动更新。

### 通过节点链路运行远程工作区

工作区归运行智能体的节点所有。客户端按文件所在机器分组，资源标识仍为运行节点 ID 与工作区名称的组合。创建时直接调用目标节点的目录浏览和创建接口，选择在中心运行后向中心本地节点提交 `target = node:<id>`。旧版 SSH 地址保持原语义。

中心在本地节点的运行目录创建权限为 0600 的 `t.sock`，长路径采用与节点所有者套接字相同的短路径规则。节点和 MCP 子进程经此套接字访问中心，中心检查目标连接和能力并转发白名单中的 RPC。对外节点代理拒绝整个 TargetService。该套接字信任同一系统用户的进程，可访问该中心连接的所有兼容节点，不能用于隔离互不信任的智能体。

文件协议在 Connect 双向流中承载 SFTP 数据包，无需 SSH 服务。目录解析和临时目录创建在目标机器上完成。远程根目录检查相对路径，符号链接仍按目标机器权限解析。命令流传输启动确认、输入、输出、终止请求和退出状态。终端进程运行在目标机器的 PTY 或 ConPTY 中，窗口大小由运行节点转发。目标机器按运行节点传入的工作区目录扫描端口，中心本地节点使用回环监听器和 PreviewService.Dial 转发。每三秒查询一次中心连接状态，SSH 工作区保留原探测周期。
