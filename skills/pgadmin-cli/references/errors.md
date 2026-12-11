# 错误码与处理方式

stderr 的格式如下：

```
error[CODE]: message
  （可选）PostgreSQL 返回的 DETAIL / HINT / LINE 行
hint: 下一步建议
```

处理原则：
- 先按 CODE 判断属于哪类问题，再参考 `hint:` 行决定下一步。
- 下表中标注"交给用户"的情况，要把 error 和 hint 原样转告用户，然后停下等待，不要自行重试。

## 退出码 1：参数或配置错误

| CODE | 含义 | 处理方式 |
|---|---|---|
| `USAGE` | 命令或参数写错了 | 执行 `pgadmin-cli help <cmd>` 查看用法，修正后重试 |
| `CONFIG` / `STATE` | 配置文件或状态目录有问题 | 交给用户 |
| `NOT_FOUND` | 服务器、库或表不存在（可能已被改名） | 用 `dbs`、`tables` 重新查找；仍无法确定时问用户 |
| `USE_QUERY` | 用 `exec` 执行了只读语句 | 改用 `query` |
| `EMPTY_SQL` | 没有拿到 SQL | 检查参数、`--file` 路径和 stdin |

## 退出码 2：pgAdmin 登录

| CODE | 含义 | 处理方式 |
|---|---|---|
| `NOT_LOGGED_IN` / `AUTH_EXPIRED` | 未登录或会话已过期 | 交给用户，请其在终端执行 `pgadmin-cli auth login`。登录完成后，把原命令重新执行一次 |
| `LOGIN_FAILED` | 用户名或密码错误 | **立即停止**，交给用户。重试可能导致 pgAdmin 锁定账号 |
| `LOGIN_SKIPPED` | 环境变量中的凭据之前已失败，因此跳过自动登录 | **立即停止**，交给用户修正凭据或手动登录 |

## 退出码 3：SQL 错误

| CODE | 含义 | 处理方式 |
|---|---|---|
| `SQL_SYNTAX` | CLI 解析 SQL 时报语法错误，SQL 未发送到数据库 | 按 PostgreSQL 语法修正后重试 |
| `SQL_ERROR` | 数据库执行报错，消息中带 SQLSTATE | 结合 DETAIL、LINE 和 `^` 指示的位置修正 SQL。常见 SQLSTATE 如下：<br>• 42P01：表不存在<br>• 42703：列不存在<br>先用 `describe` 核对表结构再改。若是 23xxx（约束冲突），说明数据不符合约束，需要告诉用户 |

说明：服务端返回的错误消息可能是中文，以 SQLSTATE 为准。

## 退出码 4：被护栏拦截或需要人工确认

| CODE | 含义 | 处理方式 |
|---|---|---|
| `CONFIRM_REQUIRED` | **正常结果**，计划已经生成 | 按 SKILL.md 中的模板向用户展示预览和 `approve <id>` 命令，然后停下等待 |
| `READ_ONLY_VIOLATION` | `query` 中出现了写操作，例如 `nextval()` 或会写数据的函数 | 如果确实要写数据，改用 `exec`；否则换一种只读写法 |
| `MULTI_STATEMENT` | 一次传了多条语句 | 拆成多次调用 |
| `NO_WHERE` | UPDATE 或 DELETE 缺少有效的 WHERE 条件 | 补上精确的 WHERE。不要用恒真条件绕过 |
| `ROW_LIMIT_EXCEEDED` | 影响行数超过 `--max-rows` | 先统计出实际行数告诉用户，再让用户在两种方案中选择：<br>• 按主键分批执行<br>• 用户同意后加 `--max-rows` 放宽上限 |
| `FORBIDDEN_STATEMENT` / `FORBIDDEN_FUNCTION` | 该语句或函数被 CLI 策略禁止 | 不要寻找替代写法。告诉用户需要由 DBA 或用户本人在 pgAdmin 中执行 |
| `GUARD_NOT_INITIALIZED` | 尚未设置写操作口令 | 请用户执行 `pgadmin-cli guard init`。在此期间仍可用 `--dry-run` 预览 |
| `DB_LOCKED` | 该库已被锁定，禁止写入和演练 | 告诉用户，由用户决定是否解锁。不要主动建议解锁 |
| `TTY_REQUIRED` | 这一步必须由人在终端里完成 | 交给用户。不要模拟终端 |
| `PLAN_DRIFT` | 计划生成后，数据发生了变化 | 重新执行 `exec`，生成新的预览，再请用户审批 |
| `PLAN_EXPIRED` / `PLAN_NOT_FOUND` | 计划已过期（30 分钟）、已被使用或不存在 | 重新执行 `exec` |
| `PLAN_INVALID` | 计划文件字段异常（时间、行数上限等越界），已被丢弃 | 重新执行 `exec`。不要读取或修改计划文件 |
| `CONFIRM_REJECTED` | 用户在确认环节拒绝了，或在口令处直接回车、按了 Ctrl-C | 不要重复提交同一条语句。询问用户原因或需要如何调整 |
| `PASSPHRASE_LOCKED` / `PASSPHRASE_WRONG` | 口令输错 | 交给用户。锁定 5 分钟后需要重新执行 `exec` |

## 退出码 5：连接问题

| CODE | 含义 | 处理方式 |
|---|---|---|
| `PGADMIN_UNREACHABLE` | 无法访问 pgAdmin | 检查 URL、网络和代理。可以提示用户尝试 `--no-proxy`，或在自签名证书场景下使用 `--insecure` |
| `PGADMIN_PROTOCOL` | pgAdmin 返回的内容不符合预期（URL 填错或版本不兼容） | 交给用户，并附上 URL；必要时让用户设置 `PGADMIN_CLI_DEBUG=1` 后重现 |
| `DB_PASSWORD_REQUIRED` | pgAdmin 需要数据库密码 | 请用户在终端执行 `pgadmin-cli dbs '<服务器名>'` 并输入密码。不要在对话中索要密码 |
| `DB_CONNECT_FAILED` | 数据库连接失败（密码错误、数据库宕机等） | 交给用户 |
| `SESSION_BUSY` | 另一个 pgadmin-cli 命令正在占用会话 | 等待几秒后重试一次。避免并发调用 |

## 退出码 6：超时或中断

| CODE | 含义 | 处理方式 |
|---|---|---|
| `QUERY_TIMEOUT` | 超过了 statement_timeout | 先优化 SQL（加过滤条件、走索引、改为聚合）。如果确实需要更长时间，再适度调大 `--timeout` |
| `LOCK_TIMEOUT` | 等待锁超过 5 秒，通常是被其他事务阻塞 | 稍后重试，并告诉用户存在锁竞争 |
| `INTERRUPTED` | 命令被 Ctrl-C 或信号中断，事务已回滚 | 按用户意图决定是否重新执行 |

## 退出码 7：提交结果未知

| CODE | 含义 | 处理方式 |
|---|---|---|
| `COMMIT_UNKNOWN` | COMMIT 已发出，但没有收到应答（网络中断、超时）。变更**可能已经生效** | **绝不重试**，也不要重新 `exec`。先用 `query` 核实目标行的当前数据，把结果告诉用户，由用户决定下一步 |
