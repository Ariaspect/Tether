# 智能体驱动

> 🌐 [English](Agent-Drivers.md) · **简体中文**

本文介绍 Tether 节点侧的智能体驱动层设计，涵盖 `driver.Driver` 核心与扩展接口、三种内置驱动实现、能力与额度探测、原生会话导入、空闲回收、事件归一化以及接入新 ACP 智能体的步骤，适合开发者与需要深度定制智能体的用户阅读。

## 总体架构

节点为每个会话维护一个独立的 actor 协程（`server/node/session/session.go`），通过 `driver.Driver` 和 `driver.Conn` 与具体智能体 CLI 解耦；各驱动把协议私有事件归一化为统一时间线条目，客户端无需感知底层智能体差异。

```mermaid
flowchart LR
    S["session.Session (actor)"] -->|"Agent / Probe / Start"| D["driver.Driver"]
    S -->|"Send / Interrupt / Answer / Apply"| C["driver.Conn"]
    C -->|"driver.Event (Upsert / Delta / ...)"| S
    D --> CL["claude (stream-json + control_request)"]
    D --> CX["codex (app-server JSON-RPC)"]
    D --> AC["acp (ACP v1 JSON-RPC 2.0)"]
    CX -.共用.-> RPC["driver/rpc"]
    AC -.共用.-> RPC
    D -->|"Interactive()"| T["TerminalService (PTY / tmux / ConPTY)"]
```

关于节点守护进程与会话 actor 的生命周期，见 [节点内部机制](Node-Internals-zh.md)；关于统一显示模型与跨端同步，见 [系统架构](Architecture-zh.md) 与 [事件同步](Event-Sync-zh.md)。

## 核心接口与可选扩展

驱动契约定义在 `server/node/driver/driver.go`，由 `Driver`（静态发现与启动）和 `Conn`（单个运行中会话进程）两组必选接口以及七个可选能力接口组成；会话层通过类型断言按需启用原生能力。

### 必选接口

- **`driver.Driver`**：
  - `Agent(ctx) *nodev1.Agent`：轻量检查可执行文件与版本号（或返回不可用原因），每次刷新都会调用。
  - `Probe(ctx) (*nodev1.Agent, error)`：在不发起对话轮次的前提下向 CLI 探测模型、选项、模式、默认配置与斜杠命令，结果由管理器按 CLI 版本缓存。
  - `Start(ctx, spec Spec) (Conn, error)`：拉起智能体子进程。`Spec` 携带工作目录 `Cwd`、续接句柄 `Resume`、原生分叉标记 `Fork`、只读标记 `ReadOnly`、设置 `Settings`（模型、模式、Plan 与自定义选项）以及节点注入的环境变量 `Env`。
  - `Interactive() []string`：声明打开该智能体原生交互界面的命令行。
- **`driver.Conn`**：
  - `Events() <-chan Event` 与 `Err() error`：输出归一化事件流；进程退出后关闭通道，`Err()` 返回退出原因。
  - `Send(in Input) error`：启动新轮次，`Input` 支持文本与附件列表（图片按各驱动字节与 MIME 上限内联 base64，其余文件以路径附加到正文）。
  - `Interrupt() error`：中断当前运行中的轮次。
  - `Answer(prompt, option, text) error`：回应批准、提问或计划卡片；若提示已在驱动侧失效返回 `ErrPromptNotPending`。
  - `Apply(s Settings) <-chan error`：在线更新模型、模式、Plan 或选项；若该项只能靠重启进程生效（如切换 Claude 扩展思考开关或 Antigravity 跳过权限模式），返回 `driver.ErrRestart`，由会话层自动重启并用原生句柄续接。
  - `Close() error`：终止子进程。

### 可选扩展接口

以下接口均定义在 `server/node/driver/driver.go`，由各驱动按自身协议能力选择性实现：

| 接口 | 挂载对象 | 方法 | 作用 | 实现方 |
|---|---|---|---|---|
| `Importer` | `Driver` | `Conversations(ctx, cwd)`、`Read(ctx, cwd, handle)` | 列出并回放智能体自管的历史会话 | `acp` |
| `RateLimitReader` | `Driver` | `ReadRateLimits(ctx)` | 主动查询当前账号的订阅额度窗口 | `claude`、`codex`、`acp`（仅 Antigravity） |
| `Tasks` | `Conn` | `StopTask(id)`、`TaskOutput(id)` | 停止后台任务并读取尾部输出 | `claude`、`codex` |
| `Steerer` | `Conn` | `Steer(in Input)` | 轮次进行中直接插话而不中断当前轮次（不可插话时可返回 `ErrSteerQueue` 退回排队） | `claude`、`codex`、讨论室 `Conn` |
| `WatchReceiver` | `Conn` | `DeliverWatch(callbacks)` | 会话处于 `RUNNING` 时直接消费 watch 回调，不必等轮次空闲 | 讨论室 `Conn` |
| `Forker` | `Conn` | `Fork(ctx) (string, error)` | 在活跃会话上原地分叉并返回新原生句柄 | `codex` |
| `Rollbacker` | `Conn` | `Rollback(ctx, numTurns)` | 原生回退最近 `numTurns` 轮 | `codex` |

注：Claude 的分叉通过启动参数 `--resume <id> --fork-session` 实现，不走 `Forker` 接口；不支持 `Steerer` 的驱动在插话时由会话层先中断当前轮次再重发。

## 三种内置驱动实现

节点在 `server/node/settings.go` 的 `factories()` 中注册驱动工厂：`claude`、`codex` 以及 `acp.Agents` 中的全部内置 ACP 智能体；所有驱动的可执行文件路径均可在节点设置中覆盖。

### `claude`（`server/node/driver/claude/`）

Claude 驱动直接启动 `claude` CLI 并通过 stdio 双向通信，复用 Claude Agent SDK 底层的 stream-json 与控制协议：

- **启动参数**：`claude -p --output-format stream-json --verbose --input-format stream-json --permission-prompt-tool=stdio --include-partial-messages --thinking-display summarized`，并按 `Spec` 附加 `--model`、`--effort`、`--settings '{"fastMode":...}'`、`--permission-mode`、`--thinking disabled`、`--session-id` / `--resume` / `--fork-session`；只读会话额外附加 `--disallowedTools Edit,Write,NotebookEdit`。
- **控制协议**：驱动发出的 `control_request` 涵盖 `initialize`、`get_settings`、`set_model`、`set_permission_mode`、`apply_flag_settings`、`interrupt`、`stop_task` 与 `get_usage`；CLI 反向发来的 `control_request` 涵盖工具审批 `can_use_tool` 与表单询问 `elicitation`，均经 `control_response` 回应。轮次中插话使用带 `priority: "now"` 的用户消息帧。
- **后台子代理续写**：主 `result` 到达时若仍有后台子代理（`TASK_KIND_AGENT` 且 `background=true`）在运行，驱动暂不发 `TurnEnded`；待子代理结束触发 `origin=task-notification` 续写且无存活后台子代理时才结轮并累加用量。后台 shell 任务不阻塞结轮。
- **root 运行分支**（`server/node/driver/claude/catalog.go`）：Claude Code 在 root 身份下默认拒绝跳过权限检查。驱动通过 `asRoot = os.Geteuid() == 0` 识别 root 环境；此时 `bypassPermissionsAvailable()` 仅在进程或会话环境变量设置 `IS_SANDBOX=1` 或真值 `CLAUDE_CODE_BUBBLEWRAP`（`1`/`true`/`yes`/`on`）时才暴露 `bypassPermissions` 模式并附加 `--allow-dangerously-skip-permissions`，否则自动隐藏该模式。

### `codex`（`server/node/driver/codex/`）

Codex 驱动拉起 `codex app-server`，经共用包 `server/node/driver/rpc` 在 stdio 上收发不带 `"jsonrpc"` 字段的 JSONL JSON-RPC 消息：

- **会话握手与轮次**：依次调用 `initialize`、通知 `initialized`、读取 `config/read`，再执行 `thread/start` 或 `thread/resume`。发消息走 `turn/start`，插话走 `turn/steer`，中断走 `turn/interrupt`，在线修改设置走 `thread/settings/update`，分叉与回退分别走 `thread/fork` 和 `thread/revert`。
- **权限模式映射**（`server/node/driver/codex/settings.go`）：提供四种模式：`read-only`（只读沙箱、`untrusted`）、`default`（`workspace-write`、`on-request`）、`auto`（`workspace-write` + `auto_review` 审核员）、`full-access`（`danger-full-access` + 细粒度放行策略，保留 MCP elicitation 提示）。
- **后台任务**：仅后台 shell 命令声明 `Task.stoppable = true`，可通过 `Tasks` 接口停止和读输出。

### `acp`（`server/node/driver/acp/`）

ACP 驱动实现 Agent Client Protocol v1 客户端，与 `codex` 共用 `server/node/driver/rpc`（ACP 发送 `"jsonrpc": "2.0"`），用于接入所有支持 ACP 的编码智能体。

内置注册表定义在 `server/node/driver/acp/acp.go` 的 `Agents` 切片中：

| 智能体 ID | 显示名称 | 默认命令与参数 | 默认注入/清除环境变量（`Env`） |
|---|---|---|---|
| `antigravity` | Antigravity | `agy acp` | `AGY_CLI_DISABLE_AUTO_UPDATE=true` |
| `opencode` | OpenCode | `opencode acp` | `OPENCODE_CLIENT=acp`、`OPENCODE_ENABLE_QUESTION_TOOL=false` |
| `copilot` | GitHub Copilot | `copilot --acp` | `-COPILOT_ALLOW_ALL`（启动前清除） |

实现要点：

- **会话打开与恢复**：`initialize` 后优先按能力选择 `session/resume`，其次 `session/load`（加载期间忽略历史回放 `session/update`，避免重复写入节点已持久化的条目），均不可用或失败时降级为 `session/new` 并发出警告提示。
- **权限与表单**：客户端不声明文件系统和终端代理能力，智能体使用自有工具，需要授权时发 `session/request_permission`（及可选 `elicitation` 表单）映射为 `Prompt` 卡片；轮次结束或中断时按协议取消未决请求。
- **配置协商**：解析 `configOptions`（`category` 或 `id` 为 `model`/`mode`/`thought_level`/`thinking`/`model_config` 等，兼容旧版 `models`/`modes`），通过 `driver.Catalog` 与 `driver.Selection` 动态更新可用目录。
- **Antigravity 专项适配**：自动将 `<root>/orch/` 目录经 `--add-dir` 传入沙箱以便直接调用 `"$TETHER_CLI"`，支持通过 `systemPrompt.append` 注入编排指引，并提供 `dangerously-skip-permissions` 模式（切换时返回 `ErrRestart` 以重启并续接）。

### 共用 JSON-RPC 层（`server/node/driver/rpc/rpc.go`）

`rpc.Peer` 封装了行分隔双向 JSON-RPC：用原子递增 ID 配对请求与应答、把对端主动发来的请求和通知分发给 `rpc.Handler`，并在子进程退出或上下文取消时立即唤醒挂起调用（返回 `rpc.ErrExited` 或 `ctx.Err()`）。对于 CLI 偶发打印到 stdout 的非 JSON 噪声行或迟到响应，`Dispatch` 会记录调试日志并跳过，不会误杀存活会话。

## 能力探测与订阅额度查询

模型列表、思考力度、Fast / 速度档位、权限模式与斜杠命令一律从 CLI 实时探测，不写死在客户端或节点中。

### 能力探测（各驱动 `probe.go`）

节点管理器（`server/node/session/manager.go`）在启动及刷新时异步调用各驱动的 `Probe(ctx)`，按 CLI 版本缓存目录，最长有效期为 `catalogMaxAge = 1h`。默认探测超时：`claude` 20 秒、`codex` 15 秒、`acp` 45 秒。

- **Claude**（`server/node/driver/claude/probe.go`）：在临时目录起短命无持久化进程（`--no-session-persistence --strict-mcp-config --settings '{"disableAllHooks":true}' --permission-mode default`），并发发送 `initialize` 和 `get_settings`，提取模型、思考力度、Fast、Ultracode、扩展思考开关及斜杠命令。
- **Codex**（`server/node/driver/codex/probe.go`）：起短命 `codex app-server`，依次调用 `model/list`（含分页）、`config/read`、`account/read`、可选 `collaborationMode/list` 与技能列表，映射模型的 `reasoningEffort`、`serviceTier`、是否支持 Plan 模式及未登录提醒。
- **ACP**（`server/node/driver/acp/probe.go`）：在持久化的探针目录启动进程，调用 `initialize` 与 `session/new`（收到错误码 `-32000` 时报告需登录警告）；若有 `model` 配置项，会在 30 秒 `learnBudget` 内依次切换各模型读取其专属选项，最后恢复默认模型并调用 `session/delete` 或 `session/close` 清理探针会话。

### 订阅额度查询

驱动可选择实现 `driver.RateLimitReader`，由节点端的单 owner 协程 `rateLimits`（`server/node/rate_limits.go`）统一管理快照：

- **Claude**（`server/node/driver/claude/rate_limits.go`）：复用 `probeControl` 发送 `initialize` + `get_usage` 获取 5 小时、7 天、按模型配额及月度额外用量；运行中会话收到 `rate_limit_event` 时被动合并更新。
- **Codex**（`server/node/driver/codex/rate_limits.go`）：起短命 `codex app-server` 调用 `account/read` + `account/rateLimits/read`；API Key 计费账号标为 `USAGE_BILLED`；运行中会话收到 `account/rateLimits/updated` 时被动更新。
- **Antigravity**（`server/node/driver/acp/rate_limits.go`）：运行 `agy usage --json`（agy 1.5.24 起提供），每个模型组（如 Gemini、Claude 与 GPT）各有 5 小时和每周两个窗口，窗口名写作「组名 · 时长」；agy 不报账号邮箱，客户端按节点区分。只有 antigravity 用一个包了一层的驱动类型实现该接口，其他 ACP 智能体不读额度。
- **刷新时机**：仅在节点启动、轮次结束、收到被动事件或客户端调用 `UsageService.GetRateLimits(refresh=true)` 时更新，不做后台定时轮询；单次读取超时 20 秒，失败时保留上次窗口并置 `ERROR` 状态。

## 原生 TUI（`Interactive()`）

打开智能体原生终端界面并非独立驱动，而是复用节点终端服务（`TerminalService.CreateTerminal`）实现的「智能体终端」。会话管理器调用 `driver.Interactive()` 获取命令（如 `["claude"]`、`["codex"]`、`["agy"]`、`["opencode"]`、`["copilot"]`），在工作区 PTY 中直接启动原生 TUI，与普通 shell 终端共用最近 256 KiB 输出快照、WebSocket 桥接以及 Unix 下的 tmux 持久化能力。详见 [节点内部机制](Node-Internals-zh.md) 与 [日常使用](Daily-Use-zh.md)。

## 原生会话发现与导入

Codex Cloud 连接器以节点的 Codex 文件凭据访问 ThreadService，并将保存的会话句柄绑定到原 ChatGPT 工作区。`Attach` 通知触发分页历史同步，断开时仍定期读取。云端拥有对话并执行轮次，节点用云端的条目 ID 维护本地时间线。

Claude 远程控制复用 Claude Code 的 `stream-json` 控制通道。驱动识别外部客户端的用户消息回显，并通过 UUID 抑制自己发送的消息回显。Tether 客户端只收到普通的 Claude 会话地址。桥接随当前 Claude 进程退出而结束。

Tether 允许将节点本机在面板外启动过的历史对话导入为普通的、可继续续聊的 Tether 会话，实现在 `server/node/session/discover.go`：

- **发现（`DiscoverNativeSessions`）**：
  - **Claude Code 与 Codex**：直接只读扫描磁盘 transcript（`~/.claude/projects/*/*.jsonl` 与 `~/.codex/sessions/**`），匹配规范化后的工作区路径，不启动任何子进程；文件最近 3 秒内有写入时会标记活跃状态。
  - **ACP 智能体**：并行调用已启用且实现 `driver.Importer` 的驱动的 `Conversations(ctx, cwd)`，经 `session/list` 拉取列表并在会话层按工作区路径过滤。未声明 `list` 与 `loadSession` 能力或尚未登录的智能体不返回条目。
- **导入与增量刷新（`ImportNativeSession`）**：
  - 首次导入时，Claude/Codex 解析本地 transcript、ACP 经 `driver.Importer.Read` 执行 `session/load` 并复用同一套事件归一化逻辑得到历史 `Item` 列表，随后在节点库中创建一条绑定 `native_handle` 的普通 `IDLE` 会话；之后用户发送新消息即可直接通过原生句柄续接对话。
  - 若目标原生会话已经导入过且请求携带 `refresh=true`，节点要求该会话当前不在运行中，重新读取原生历史后仅把 `sess.index` 中尚不存在的新条目追加进时间线、递增 `rev` 并推送 `ItemsChanged` 事件，实现增量同步。

## 空闲回收

为避免长期运行的节点被历史会话或委派子会话耗尽内存、进程数与 inotify 句柄，`session.Session`（`server/node/session/session.go`）内置两级空闲定时器：

- **时间线内存回收（`timelineIdle = 5 分钟`）**：节点启动时仅加载会话元数据，时间线按需从 SQLite 载入内存；无存活智能体进程的会话若 5 分钟无访问，会释放内存中的时间线条目（列出会话、置顶、归档、快照等走轻量 `look()` 通道，不会唤醒时间线）。
- **智能体进程回收（`agentIdle = 30 分钟`）**：会话不在运行中（非 `RUNNING`）且没有运行中的后台任务时，若 30 分钟内既无智能体输出也无会话请求，节点会关闭子进程并同步释放内存时间线；下次发消息时自动按持久化的 `native_handle` 重新拉起并续接。

## 事件如何归一化成 Item

驱动层把底层 CLI 输出翻译为 `driver.Event`，会话 actor 在 `Session.apply()`（`server/node/session/session.go`）里完成归一化、合批、持久化与广播：

1. **驱动事件类型**：`Upsert`（新增或整体替换条目）、`Delta`（向指定条目追加流式文本）、`Handle`（持久化原生续接句柄）、`Catalog`/`Selection`（更新目录与当前选中项）、`Context`（上下文窗口占用）、`TaskUpdate`、`Commands`、`RateLimits`、`TurnEnded`（结轮并汇总 token/费用/吞吐率）。
2. **统一 `Item` 模型**（`proto/tether/node/v1/item.proto`）：每个条目带会话内唯一 `id`、所属 `turn`、创建时间及可选 `parent_tool_id`（用于把原生子代理内部步骤归属到父工具调用下）；`body` 为 `UserMessage`、`AssistantText`、`Reasoning`（流式结束时节点自动补算思考耗时 `duration`）、`ToolCall`（含 `ShellDetail`、`FileChangesDetail`、`SubagentDetail`）、`Prompt`（工具批准、提问、计划）、`TodoList`、`Notice`、`TurnEnd` 以及讨论室专用条目。
3. **50ms 流式攒批**：`Delta` 文本不会逐字广播，而是暂存在内存缓冲中，最多攒 `streamWindow = 50ms` 后按条目合并成一条 `ItemDelta` 事件发送；若期间收到非 `Delta` 事件或外部请求则立即刷出，确保流式增量与 `rev` 顺序严格一致。

## 如何接入一个新的 ACP 智能体

只要目标 CLI 实现了标准 ACP（stdio JSON-RPC 2.0），接入新智能体通常只需修改少量注册代码：

1. **注册 ACP 智能体条目**：在 `server/node/driver/acp/acp.go` 的 `Agents` 切片中新增一项 `Agent{ID, Title, Command, Args, Env, ProbeEnv}`。`server/node/settings.go` 的 `factories()` 会自动遍历 `acp.Agents` 生成驱动工厂并纳入展示顺序，无需改动路由或 proto。
2. **核对模式级别与用量口径（按需）**：
   - 若该智能体的模式 ID 不在 `server/node/driver/acp/config.go` 的 `modeLevel()` 已知列表中，补充映射到 `ModeLevel`（`READ_ONLY`/`ASK`/`ACCEPT_EDITS`/`AUTO`/`FULL_ACCESS`），以便委派与只读讨论室正确选模。
   - 若该智能体在 `session/prompt` 返回的 `usage.inputTokens` 不含缓存 token 且未提供 `totalTokens`，在 `acp.go` 的 `normalizeACPUsage()` 中补充其 `agentID` 处理。
3. **注册 `#agent` 委派别名（按需）**：在 `server/node/session/policy.go` 的 `builtinAgentIDs`（及可选 `aliases`）中加入该智能体 ID，使跨节点 `#node/agent` 提及改写能够识别。
4. **补充客户端品牌图标（可选）**：Web 端在 `web/src/components/AgentIcon.tsx`、安卓端在 `android/app/src/main/kotlin/io/github/kheesu/tether/ui/AgentBrand.kt` 为该 ID 添加图标；未添加时会回退到通用图标。
5. **重新构建与测试**：按 [开发指南](Development-zh.md) 重新构建 `tether-node`（含 `bin/dist/*`）并验证 `Probe`、对话、审批与导入流程。
