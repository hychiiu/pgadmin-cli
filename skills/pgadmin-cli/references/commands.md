# pgadmin-cli 命令参考

本文件依据 `pgadmin-cli help <command>` 整理。如果与当前安装的版本有出入，以 `pgadmin-cli help` 的输出为准。

## 全局参数

所有命令都可以使用以下参数：

| 参数 | 说明 |
|---|---|
| `--url URL` | pgAdmin 地址。依次取该参数、`$PGADMIN_URL`、上次保存的地址 |
| `--insecure` | 跳过 TLS 证书校验（pgAdmin 使用自签名证书时） |
| `--no-proxy` | 访问 pgAdmin 时不走 HTTP(S)_PROXY |
| `--timeout DUR` | 语句超时，默认 30s，可设范围 1s–1h |
| `-h, --help` | 显示命令帮助 |

大多数命令还支持：

| 参数 | 说明 |
|---|---|
| `-d 'Server/db'` | 目标库。只写服务器名时使用该服务器的维护库 |
| `-f table\|json\|csv` | 输出格式 |

SQL 输入方式（适用于 `query` 和 `exec`），以下三种只能选一种：

1. 引号包起来的参数：`query "select 1"`
2. 文件：`--file q.sql`。`--file -` 表示从 stdin 读取
3. 管道：`cat q.sql | pgadmin-cli query`

无论用哪种方式，内容都必须是**一条**语句。末尾的分号和注释不影响。

## 会话

| 命令 | 说明 | Agent 能否执行 |
|---|---|---|
| `auth status` | 查看 URL、登录状态、默认库、写护栏状态 | ✅ |
| `auth login [--url U] [--email E] [--password-stdin]` | 登录。只尝试一次，只保存会话 cookie，不保存密码 | ❌ 请用户执行 |
| `auth set-cookie '<pga4_session>' --user-agent '<浏览器UA>'` | 导入浏览器会话，用于 SSO/MFA 登录 | ❌ 请用户执行 |
| `auth logout` | 退出登录 | 仅在用户要求时执行 |

## 浏览（只读）

| 命令 | 说明 |
|---|---|
| `dbs [server] [-f json]` | 列出 pgAdmin 中保存的服务器和库。JSON 字段：`server`、`database`、`status`、`target`。每次执行都实时查询，不读缓存 |
| `use 'Server/db'` / `use` / `use --clear` | 设置、查看、清除默认库。会修改用户配置，需征得用户同意 |
| `tables [pattern] [-s schema] [--limit N]` | 列出表、分区表、视图、物化视图、外部表，默认最多 1000 个。JSON 字段：`schema`、`name`、`type`、`est_rows`、`size`、`comment`。pattern 不区分大小写，`*` 和 `%` 为通配符，`sales.*` 表示 sales schema 下的全部对象 |
| `describe <table>` | 显示列（类型、是否可空、默认值、注释）、约束、索引、引用该表的外键、触发器，视图还会显示定义。`-f json` 输出一个对象，包含以上所有部分；`-f csv` 只输出列清单 |

## 查询（只读）

```
pgadmin-cli query '<sql>' [-d Server/db] [--limit N] [-f table|json|csv] [--file F]
```

- 只能执行一条只读语句：SELECT、WITH … SELECT、VALUES、TABLE、EXPLAIN、SHOW。
- 执行方式：在 `BEGIN READ ONLY` 中执行，带 statement_timeout 和 lock_timeout，最后始终回滚。
- 会被拒绝的语句：
  - 写语句、多条语句
  - `FOR UPDATE`
  - 可写 CTE
  - 对写语句执行 EXPLAIN ANALYZE
  - 有副作用的函数（pg_terminate_backend、lo_*、dblink、pg_read_file 等）
- `--limit N`：默认 100，最大 10000。CLI 会给顶层 SELECT 注入 LIMIT，避免返回超量数据。超出时：
  - table 格式：stdout 最后一行为 `... truncated at N rows`
  - json/csv 格式：该提示写到 stderr
- 各输出格式：
  - table：按列对齐，NULL 显示为 `NULL`，换行符转义为 `\n`
  - json：对象数组，列顺序保持不变，数值和 json 类型保留原类型
  - csv：遵循 RFC 4180，NULL 输出为空字段

## 写操作

```
pgadmin-cli exec '<sql>' [-d Server/db] [--dry-run] [--max-rows N] [--preview-rows N] [-f table|json] [--file F]
```

- 每次执行一条 INSERT、UPDATE、DELETE 或允许的 DDL。
- 执行前都会先预览：在事务中实际执行一次，然后回滚。
- 加 `--dry-run` 时只做预览，不生成计划，也不要求先初始化写护栏。但演练会真实执行语句再回滚：会加锁、触发触发器、消耗序列值；库被 `lock` 时演练同样会被拒绝（`DB_LOCKED`）。
- 不加 `--dry-run` 时：
  - 在无终端环境（Agent）中：保存计划，以退出码 4 和 `CONFIRM_REQUIRED` 退出，然后由人执行 `approve`。
  - 在终端中：直接进入两次确认。
- 参数：
  - `--max-rows N`：最大影响行数，默认 100，最大 10000。**未经用户同意不要调大。**
  - `--preview-rows N`：预览中展示的样本行数，默认 20，范围 0–1000。
- 风险等级：
  - HIGH：DDL、影响行数超过 100、或涉及 ON DELETE CASCADE。批准时需输入表名。
  - LOW：其他情况。批准时输入 `yes`。
- `-f json` 预览输出的字段：

  | 字段 | 说明 |
  |---|---|
  | `target` | 目标库 |
  | `statement` | 执行的语句 |
  | `class`、`kind`、`objects` | 语句分类、操作类型、涉及的对象 |
  | `rows`、`max_rows` | 预计影响行数、行数上限 |
  | `risk` | 风险等级 |
  | `warnings` | 警告信息 |
  | `sample`、`sample_note` | 样本数据及说明 |
  | `plan_id`、`expires_at`、`approve_command` | 计划 id、过期时间、批准命令 |

| 命令 | 说明 | Agent 能否执行 |
|---|---|---|
| `approve <plan-id>` | 重新演练 → 漂移检测 → 两次确认 → 提交。风险等级和确认词按重新演练的结果计算，不取计划文件里的值 | ❌ 只能由人执行 |
| `plans [ls] [-f json]` | 列出待审批计划（会顺带清理已过期的） | ✅ |
| `plans show <id>` | 先输出重新解析的语句，再输出创建计划时记录的预览（标注为未验证） | ✅ |
| `plans rm <id>` | 删除计划 | 仅限删除自己创建、且确认不再需要的计划 |

计划只能使用一次，30 分钟后过期。

## 护栏（只能由人执行）

| 命令 | 说明 |
|---|---|
| `guard init` / `guard passwd` | 设置或修改写操作口令。口令只从终端读取 |
| `guard status` | 查看护栏状态（Agent 可以执行） |
| `lock [Server/db]` | 冻结某个库的写操作，包括 `--dry-run` 演练 |
| `unlock [Server/db]` | 解除冻结，需要输入口令 |

## 环境变量

| 变量 | 用途 |
|---|---|
| `PGADMIN_URL` | pgAdmin 地址 |
| `PGADMIN_EMAIL` / `PGADMIN_PASSWORD` | 会话过期后自动重新登录。同一组凭据失败过一次后不会再试 |
| `PGADMIN_DB` | 默认目标库，优先级高于 `use` 的设置 |
| `PGADMIN_DB_PASSWORD_<SERVER>` / `PGADMIN_DB_PASSWORD` | pgAdmin 要求输入数据库密码时使用。`<SERVER>` 为服务器名转大写，非字母数字的字符替换为 `_` |
| `PGADMIN_USER_AGENT` | 供 `auth set-cookie` 使用的浏览器 UA |
| `PGADMIN_CLI_HOME` | 状态目录，默认 `~/.pgadmin-cli` |
| `PGADMIN_INSECURE=1` / `PGADMIN_NO_PROXY=1` | 与对应的全局参数作用相同 |
| `PGADMIN_CLI_DEBUG=1` | 把每个 HTTP 请求的摘要输出到 stderr，用于排查问题 |
