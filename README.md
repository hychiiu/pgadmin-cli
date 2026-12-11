<div align="center">

# 🐘 pgadmin-cli

**通过 pgAdmin 4 Web 访问 PostgreSQL 的单文件命令行工具**

只能经 pgAdmin 访问数据库、连不上 5432 端口？用 pgadmin-cli 在终端里浏览、查询，并安全地修改数据。<br>
输出稳定、可解析，也适合交给 AI Agent 使用：读操作自由，写操作必须由人审批。

[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![PostgreSQL](https://img.shields.io/badge/PostgreSQL-13%20%7C%2014-4169E1?logo=postgresql&logoColor=white)](https://www.postgresql.org/)
[![pgAdmin](https://img.shields.io/badge/pgAdmin%204-8.13-336791)](https://www.pgadmin.org/)
[![Platforms](https://img.shields.io/badge/platform-linux%20%7C%20macOS%20%7C%20windows-lightgrey)](#-安装)
[![Static binary](https://img.shields.io/badge/binary-static%2C%20CGO__ENABLED%3D0-success)](#-安装)

[特性](#-特性) •
[安装](#-安装) •
[快速开始](#-快速开始) •
[命令](#-命令一览) •
[安全模型](#️-安全模型) •
[AI Agent](#-给-ai-agent-的用法) •
[开发](#️-开发)

</div>

---

## ✨ 特性

<table>
<tr>
<td width="50%" valign="top">

### 🔍 读：放心交给脚本和 Agent

- 浏览库、表、列、索引、外键、触发器
- 只读查询在 `BEGIN READ ONLY` 中执行，**始终回滚**
- 用 **PostgreSQL 官方解析器**（libpg_query）分析语句，而不是正则表达式
- stdout 只输出数据（table / json / csv）
- 错误统一为 `error[CODE]` + `hint:`，退出码稳定

</td>
<td width="50%" valign="top">

### ✍️ 写：先预览，再由人审批

- 先演练：事务内真实执行一遍再回滚
- 预览影响行数、触发器、级联外键、修改前后对比
- 两次确认**只从控制终端读取**：确认词 + 写操作口令
- 用 ctid 指纹防止数据漂移，提交前再校验一次
- 支持按库加锁和 JSONL 审计日志

</td>
</tr>
</table>

> [!NOTE]
> 已验证环境：pgAdmin 4 **8.13**（服务端模式）+ PostgreSQL 13 / 14。目标生产环境为 PostgreSQL 14.9。

## 🧭 工作原理

```mermaid
flowchart LR
    U["👤 人 / 🤖 Agent"] -->|命令| T["pgadmin-cli"]
    T -->|"sqlguard<br/>(libpg_query)"| G{"只读？"}
    G -->|是| R["BEGIN READ ONLY<br/>→ 查询 → ROLLBACK"]
    G -->|否| W["演练 → 预览<br/>→ 人工审批 → COMMIT"]
    R --> P["pgAdmin 4<br/>Query Tool API"]
    W --> P
    P --> DB[("PostgreSQL")]
```

pgadmin-cli 用的是 pgAdmin Query Tool 的 HTTP 接口，与你在浏览器里使用 pgAdmin 走同一条路径。因此不需要数据库直连，也不需要 libpq。

## 📦 安装

### 下载预编译二进制

从 [Releases](https://github.com/hychiiu/pgadmin-cli/releases/latest) 页面下载对应平台的文件：

| 平台 | 文件 |
|---|---|
| Linux x86_64 | `pgadmin-cli-linux-amd64` |
| Linux arm64 | `pgadmin-cli-linux-arm64` |
| macOS Intel | `pgadmin-cli-darwin-amd64` |
| macOS Apple Silicon | `pgadmin-cli-darwin-arm64` |
| Windows x64 | `pgadmin-cli-windows-amd64.exe` |
| Windows ARM64 | `pgadmin-cli-windows-arm64.exe` |

**Linux / macOS**

```bash
# 以 macOS Apple Silicon 为例
curl -LO https://github.com/hychiiu/pgadmin-cli/releases/latest/download/pgadmin-cli-darwin-arm64
curl -LO https://github.com/hychiiu/pgadmin-cli/releases/latest/download/SHA256SUMS
shasum -a 256 -c SHA256SUMS --ignore-missing      # Linux 上用 sha256sum -c

chmod +x pgadmin-cli-darwin-arm64
sudo mv pgadmin-cli-darwin-arm64 /usr/local/bin/pgadmin-cli
# macOS：二进制未签名，首次运行前需去掉隔离属性
xattr -d com.apple.quarantine /usr/local/bin/pgadmin-cli
pgadmin-cli version
```

**Windows（PowerShell）**

```powershell
# 以 Windows x64 为例；ARM64 设备把 amd64 换成 arm64
$dir = "$env:LOCALAPPDATA\Programs\pgadmin-cli"
New-Item -ItemType Directory -Force $dir | Out-Null
Invoke-WebRequest https://github.com/hychiiu/pgadmin-cli/releases/latest/download/pgadmin-cli-windows-amd64.exe -OutFile "$dir\pgadmin-cli.exe"
(Get-FileHash "$dir\pgadmin-cli.exe" -Algorithm SHA256).Hash   # 与 SHA256SUMS 中的值比对

# 加入当前用户的 PATH（新开一个终端后生效）
[Environment]::SetEnvironmentVariable("Path", [Environment]::GetEnvironmentVariable("Path", "User") + ";$dir", "User")
pgadmin-cli version
```

> [!TIP]
> Windows 上状态目录为 `%USERPROFILE%\.pgadmin-cli`。审批类命令（`approve`、`guard init`、`unlock`）需要在交互式控制台中运行，例如 Windows Terminal、PowerShell 或 cmd。

### 从源码构建

需要 Go 1.26 或更高版本：

```bash
git clone https://github.com/hychiiu/pgadmin-cli.git
cd pgadmin-cli
go test ./...
scripts/build.sh                 # 交叉编译 linux/darwin/windows × amd64/arm64 到 dist/，附 SHA256SUMS
VERSION=1.0.0 scripts/build.sh   # 指定版本号
```

二进制是静态编译的（`CGO_ENABLED=0`），不依赖 libpq 或 glibc 版本。SQL 解析器（libpg_query 的 wasm 版本，通过 [`wasilibs/go-pgquery`](https://github.com/wasilibs/go-pgquery) 引入）已内置在二进制中。

## 🚀 快速开始

```bash
# 1. 登录 pgAdmin（只保存会话 cookie，不保存密码；只尝试一次，避免 pgAdmin 锁账号）
pgadmin-cli auth login --url https://pgadmin.example.com --email me@example.com
#    自签名证书加 --insecure；需要绕过代理加 --no-proxy（这两项会被记住）

# 2. 查看可用的库。服务器未连接时，传入服务器名并交互输入数据库密码
pgadmin-cli dbs
pgadmin-cli dbs 'Prod PG'                # 连接后在本次登录会话内保持
pgadmin-cli use 'Prod PG/crm'            # 设为默认库，之后可省略 -d

# 3. 浏览与查询
pgadmin-cli tables 'sales.*'
pgadmin-cli describe sales.t_order
pgadmin-cli query "select * from sales.t_order where status = 1" --limit 50
pgadmin-cli query -f json --file report.sql

# 4. 一次性初始化写操作口令（必须由人在终端里执行）
pgadmin-cli guard init

# 5. 写操作：先预览，再两次确认后提交
pgadmin-cli exec "update sales.t_order set status = 7 where id in (10, 11)"
```

<details>
<summary><b>🔐 SSO / MFA 登录</b></summary>

<br>

先在浏览器里登录，再导入浏览器的会话。pgAdmin 会把会话绑定到 User-Agent，所以还要传浏览器的 UA：

```bash
pgadmin-cli auth set-cookie '<pga4_session 的值>' --user-agent '<在 DevTools 控制台执行 navigator.userAgent 得到的值>'
```

</details>

## 📖 命令一览

| 命令 | 说明 |
|---|---|
| `auth login / set-cookie / status / logout` | 登录、导入浏览器会话、查看状态、退出 |
| `dbs [server]` | 列出 pgAdmin 中注册的服务器和库，`target` 列即 `-d` 的取值 |
| `use 'Server/db'` / `use --clear` | 设置或清除默认库 |
| `tables [pattern] [-s schema]` | 列出表、视图等，包含估算行数、大小和注释 |
| `describe <table>` | 列、约束、索引、被引用的外键、触发器、视图定义 |
| `query <sql>` | 一条只读语句（SELECT / WITH / EXPLAIN / SHOW / VALUES） |
| `exec <sql> [--dry-run]` | 一条 INSERT / UPDATE / DELETE / DDL，先预览，再确认提交 |
| `approve <plan-id>` | **仅限人工**：确认并提交 Agent 生成的写计划 |
| `plans ls / show / rm` | 查看或删除待审批的计划 |
| `guard init / passwd / status` | 设置或修改写操作口令，查看护栏状态 |
| `lock / unlock [Server/db]` | 冻结某个库的写操作（解锁需要口令） |
| `help [cmd]`、`help agent`、`help exit-codes` | 帮助信息 |

**通用参数**

| 参数 | 说明 |
|---|---|
| `-d 'Server/db'` | 目标库 |
| `-f table\|json\|csv` | 输出格式 |
| `--limit N` | query 默认 100 行，最多 10000 行 |
| `--timeout 30s` | 语句超时 |

SQL 可以用以下任一方式传入：参数、`--file F`、stdin。

## 📤 输出约定

为了方便脚本和 Agent 解析：

- **stdout 只输出数据。**
  - table 格式：结果被截断时，最后一行是 `... truncated at N rows`。
  - json/csv 格式：截断提示写到 stderr，保证 stdout 可以直接解析。
- json 输出保留列顺序。数字（含 bigint、numeric）输出为 JSON 数字，json/jsonb 列原样嵌入为 JSON；重名列依次命名为 `a`、`a-2`。
- stderr 输出格式：

  ```
  error[SQL_ERROR]: relation "no_such" does not exist (SQLSTATE 42P01)
    LINE 1: select * from no_such
                          ^
  hint: check table/column names with `pgadmin-cli tables` / `describe`
  ```

<details>
<summary><b>🔢 退出码</b></summary>

<br>

| 退出码 | 含义 |
|---|---|
| `0` | 成功 |
| `1` | 参数或配置错误 |
| `2` | pgAdmin 登录态问题 |
| `3` | SQL 错误 |
| `4` | 被护栏拦截，或需要人工确认 |
| `5` | 连接问题 |
| `6` | 超时或被中断 |
| `7` | 提交结果未知（`COMMIT_UNKNOWN`）：变更可能已生效，先核实数据，不要重试 |

完整列表见 `pgadmin-cli help exit-codes`。

</details>

## 🛡️ 安全模型

### 写操作流程

```mermaid
sequenceDiagram
    autonumber
    participant A as 🤖 Agent / 脚本
    participant T as pgadmin-cli
    participant H as 👤 人（终端）
    participant DB as PostgreSQL（经 pgAdmin）

    A->>T: exec 'UPDATE ... WHERE ...'
    T->>T: sqlguard 解析与硬规则检查
    T->>DB: BEGIN → 演练 → ROLLBACK
    DB-->>T: 影响行数、样本数据、ctid 指纹
    T-->>A: 预览 + 计划 id（退出码 4，CONFIRM_REQUIRED）
    A-->>H: 展示预览，请人审批
    H->>T: approve <id>
    T->>DB: 重新演练，校验指纹
    T->>H: 确认 1（yes / 表名）+ 确认 2（写操作口令）
    T->>DB: BEGIN → 再次校验 → 执行 → COMMIT
```

### 读操作（query / tables / describe）

1. 先用 PostgreSQL 官方解析器生成语法树，只放行只读语句。以下情况一律拒绝：
   - 多条语句
   - `SELECT ... FOR UPDATE`
   - 可写 CTE
   - 对写语句做 `EXPLAIN ANALYZE`
   - 有副作用的函数（`pg_terminate_backend`、`lo_*`、`dblink`、`pg_read_file` 等）
2. 在 `BEGIN READ ONLY` 中执行，设置 statement_timeout、lock_timeout，并固定 `standard_conforming_strings = on`（与解析器一致，避免服务端对语句的切分不同），结束后**始终 ROLLBACK**。即使解析判断漏过，也会被数据库以 25006 拒绝（例如 `nextval`）。

### 写操作（exec / approve）

1. **硬规则**，任何参数都不能绕过：
   - 一次只能执行一条语句。
   - UPDATE/DELETE 必须带 WHERE，且不能是常量表达式（如 `WHERE true`、`WHERE 1=1`）。`id IS NOT NULL` 这类恒真条件无法识别，由 `--max-rows` 兜底。
   - 影响行数超过 `--max-rows`（默认 100）时拒绝。
   - 禁止以下操作：DATABASE/ROLE 级 DDL、ALTER SYSTEM、COPY、DO、CALL、VACUUM、SET、LOCK、事务控制语句、CONCURRENTLY、危险函数。
2. **预览**：语句在事务中真实执行一遍后回滚。展示内容包括：
   - 影响行数和风险等级
   - 会触发的触发器、`ON DELETE CASCADE` 外键、依赖的视图
   - DROP/TRUNCATE 将删除的行数和占用大小
   - 样本数据：UPDATE 展示按主键对齐的修改前后对比，DELETE 展示将删除的行，INSERT 展示将插入的行
3. **二次确认**，只从控制终端读取（Unix 为 `/dev/tty`，Windows 为控制台 `CONIN$`），参数、环境变量和 stdin 都无法代替：
   - 确认 1：LOW 风险输入 `yes`；HIGH 风险（DDL、超过 100 行或存在级联删除）输入表名。
   - 确认 2：输入写操作口令。口令独立于 pgAdmin 和数据库密码，本地只保存 argon2id 哈希；连续输错 3 次锁定 5 分钟。直接回车或按 Ctrl-C 会取消，不计为输错。
4. **防漂移**：
   - 预览时记录目标行的 ctid 集合指纹。
   - approve 时先重新演练；提交前在同一事务里再次校验指纹和影响行数。任何一项不一致都会整体回滚，并返回 `PLAN_DRIFT`。
   - 计划文件只取 SQL 和目标库；风险等级、语句类型和确认词都按重新演练的结果计算。字段越界的计划会被丢弃（`PLAN_INVALID`）。
   - 如果 COMMIT 已发出但没有收到应答（网络中断、超时），返回 `COMMIT_UNKNOWN`（退出码 7），不会声称已回滚。
5. **无终端时**（Agent 调用）：只生成计划，以退出码 4 和 `CONFIRM_REQUIRED` 返回计划 id，由人在终端执行 `pgadmin-cli approve <id>`。计划单次有效，30 分钟后过期。
6. **按库加锁**：`lock 'Prod/crm'` 可冻结某个库的所有写操作（包括 `--dry-run` 演练），不需要口令；解锁需要口令。
7. **审计**：所有写相关事件追加记录到 `~/.pgadmin-cli/audit.log`（JSONL 格式），包括 `plan_created`、`committed` / `commit_failed` / `commit_unknown`、`plan_invalid`、`drift`、`rejected`、`passphrase_failed`、`lock` / `unlock`。

> [!WARNING]
> **演练并非无副作用。** 它会获取与正式执行相同的锁（`ALTER TABLE`、`CREATE INDEX` 等 DDL 可能在 `--timeout` 内持锁并重写或扫描整表），会触发触发器、消耗序列值；事务外的副作用（如触发器里调用 dblink）不会被回滚。

> [!IMPORTANT]
> **护栏的边界**
> - 护栏防的是 Agent 误操作和越权，**防不住**拥有同一系统账号完整 shell 权限、并且存心绕过的程序（例如它可以自己去调 pgAdmin 接口，或用 `PGADMIN_CLI_HOME` 指向一个它自己设置了口令的状态目录）。对生产库，建议在 pgAdmin 中给 Agent 使用**只读数据库账号**，或者对生产库执行 `lock`。
> - 数据库实际权限以 pgAdmin 中该服务器配置的数据库用户为准。

## 🤖 给 AI Agent 的用法

仓库自带一个 Agent Skill：[`skills/pgadmin-cli/`](skills/pgadmin-cli/SKILL.md)。它包含使用规则、标准流程、命令参考和错误码处理方式。把这个目录放进 Agent 的 skills 目录即可（例如 Claude Code 的 `~/.claude/skills/pgadmin-cli/`），也可以从 Releases 下载 `pgadmin-cli-skill.zip`。

执行 `pgadmin-cli help agent` 查看命令行内置的说明。要点如下：

```text
auth status → dbs -f json → tables/describe -f json → query -f json
exec '<写语句>' → 退出码 4 + CONFIRM_REQUIRED：属于正常结果。把预览展示给用户，
请用户在终端执行 `pgadmin-cli approve <id>`。Agent 无法也不应尝试自行批准。
遇到错误时先看 error[CODE]，再按 hint: 行处理。LOGIN_FAILED 时不要循环重试。
```

## ⚙️ 配置

<details open>
<summary><b>环境变量</b>（适用于非交互环境）</summary>

<br>

| 环境变量 | 用途 |
|---|---|
| `PGADMIN_URL` | pgAdmin 地址 |
| `PGADMIN_EMAIL`、`PGADMIN_PASSWORD` | 会话过期后自动重新登录。同一组凭据失败过一次后不再重试 |
| `PGADMIN_DB` | 目标库 |
| `PGADMIN_DB_PASSWORD_<SERVER>`、`PGADMIN_DB_PASSWORD` | 数据库密码 |
| `PGADMIN_CLI_HOME` | 状态目录，默认 `~/.pgadmin-cli`。权限为 0700，其中的文件为 0600 |
| `PGADMIN_CLI_DEBUG=1` | 把每个请求的方法、路径、状态码和响应片段输出到 stderr |

</details>

<details>
<summary><b>状态文件</b>（<code>~/.pgadmin-cli/</code>）</summary>

<br>

| 文件 | 内容 |
|---|---|
| `config.json` | URL、邮箱、默认库 |
| `session.json` | 会话 cookie |
| `guard.json` | 口令哈希、锁定的库 |
| `plans/` | 待审批的计划 |
| `audit.log` | 审计日志 |

多个命令并发执行时，通过文件锁串行使用同一个 pgAdmin 会话。

</details>

## 🛠️ 开发

```bash
go test ./...          # 单元测试
go vet ./...
scripts/build.sh       # 交叉编译到 dist/
```

**冒烟测试**：只做只读操作，exec 仅以 `--dry-run` 运行：

```bash
pgadmin-cli auth login --url ... --email ...
PGADMIN_DB_PASSWORD=... scripts/smoke.sh 'Server/db' schema.some_table   # PGADMIN_CLI=路径 可指定二进制
```

**排查与 pgAdmin 的交互问题**：设置 `PGADMIN_CLI_DEBUG=1`。

> [!CAUTION]
> 不要拿 CLI 的会话 cookie 去别的客户端（如 curl）里用，pgAdmin 会因 User-Agent 不一致而销毁该会话。

<details>
<summary><b>项目结构</b></summary>

<br>

```text
.
├── main.go
├── internal/
│   ├── app/        # 命令实现、参数解析、错误码、写操作流程
│   ├── sqlguard/   # 基于 libpg_query 的语句分类与改写
│   ├── pgadmin/    # pgAdmin 4 Web / Query Tool 客户端
│   ├── state/      # 配置、会话、计划、护栏、审计日志
│   ├── output/     # table / json / csv 渲染
│   └── tty/        # 只从控制终端读取人工输入
├── skills/
│   └── pgadmin-cli/ # 给 AI Agent 的 Skill（SKILL.md + references）
└── scripts/        # build.sh、smoke.sh
```

</details>

## ⚠️ 已知限制

- 解析器基于 PostgreSQL 17 语法。语句用到比服务器版本更新的语法时（如 PG15 的 `MERGE`、`NULLS NOT DISTINCT`，PG16/17 的 SQL/JSON 函数），会在发送前以 `UNSUPPORTED_SYNTAX`（退出码 3）拒绝，并提示改写方式。只体现在词法层面的新写法（如 PG16 的数字下划线 `1_000`）无法提前识别，仍由服务端报语法错误；结果同样是拒绝执行。
- query 限制行数时，只在原文末尾追加 `LIMIT`，或原地替换已有的 `LIMIT` 数值；exec 演练时同样只在末尾追加 `RETURNING`。因此服务端报错中的 `LINE` 行号和位置与你写的 SQL 一致。少数无法原地处理的写法（如语句本身已带 `RETURNING`）会退回到重新生成 SQL，此时位置可能与原文不同。
- 不支持多语句脚本或事务块。需要多步变更时，请拆成多次 exec，或由 DBA 执行。
- macOS 二进制未做公证签名，需要执行上文的 `xattr` 命令。

## 🙏 致谢

pgadmin-cli 建立在这些优秀的项目之上：

- [libpg_query](https://github.com/pganalyze/libpg_query) / [pg_query_go](https://github.com/pganalyze/pg_query_go)：把 PostgreSQL 官方解析器做成可复用的库
- [wasilibs/go-pgquery](https://github.com/wasilibs/go-pgquery) 与 [wazero](https://github.com/tetratelabs/wazero)：以 WebAssembly 方式运行解析器，不需要 CGO
- [golang.org/x/term](https://pkg.go.dev/golang.org/x/term) 与 [golang.org/x/crypto/argon2](https://pkg.go.dev/golang.org/x/crypto/argon2)
- [pgAdmin 4](https://www.pgadmin.org/)

<div align="center">
<sub>Built for people who can only reach their database through pgAdmin. 🐘</sub>
</div>
