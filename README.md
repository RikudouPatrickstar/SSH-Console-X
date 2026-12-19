# SSH 控制台（server-manager）

一个使用 Go 语言编写、通过浏览器使用的 SSH 工具。

项目下的服务器连接配置由项目成员共同维护：用户使用账号密码登录后，可以新增、编辑、删除服务器配置，并直接在浏览器中打开 SSH 终端。项目、用户、服务器连接配置全部持久化保存在本地文件中。

## 功能特性

- **项目与成员管理**
  - 首次启动通过引导页创建项目与首位管理员。
  - 管理员可以添加、删除项目成员，重置成员密码，调整成员角色（管理员 / 成员）。
  - 项目至少保留一名管理员，且不能删除或降级当前登录账号。
- **服务器连接配置**
  - 在项目下维护多台服务器的 SSH 连接信息：名称、主机地址、端口、SSH 用户名、认证方式、备注等。
  - 支持**密码认证**与**私钥认证**（支持带口令的加密私钥）。
  - 编辑时密码、私钥、口令留空表示保持原值。
  - 服务器列表支持前端即时搜索。
- **浏览器 SSH 终端**
  - 基于 WebSocket + xterm.js 的交互式终端，支持窗口自适应、复制粘贴、断开与重新连接。
  - 首次连接采用 TOFU（首次使用即信任）策略记录主机密钥指纹，后续连接自动校验，指纹不匹配时拒绝连接并提示可能存在的中间人攻击。
  - 主机地址或端口变化后自动清除旧指纹；也可以在编辑页面手动重置指纹。
- **安全设计**
  - 用户密码使用 bcrypt 哈希存储，不保存明文。
  - 服务器密码、私钥与私钥口令使用 AES-256-GCM 加密后写入配置文件。
  - 登录会话 Cookie 使用 `HttpOnly`、`SameSite=Lax`，HTTPS 下自动启用 `Secure`。
  - 所有表单均校验 CSRF 令牌；WebSocket 校验同源 `Origin`。
  - 页面设置 CSP、`X-Frame-Options`、`X-Content-Type-Options` 等安全响应头。
  - 配置文件与密钥文件权限均为 `0600`，配置采用临时文件加原子重命名写入。
- **全部中文界面**：界面文案、错误提示、日志与代码注释均使用简体中文。

## 技术栈

- Go（标准库 `net/http`、`html/template`、`embed`）
- [`golang.org/x/crypto/ssh`](https://pkg.go.dev/golang.org/x/crypto/ssh)：SSH 客户端
- [`golang.org/x/crypto/bcrypt`](https://pkg.go.dev/golang.org/x/crypto/bcrypt)：密码哈希
- [`github.com/gorilla/websocket`](https://github.com/gorilla/websocket)：WebSocket 通信
- xterm.js 5.5.0 与 @xterm/addon-fit 0.10.0（已内嵌到项目中，可离线使用）

## 快速开始

需要 Go 1.26 或更高版本。

```bash
# 直接运行（默认监听 :8080，数据保存在 ./data）
go run .

# 或编译后运行
go build -o server-manager .
./server-manager -addr :8080 -data ./data
```

启动后访问 <http://localhost:8080>：

1. 首次启动会自动跳转到初始化页面，填写项目名称与管理员账号密码。
2. 初始化完成后使用管理员账号登录。
3. 在「服务器」页面点击「新增服务器」，填写 SSH 连接信息。
4. 点击服务器行的「连接」按钮，即可在新标签页打开浏览器中的 SSH 终端。
5. 管理员可以在「成员管理」中为项目添加多个用户；所有成员都可以维护并使用项目中的服务器配置。

### 命令行参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-addr` | `:8080` | HTTP 监听地址，例如 `:8080`、`127.0.0.1:8080` |
| `-data` | `./data` | 数据目录，保存 `config.json` 与 `secret.key` |

## 使用说明

### 角色权限

| 角色 | 服务器配置（增删改查） | 使用 SSH 终端 | 成员管理 | 项目设置 |
| --- | --- | --- | --- | --- |
| 管理员 | 可以 | 可以 | 可以 | 可以 |
| 成员 | 可以 | 可以 | 不可以 | 不可以 |

### 主机密钥指纹

- 首次连接某台服务器时，系统会自动记录并信任该服务器的主机密钥指纹（`SHA256:...`），后续连接会校验指纹是否一致。
- 如果指纹不一致，终端会拒绝连接并显示已保存指纹与当前指纹。
- 如果确认服务器重装系统或更换了主机密钥，可在服务器编辑页面点击「清除指纹」，下次连接时会重新信任新的主机密钥。

### 数据持久化

数据目录默认是 `./data`，包含两个文件：

| 文件 | 说明 |
| --- | --- |
| `config.json` | 项目、用户、服务器连接配置。服务器密码、私钥与私钥口令字段使用 `enc:v1:` 前缀的加密文本保存。 |
| `secret.key` | 32 字节 AES-256-GCM 加密密钥，首次启动自动生成。 |

注意事项：

- `config.json` 与 `secret.key` 必须**成对备份**，缺少或替换 `secret.key` 将无法解密已保存的服务器密钥。
- 两个文件均不会提交到 Git（已在 `.gitignore` 中忽略 `data/`）。
- 登录会话仅保存在内存中，服务重启后需要重新登录；项目、用户与服务器配置不受影响。

## 安全建议

- 本工具默认以 HTTP 提供本地访问。部署到公网或不可信网络时，请在前面加一层 HTTPS 反向代理（Nginx、Caddy 等），并确保代理传递 `X-Forwarded-Proto: https`。
- 建议使用 `-addr 127.0.0.1:8080` 仅监听本机，再通过反向代理对外提供服务。
- 请妥善保护数据目录与备份文件，任何拿到 `config.json` 和 `secret.key` 的人都可能还原服务器凭据。
- 首次初始化后请及时登录并添加所需成员；项目初始化入口在初始化完成后会自动关闭。

## 项目结构

```text
.
├── main.go                         # 程序入口：参数解析、服务启动与优雅退出
├── go.mod / go.sum                 # Go 依赖
├── internal/
│   ├── auth/
│   │   ├── session.go              # 内存会话管理与 CSRF 随机令牌
│   │   └── session_test.go
│   ├── config/
│   │   ├── model.go                # 配置数据模型（项目、用户、服务器）
│   │   ├── store.go                # 配置读写、校验、密码哈希与业务操作
│   │   ├── secret.go               # AES-256-GCM 加解密与密钥管理
│   │   └── config_test.go
│   └── web/
│       ├── server.go               # 路由、中间件、安全响应头与模板渲染
│       ├── handlers_auth.go        # 初始化、登录、退出
│       ├── handlers_servers.go     # 服务器配置维护与项目设置
│       ├── handlers_users.go       # 成员管理
│       ├── terminal.go             # WebSocket 与 SSH 会话桥接、指纹校验
│       ├── web_test.go             # 认证、配置维护与 SSH 终端集成测试
│       ├── templates/              # 内嵌 HTML 模板
│       └── static/
│           ├── css/app.css         # 页面与终端样式
│           ├── js/app.js           # 表单交互、搜索与确认提示
│           ├── js/terminal.js      # 终端连接与交互逻辑
│           └── vendor/             # xterm.js 与 addon-fit（MIT）
├── .github/
│   └── workflows/build.yml         # GitHub Actions：测试、多平台编译打包与标签发布
├── .gitignore
└── README.md
```

## 开发与测试

```bash
# 运行全部测试（包含模拟 SSH 服务器的终端桥接测试）
go test ./...

# 格式化与静态检查
gofmt -l .
go vet ./...
```

## GitHub Actions 自动构建与发布

工作流文件位于 `.github/workflows/build.yml`，包含三个阶段：

1. **运行测试**：执行 `go vet ./...` 与 `go test ./...`。
2. **编译打包**：根据矩阵交叉编译各操作系统与架构的静态可执行文件（`CGO_ENABLED=0`），并附带 `README.md` 打包归档。
3. **发布版本**：当推送 `v*` 标签时，自动创建或更新 GitHub Release 并上传全部归档文件。

### 触发条件

- 推送到 `main` 或 `master` 分支；
- 提交拉取请求（只运行测试与编译，不发布）；
- 推送 `v*` 格式的标签（编译打包并发布 GitHub Release）；
- 在 GitHub Actions 页面手动触发（`workflow_dispatch`）。

### 构建矩阵

| 操作系统 | 架构 | 归档格式 | 归档示例 |
| --- | --- | --- | --- |
| Linux | amd64 | `.tar.gz` | `server-manager_v1.0.0_linux_amd64.tar.gz` |
| Linux | arm64 | `.tar.gz` | `server-manager_v1.0.0_linux_arm64.tar.gz` |
| Linux | arm (v7) | `.tar.gz` | `server-manager_v1.0.0_linux_armv7.tar.gz` |
| Linux | 386 | `.tar.gz` | `server-manager_v1.0.0_linux_386.tar.gz` |
| Linux | ppc64le | `.tar.gz` | `server-manager_v1.0.0_linux_ppc64le.tar.gz` |
| macOS | amd64 | `.tar.gz` | `server-manager_v1.0.0_darwin_amd64.tar.gz` |
| macOS | arm64 | `.tar.gz` | `server-manager_v1.0.0_darwin_arm64.tar.gz` |
| Windows | amd64 | `.zip` | `server-manager_v1.0.0_windows_amd64.zip` |
| Windows | arm64 | `.zip` | `server-manager_v1.0.0_windows_arm64.zip` |
| FreeBSD | amd64 | `.tar.gz` | `server-manager_v1.0.0_freebsd_amd64.tar.gz` |

- 标签构建时版本号为标签名；分支、拉取请求与手动触发时版本号为 `dev-<7 位提交号>`。
- 每次构建的归档会作为 Actions Artifact 上传并保留 14 天，可在对应工作流运行页面下载。
- 归档内包含可执行文件（Windows 为 `server-manager.exe`）与 `README.md`。

### 发布新版本

```bash
# 打标签并推送，即可触发自动编译打包与 GitHub Release 发布
git tag v1.0.0
git push origin v1.0.0
```

如果仓库或组织限制了 `GITHUB_TOKEN` 的默认权限，需要在仓库 `Settings → Actions → General → Workflow permissions` 中允许工作流拥有写入权限（Workflow 中发布任务已声明 `contents: write`）。

## 设计说明与当前范围

- 每次部署对应一个项目，项目信息可在「项目设置」中修改；项目下可添加多个用户与多台服务器。
- 终端提供的是交互式 Shell，不包含 SFTP 文件传输功能。
- 服务重启后登录会话失效，需要重新登录。
- 前端依赖已全部内嵌到二进制中，无需访问外网即可使用。

## 第三方组件

- xterm.js（MIT）
- @xterm/addon-fit（MIT）
- gorilla/websocket（BSD-2-Clause）
- golang.org/x/crypto（BSD-3-Clause）
