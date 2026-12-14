# 安全模型

> 🌐 [English](Security.md) · **简体中文**

本页说明 Tether 的身份认证、设备配对、会话票据、代理隔离、节点通道权限与威胁模型，适合评估自托管暴露面和排查鉴权问题的运维与安全读者。Tether 定位为**个人自托管工具**，安全设计追求适度、清晰、无复杂外部依赖——重点把边界划清，讲明白它防什么、不防什么。

## hub 身份密钥与 `Hello` 钉扎

每个 hub 在首次启动时生成一把长期 ECDSA P-256 身份私钥，存放在 `<data>/identity.pem`（PKCS#8 PEM，权限 `0600`，见 `server/hub/auth/auth.go`）。其公钥 SPKI DER 的 SHA-256 前 16 位十六进制字符作为 `instance_id`。

hub 通过公开接口 `AuthService.Hello(nonce)` 证明自己持有该私钥：使用身份私钥对 `"tether-hello-v1\n" || b64(nonce) || "\n" || ts` 签名并返回公钥、毫秒时间戳与签名。

- **安卓端与桌面端**：首次配对时校验 `Hello` 签名并钉住该入口的公钥；此后每个进程首次向任意入口发送会话票据前，都会先调一次 `Hello`，要求返回公钥与钉住值（或名册中该入口的公钥）一致、且时间戳与本机相差不超过 **5 分钟**，验证不通过绝不发送票据。
- **浏览器**：依赖 HTTPS 同源机制与浏览器证书体系，不做 `Hello` 公钥钉扎。

## 设备配对与 6 位码

![设备配对三步流程](../assets/pairing-flow-zh.svg)

使用 passkey 或设备密钥的客户端必须先证明其持有凭据，再请求批准（`server/hub/auth/pairing.go`）：

1. 客户端调用 `AuthService.StartPairing` 提交设备名与凭据类型（`passkey` 或 `device_key`），获得配对 ID、随机 6 位码与证明要求（WebAuthn 创建参数或 32 字节 challenge）。
2. 客户端完成本地证明后调用 `AuthService.FinishPairing` 提交签名或 passkey 凭据。**只有通过证明（`proven = true`）的配对才能被批准**，同时 hub 日志会打印来源 IP、6 位码和批准命令 `tether-hub approve <code>`。
3. 你在任一已登录设备的配对审批卡点击批准，或在 hub 本机运行 `tether-hub approve <code>`。
4. 客户端通过 `AuthService.AwaitPairing` 长轮询（每次最多等待 25 秒）领取 `SignIn`。设备是在取走登录结果的那一刻才签进名册的——批准了却从未取走的配对过期后不留痕迹。

**配对与节点注册的限速与防钓鱼区别**：

| 维度 | 设备配对（`server/hub/auth/pairing.go`） | 节点 / 入口注册（`server/hub/enrollment.go`） |
|---|---|---|
| 有效期 | 3 分钟 | 3 分钟 |
| 并发与速率限制 | 同时最多 3 个待处理；10 分钟内最多发起 10 次 | 已证明待审批最多 5 个、10 分钟全局最多 20 次；未证明内存上限 64、单 IP 10 分钟最多 10 次；请求体上限 8 KiB |
| 6 位码可见性 | 公开审批接口可见，由你核对后点批准 | 公开 `ListNodeEnrollments` 与事件流**不返回 6 位码**，你必须在 Web/安卓审批卡**手动输入节点终端显示的 6 位码**（连续输错 5 次自动作废），防跨页误点与钓鱼审批；仅本机 `admin.sock` 返回码供 `tether-hub pairings` 查看 |
| 验证码互斥 | 设备配对与节点注册共享去重检查，不会撞码 | 同左 |

## 设备登录方式

已配对设备的票据过期或主动退出后，可通过原凭据重新登录（`StartLogin` 的 challenge 2 分钟有效），不需要重新配对：

- **浏览器 Passkey（WebAuthn）**：注册与登录均强制要求 `ResidentKey = required` 和 `UserVerification = required`（由 Touch ID、指纹、Windows Hello 等平台认证器核验）。每个 passkey 独立作为一台设备，`user handle` 即设备 ID，登录采用可发现凭据无需输入用户名，名册冻结保存批准时的凭据 JSON，登录后不回写签名计数。WebAuthn 的 `RPID` 取自 `--origin` 的主机名，要求处于安全上下文且不能是纯 IP，因此本机打开必须用 `http://localhost:<port>`（不能用 `127.0.0.1`），远程必须走 HTTPS 并配置 `--origin`。
- **浏览器密码和验证器**：管理员在注册入口上运行 `tether-hub approve <code>` 批准设置。只有发起设置的浏览器可以取得验证器二维码。登录同时要求密码和新的六位 TOTP 验证码。入口对尝试次数限流，并记录上次接受的计数器。密码以加盐的 Argon2id 哈希保存，TOTP 密钥由从入口身份密钥派生的密钥加密。凭据保留在注册入口，名册与签发的会话票据可在多个入口之间使用。在 **设置 → 设备** 中撤销注册，或运行 `tether-hub revoke`。Passkey 可防范钓鱼攻击。
- **设备密钥签名（安卓端与桌面端）**：使用客户端本地 P-256 密钥对，配对时对 `tether-pair-v1\n{pairing}\n{b64(challenge)}` 签名，登录时对 `tether-login-v1\n{login}\n{b64(challenge)}` 签名。安卓端将私钥存放在系统 Keystore 并要求 `BIOMETRIC_STRONG` 或 `DEVICE_CREDENTIAL`，每次签名经过 `BiometricPrompt`；桌面端将私钥保存在应用数据目录的 `device_key.pem`（无生物识别）。

## 会话票据、换发、注销与吊销

登录和配对成功后，入口用自身 `identity.pem` 签发一张自包含的 `tether.roster.v1.Ticket`（`server/internal/roster/ticket.go`、`server/hub/auth/auth.go`）：

- **格式与有效期**：字符串形式为 `tt1.<base64url(body)>.<base64url(sig)>`，内含设备 ID、签发入口公钥、签发时间、过期时间和 16 字节随机 ID，有效期 **30 天**。客户端通过 `Authorization: Bearer <ticket>` 或浏览器 cookie `tether_session`（`HttpOnly; SameSite=Strict`，直连 TLS 或反代带 `X-Forwarded-Proto: https` 时附带 `Secure`）携带。
- **自动换发**：每个已认证请求验签通过后，若票据签发时间已超过 **24 小时**，当前入口会自动签发一张新票据放在响应头 `X-Tether-Token` 中返回（请求走 cookie 时同时下发新的 `Set-Cookie`）；事件流和 WebSocket 在建连握手响应头中完成换发。安卓客户端和桌面端本地代理收到 `X-Tether-Token` 后自动替换本地保存的票据。过渡期旧版 32 字节随机 token 仍兼容，每次请求都会在 `X-Tether-Token` 中换发为 `tt1.` 票据。
- **注销（`AuthService.Logout`）**：将票据的 16 字节随机 ID 记入当前入口 `hub.db` 的 `ticket_logouts` 表（有效期同票据过期时间，hub 启动时清理已过期条目），并清除浏览器 cookie。**注销只在当前入口生效**，不会同步到其他入口。
- **吊销（`RevokeDevice` / `tether-hub revoke`）**：在名册中签发移除声明，设备从名册移除后：
  1. 本入口立即删除该设备的旧 token，调用 `Auth.Cut` 取消其全部活跃请求的上下文，事件流与终端/预览/浏览器 WebSocket 立刻断开，后续任何携带其票据的请求均返回 `Unauthenticated`。
  2. 名册同步到其他入口后，其他入口立即执行同样的切断逻辑。

此外，静态前端资源在 `server/hub/webui/webui.go` 中对 `/assets/*` 设置 `Cache-Control: private, max-age=31536000, immutable`、对 `index.html` 设置 `no-cache`，避免公共缓存代理误缓存。来源 IP 提取逻辑（`clientAddr`）仅在 TCP 对端为 loopback（本机反代/隧道）时取 `X-Forwarded-For` 最右侧合法 IP，直连非 loopback 时忽略所有转发头；来源 IP 仅用于日志展示与限速，绝不参与鉴权决策。

## 免登录接口与代理安全边界

hub 的鉴权中间件（`server/hub/hub.go`）采用默认拒绝策略：除明确放行的公开路径外，所有 `/tether.*` 和 `/nodes/*` 请求都必须通过已登录设备票据校验。

### 免设备登录路径

| 路径 | 用途与自身防护 |
|---|---|
| `/tether.hub.v1.AuthService/*` | `Hello`、配对、登录、注销与 `Me`（`Me` 内部自行校验票据） |
| `/tether.hub.v1.PasswordTOTPService/*` | 通过已配置的地址设置密码和验证器并登录；单次请求体上限 **8 KiB** |
| `/tether.hub.v1.NodeEnrollmentService/*` | 反向节点/新入口注册与连接握手；单次请求体上限 **8 KiB**，带 IP 与全局限速 |
| `/tether.hub.v1.EntryService/*` | 入口间 `SyncRoster`；请求体上限 **4 MiB**，校验 ±5 分钟时间戳、绑定接收方公钥的 P-256 签名及名册内有效入口身份 |
| `GET /nodes-connect` | 反向节点 WebSocket 入口；Upgrade 前原子消费一次性 challenge（30 秒有效，单节点上限 8、全局 1024、单 IP 60 次/分）并验节点签名，Upgrade 后在 WS 内再跑钉住双方 P-256 公钥的双向 TLS 1.3（ALPN `tether-node-h2`） |
| 非 `/tether.` 且非 `/nodes/` 路径 | 内嵌的静态 Web UI 资源 |

### 代理层对外 403 列表与节点响应隔离

任何发往 `/nodes/{node}/<procedure>` 的客户端请求都经过 `server/hub/nodes/registry.go` 的两道隔离防线：

1. **禁止对外暴露的路径（直接返回 `403`）**：
   - `/nodes/{node}/internal/*`（防止客户端冒充智能体调用内部编排接口）
   - `SystemService/Shutdown`（仅允许节点本机属主通道 `run/node.sock` 关闭守护进程）
   - `SystemService/OpenControlBridge`（仅限 hub 自身与节点建立跨节点控制桥）
   - `SystemService/SyncRoster`（仅限 hub 自身与节点同步名册）
   - `SystemService/InstallBuild`（仅限 hub 自身给反向节点推送构建更新）
2. **凭证剥离与响应沙箱化**：
   - 转发请求给任何节点（含本机、SSH、反向节点）前，hub 一律删除 `Authorization` 和 `Cookie` 请求头，被攻陷的节点无法窃取用户的设备票据或 session cookie。
   - 节点返回响应后，hub 一律删除 `Set-Cookie` 与 `X-Tether-Token`（防止恶意节点篡改用户会话或下发伪造票据），并强制覆盖三项安全响应头：
     - `X-Content-Type-Options: nosniff`
     - `Content-Security-Policy: sandbox; default-src 'none'; img-src 'self' data:; media-src 'self'; style-src 'unsafe-inline'`
     - `Cross-Origin-Resource-Policy: same-origin`

   这确保即使某个节点被攻陷并通过 `/raw` 或 `/media` 返回恶意 HTML/JS，也无法在 hub 同源下执行脚本。

## 本机与智能体通道隔离

- **hub 管理通道**：`<data>` 目录权限为 `0700`，`admin.sock` 在其中创建，依靠操作系统用户隔离，不额外引入静态管理口令。
- **节点双 socket 隔离（`server/node/daemon.go`）**：
  - 属主通道 `~/.tether/node/run/node.sock`（`0600`）：服务 `attach`、`stop`、`tether-node admin`，只有经此通道进来的请求带有属主标记，才能调用 `SystemService.Shutdown` 或首次设定名册根。
  - 智能体编排通道 `~/.tether/node/orch/s.sock`（`0600`）：独立 `OrchHandler()` 只开放 `POST /internal/orch/{method}`（请求体上限 `2 MiB`），主通道与反向连接均不挂载该路由；同时守护进程把自身复制到 `orch/tether-node`（`0700`），沙箱内运行的智能体只需挂载 `orch/` 目录即可使用编排 CLI，触碰不到 `run/node.sock`、`state.db` 或 `node_key.pem`。
- **智能体会话 HMAC token（`server/node/session/token.go`）**：节点每次启动生成 32 字节随机内存密钥，为每个会话签发 `mc_<base64url(session|hop)>.<HMAC-SHA256>` 并通过 `TETHER_SESSION_TOKEN` 注入智能体进程。每次调用 `/internal/orch/*` 都经恒定时间校验，防止子进程伪造其他会话身份或篡改跨节点跳数（上限 `MaxCrossNodeHops = 1`）；只读会话与讨论室参与者还会被禁止发起任何写类编排操作。
- **桌面端本地代理**：`127.0.0.1:47801` 仅放行与自身匹配的 `Host` 和 `Origin`（防 DNS rebinding 与跨站请求），`/_desktop/*` 控制端点额外要求校验每次启动随机生成的 `X-Tether-Desktop-Secret`。

## 威胁模型：防什么、不防什么

理解以下边界比堆砌防御手段更重要：

### 防什么

- **未授权外网访问与暴力配对**：无有效票据无法访问任何节点或会话数据；配对与注册均有 3 分钟过期、并发与速率限制，节点注册额外要求手工核抄 6 位码。
- **跨站请求与 DNS Rebinding**：浏览器 cookie 带 `HttpOnly; SameSite=Strict`，WebSocket 校验 `Origin`，桌面端本地代理校验 `Host`、`Origin` 与随机 secret。
- **外层反代或局域网明文通道窃听反向节点**：反向节点在 WebSocket 内自带钉住双方 P-256 公钥的双向 TLS 1.3，即使走第三方隧道或 `--allow-insecure-http`，代理方也无法解密或篡改节点流量。
- **被攻陷的单个节点窃取用户凭据或攻击 hub 同源**：反向节点永远拿不到设备票据，代理剥离请求凭证并给节点响应强制加 CSP sandbox，且节点只能作为单个 `Node` 后端接入。
- **沙箱内被提示注入的智能体越权破坏节点**：沙箱只见 `orch/`，拿不到属主 socket，无法关闭守护进程，也不能伪造会话 ID 或跨节点无限递归委派。

### 不防什么

1. **入口对浏览器完全可信**：恶意入口可以直接向浏览器下发任意前端代码，执行已登录用户的全部操作；因此入口只能部署在你信任的机器上。
2. **多入口之间互相信任**：名册里的每个入口都能签入新设备/节点并签发通用票据；如果某个入口被攻破，需在其他入口将其移除，怀疑其已签入恶意成员时需在根入口执行 `tether-hub roster reset` 开新纪元。
3. **无沙箱智能体等同于节点本机属主**：节点守护进程与智能体同以当前普通用户身份运行，未启用沙箱的智能体可以直接读写本机文件和连接 `run/node.sock`；`orch/` 隔离防的是**沙箱内**智能体越权。
4. **每台已登录设备都是管理员**：没有多租户或细分角色，任何已登录设备都可批准配对、吊销设备、添加/批准节点和修改模型价格。
5. **批准节点即信任其跨节点编排能力**：已批准的节点可以通过控制桥向本机或其他在线节点发起一跳委派（`MaxCrossNodeHops = 1` 防的是成环，不限制单跳委派目标）。
6. **SSH 连接可被同用户复用**：非 Windows hub 启用了 `ControlMaster=auto` / `ControlPersist=10m`，hub 所在机器上的同用户其他进程可以复用 `<data>/ssh/` 里的控制连接。
7. **会话票据是 30 天持有者凭证**：一旦票据被窃取，在过期前可直接冒用；补救方式是在任一入口**吊销该设备**（仅执行 `Logout` 只在当前入口失效）。
8. **名册是最终一致的**：发生网络分区时，处于孤立状态的入口会延迟获知某设备或节点的移除事件；网络恢复并完成名册同步后会立刻切断其活跃连接。

## 报告安全漏洞

如果你发现了安全漏洞，请勿提交公开 issue，请通过 GitHub 仓库的 **Private vulnerability reporting** 私下报告。安全修复仅面向最新发布版本提供。
