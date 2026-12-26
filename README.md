# SendDock

多设备加密传输文件。SendDock 支持自托管中转、离线投递、加密收件箱和全局传输管理。

核心服务和客户端共用 Go 程序，界面使用本地打包的 Vue 静态资源。macOS 桌面用 AppKit 与 WKWebView。Windows 和 Linux 桌面在本机浏览器中运行。Linux 无桌面模式使用相同的命令行程序。

**0.3.0 支持在「中转服务器」里迁移整个设备组、修改域名和迁回原服务器。** 配对关系、任务、待收密文及已确认的上传进度一起迁移。设备私钥和本机收件箱留在原设备。请先阅读[迁移和恢复步骤](docs/MIGRATION.md)。

## 工程入口

| 位置 | 职责 |
| --- | --- |
| `cmd/senddock` | 命令行、桌面启动、客户端进程锁、服务开关 |
| `internal/hub` | 配对、签名设备名单、暂存、进度、限时安装包下载和迁移交接 |
| `internal/client` | 配对审批、密文队列、续传、签收、离线导出 |
| `internal/proto` | 数据类型、签名和请求验证、路径检查 |
| `internal/vault` | 本机加密保险库、macOS 钥匙串和系统验证 |
| `internal/ui` 与 `web` | 随机回环端口上的本机界面及其前端源码 |
| `deploy` | systemd、Nginx 及可选 Docker Compose |
| `scripts`、`tests` | 应用打包、安装脚本与端到端测试 |

桌面按本机进程保存解锁状态。手动锁定或退出后重新验证，关窗、切换应用和闲置会保留当前状态。收件只保存密文，主动确认导出时使用当前解锁会话，批准或撤销设备、手动切换中转等管理操作另行验证。命令行每次启动独立验证。

使用限制、安全模型和恢复边界请阅读 [安全设计](docs/SECURITY.md)。

## 直接编译

版本锁定为 Go 1.27.5 或兼容的新版本。前端静态产物已嵌入代码目录，只有更改前端才需安装 Node 和 npm 依赖。依赖使用 go.sum 和 package-lock.json 校验。Mac 原生身份验证构建需要 Xcode 命令行工具和 cgo。

```bash
go mod download
go mod verify
go build -trimpath -o ./senddock ./cmd/senddock
./senddock help
```

修改前端后请先执行以下命令，再编译 Go 程序。

```bash
(cd web && npm ci && npm run build)
```

## 在新机器自托管

1. 为服务创建独立非登录用户 `senddock`。准备专用的空数据目录，权限 0700。使用本地磁盘持久化 SQLite、服务身份和密文目录，避免在同一目录并发运行多个服务。不要为已有信任组意外创建新的数据目录。
2. 在服务机启动回环服务。以下示例使用独立数据目录，限制总暂存量、单文件、预留空间和历史时间。

```bash
umask 077
./senddock hub --data ./data/live --listen 127.0.0.1:8787 \
  --quota-gib 2 --file-gib 1 --reserve-mib 2048 \
  --retention 168h --history 168h
```

3. 把可信 HTTPS 反向代理配置到该回环地址。必须正确转发 HEAD、PATCH、Range、Authorization、Upload-Offset、Tus-Resumable 和自定义签名请求头。Nginx 示例将 `deploy/nginx/senddock-limits.conf` 放在 http 块，`deploy/nginx/senddock.conf` 放在现有 HTTPS server 块。配置测试成功后平滑重载。示例只在 `/senddock/` 接受 TLS 1.3，并去掉路径前缀再转发。不要将 8787 暴露到公网。
4. 新建独立设备组时，服务端本地 `pair-code` 用于第一个管理员，15 分钟有效。若要迁入已有设备组，请直接以空白服务作为[迁移目标](docs/MIGRATION.md)，不要在目标上另配管理员。请在可信管理电脑创建身份，通过标准输入读入初始化码。不要在服务端创建管理员再复制钥匙到其他电脑。生产服务器不应持有客户端私钥。

```bash
./senddock pair --bootstrap-owner --server https://your-host.example/senddock --name '主力 Mac'
./senddock desk
```

如果还没有任何设备且初始化码已过期，服务器本机使用 `senddock hub-invite --data ./data/live --owner` 签发新码。管理员激活后该命令会拒绝再发码。后续设备通过管理员桌面「我的设备」加入。CLI 管理员可用 `invite --json` 查看两个码、用 `requests` 列出申请、用 `approve 设备ID "完整指纹"` 批准。请勿把生成的验证码放进日志。

5. 启用下载入口时，添加 `--client-dir /opt/senddock/installers` 并把六种指定文件名的发布包放到该只读目录，和数据目录分离。服务端下载入口不会枚举任意路径。留空关闭安装包下载。
6. systemd 单元文件在 `deploy/systemd`。本机部署路径为 `/opt/senddock/bin/senddock`，示例环境文件安装到 `/etc/senddock/hub.env`，先创建只读安装包目录。可选的 `docker compose -f deploy/compose.yaml up -d --build` 仅将容器端口发布到主机回环，需外部 TLS 代理。Compose 示例未启用安装包入口，使用独立卷。不要和已运行的同端口服务并行启动。

## 切换中转服务器

在 **中转服务器 → 添加服务器** 填入 HTTPS 地址，可选填指向同一服务的 Tailscale 入口。核对目标机器上 `senddock hub-info --data 数据目录` 打印的指纹，选择 **准备迁移**。管理员完成身份验证后，客户端经本机分块转送密文，所有已配对的新版设备跟随签名更新地址。目标已有独立设备时拒绝覆盖。更换同一服务的域名无需复制数据。

保留旧入口到所有设备都已确认。旧地址无法访问时，在离线设备上导入管理员的签名迁移凭证。要迁回，需新旧中心都可访问。详见[迁移管理、命令行和故障恢复](docs/MIGRATION.md)。

## Linux 无桌面

```bash
./senddock pair --server https://your-host.example/senddock --name '构建服务器'
./senddock agent
```

身份验证、配对码和本机口令通过终端或标准输入读取。另开终端运行 `devices`、`send --to '目标设备' ./文件`、`status`、`pause`、`resume`、`archive` 和 `export --out ./明文导出 任务ID`。发送目录会打包为 ZIP。`--enqueue` 仅写入本机加密队列，需另有 agent、desk 或运行 `flush`。首次申请过期或被拒后可使用 `reapply`。每台电脑仅使用一个独立身份，同一目录不能同时运行 agent 和 desk。

Linux 安装脚本仅放置个人程序、桌面文件和可选的 systemd 用户单元。无人值守示例需要支持 `LoadCredentialEncrypted=` 的用户管理器，以及由你在该主机上准备并保护的加密凭据 `~/.config/senddock-credentials/agent.cred`，凭据名 `senddock-pass`。如果系统不支持，直接在终端运行 agent 并手动解锁。请勿明文写入口令到环境变量、启动命令或单元文件。系统自动解锁会扩大受信任范围，请按实际需要选择。

## 发布与复核

在安装完整 Xcode、Go、Node 和 Python 3 的 Mac 上执行。输出目录必须尚不存在。可选的 `DEFAULT_SERVER` 仅预填公开地址，不能包含登录信息。通用构建不需要设置。

```bash
bash scripts/release.sh dist/new-build
```

默认不分发测试体验应用。Mac 为本机临时签名，未做 Apple 公证。Windows 为个人未签名程序。生产使用前请确认发布包的校验来源。Linux 和 Windows 可在本平台单独编译 Go 程序。打包器只读取明确列出的文件，不把用户主目录、收件箱、SSH 助手或已配对配置打入安装包。

```bash
go vet ./...
go test -race -count=1 ./...
go mod verify
go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
node --test web/src/model.test.js
(cd web && npm audit --registry=https://registry.npmjs.org)
python3 tests/e2e_cli.py ./senddock
python3 tests/relay_cli.py ./senddock
docker compose -f deploy/compose.yaml config --quiet
```

测试使用临时目录和独立身份，包含迁出与迁回、地址变更、中断恢复、离线凭证、分块中断、服务重启、丢失签收回执、多人投递、目录打包、同名保护、撤销、过期、错误口令、设备公钥变化、重复请求、文件名保密、跨设备解锁隔离、离线连续导出、单独验证设备授权、手动锁定和退出后重启。Go 版本选择依据 [Go 安全修复发布记录](https://go.dev/doc/devel/release#go1.27.0)。以后更新依赖需重新执行构建、校验和回归测试。


桌面回归可以在独立的临时 Chrome 环境运行。以下命令在 Mac 上使用默认 Chrome，其他安装位置可通过 `CHROME_BIN` 指定。测试只连接独立回环服务，自动创建临时身份，不读取正式配置。最后的数字是实际闲置秒数，省略时用一秒，并额外将浏览器时钟推进六分钟。

```bash
npm install --prefix .build/browser-test --no-save --ignore-scripts --no-package-lock playwright-core@1.58.2
NODE_PATH="$PWD/.build/browser-test/node_modules" python3 tests/desktop_session.py ./senddock 316
NODE_PATH="$PWD/.build/browser-test/node_modules" python3 tests/relay_session.py ./senddock
```

使用 `python3 tests/relay_cli.py ./senddock --previous /path/to/previous/senddock` 可验证旧服务原地升级后，迁出、离线导入、签收、迁回和明文导出的全流程。

用 `python3 tests/e2e_cli.py ./senddock --previous /path/to/previous/senddock` 验证旧版创建的身份及发出的文件能被新版使用。两份测试保险库应与升级前逐字节一致。
