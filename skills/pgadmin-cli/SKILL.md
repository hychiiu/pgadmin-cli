---
name: pgadmin-cli
description: Read and change PostgreSQL data through pgAdmin 4 with the `pgadmin-cli` binary (no direct DB access needed). Use whenever the user asks to look at databases/tables/columns, run SQL, check or count data, explain a query, or insert/update/delete/alter data in a database reachable via pgAdmin — e.g. "查一下库里…", "看下表结构", "执行这条 SQL", "改一下这几条数据", targets like 'Server/db'. Covers read-only queries, schema exploration and the human-approved write workflow.
---

# pgadmin-cli：通过 pgAdmin 访问 PostgreSQL

`pgadmin-cli` 通过 pgAdmin 4 的 Query Tool 接口执行 SQL：
- 读操作在只读事务里执行，结束后一律回滚。
- 写操作先由你生成预览和计划，再由**人**在终端批准后提交。
- stdout 只输出数据；错误写到 stderr，格式为 `error[CODE]: …` 加 `hint: …`，退出码固定。

参考文档：
- 命令和参数：[references/commands.md](references/commands.md)
- 错误码及处理方式：[references/errors.md](references/errors.md)

## 铁律（必须遵守）

1. **永远不要尝试批准写操作。**
   - `approve`、`guard init/passwd`、`unlock` 只能由人在交互式终端执行，并需要输入写操作口令。
   - 不要模拟终端（script/expect/pty 等），不要索要或猜测口令。
   - 不要读取或修改 `~/.pgadmin-cli/` 下的文件。
2. **不要绕过 CLI 直接访问 pgAdmin。** 不要用 curl 等工具带 session cookie 调接口。这样会绕过护栏，pgAdmin 也会因此销毁会话。
3. **不要在对话里索要 pgAdmin 密码或数据库密码。** 需要登录或输入数据库密码时，请用户在自己的终端里执行命令。
4. **遇到 `LOGIN_FAILED` 或 `LOGIN_SKIPPED` 立即停止，交给用户处理。** 重试会导致 pgAdmin 锁定账号。
5. **每次调用只执行一条 SQL，不要写 BEGIN/COMMIT。** 多步变更要拆成多次 `exec`，每一步都需要人批准。
6. **未经用户明确同意，不要调大 `--max-rows`。** 也不要为了绕过护栏去改写 SQL，例如加 `WHERE true`，或拆成多条几乎相同的语句。
7. **库被 `lock` 时不要发起写操作（包括 `--dry-run`），也不要建议用户 `unlock`。**
8. **`--dry-run` 不是无害的只读操作。** 演练会真实执行语句再回滚：会加锁、触发触发器、消耗序列值，DDL 可能重写或扫描整表。对生产库或大表做 DDL 演练前，先征得用户同意。
9. **遇到 `COMMIT_UNKNOWN`（退出码 7）绝不重试。** 变更可能已经生效。先用 `query` 核实数据，把结果告诉用户，由用户决定下一步。

## 标准流程

### 0. 检查登录状态

```bash
pgadmin-cli auth status
```

- 退出码 0 且显示 `logged in: yes`：继续下一步。
- 退出码 2：请用户在终端执行 `pgadmin-cli auth login --url <pgAdmin地址> --email <邮箱>`。SSO 登录则用 `auth set-cookie`，见 commands.md。
- 显示 `write guard: not initialized`：只读操作不受影响。需要写操作时，再请用户执行 `pgadmin-cli guard init`。

### 1. 确定目标库

```bash
pgadmin-cli dbs -f json      # [{"server":..,"database":..,"status":..,"target":"Server/db"}]
```

- 后续命令统一用 `-d '<target>'` 指定库。如果 `auth status` 里显示了 `default db`，可以省略 `-d`。
- `target` 为 null 且状态是 `server not connected` 时：请用户在终端执行一次 `pgadmin-cli dbs '<服务器名>'` 并输入数据库密码。之后在本次登录期间都不用再输。
- **库名有歧义时**（例如同时有 prod 和 staging），先问用户，不要自己猜。

### 2. 了解表结构（写 SQL 之前必须做）

```bash
pgadmin-cli tables -d 'S/db' '%order%' -f json            # 按名称模糊匹配，也可以写 'sales.*'
pgadmin-cli describe -d 'S/db' sales.t_order -f json      # 列、约束、索引、外键、触发器
```

- 不要猜列名。混合大小写的表名要加双引号，例如 `'"MyTable"'`。
- 先看 `est_rows` 了解表的规模。查大表时要带过滤条件，尽量用上索引列。

### 3. 只读查询

```bash
pgadmin-cli query -d 'S/db' -f json --limit 200 "select id, status from sales.t_order where created_at >= now() - interval '1 day'"
pgadmin-cli query -d 'S/db' -f json --file ./report.sql          # 从文件读取 SQL，文件里只能有一条语句
cat q.sql | pgadmin-cli query -d 'S/db' -f csv                   # 从 stdin 读取 SQL
```

- 允许的语句：SELECT、WITH … SELECT、VALUES、TABLE、EXPLAIN、SHOW。EXPLAIN ANALYZE 只能用于只读语句。
- 只需要统计结果时，直接用 `count(*)` 或 `group by`，不要把整表拉回来。
- `--limit` 默认 100 行，最多 10000 行。结果被截断时：
  - json/csv 格式：截断提示 `... truncated at N rows` 写到 stderr。
  - table 格式：截断提示是 stdout 的最后一行。
  - 被截断后，要告诉用户结果不完整，或改用聚合查询、分页查询（`order by id` 加 `where id > 上一批最大值`）。
- 超时（`QUERY_TIMEOUT`）时，先加过滤条件或优化 SQL。实在需要再用 `--timeout 2m` 放宽（可设 1s 到 1h），不要一开始就调大。
- 分析性能：`query "explain (analyze, buffers) select …"`。

### 4. 写操作（INSERT / UPDATE / DELETE / DDL）

```bash
# 可选：只看影响，不生成计划
pgadmin-cli exec -d 'S/db' --dry-run "update sales.t_order set status = 7 where id in (10, 11)"
# 生成待人工批准的计划
pgadmin-cli exec -d 'S/db' "update sales.t_order set status = 7 where id in (10, 11)"
```

**以退出码 4 和 `error[CONFIRM_REQUIRED]` 结束是正常结果，不是失败。** 此时 stdout 上已经输出了预览，包括：
- `plan:` 行：计划 id 和过期时间
- 目标库、影响行数、风险等级（LOW 或 HIGH）
- 警告：会触发的触发器、`ON DELETE CASCADE` 外键、依赖视图等
- 样本数据：UPDATE 按主键列出修改前后的值；DELETE 列出将被删除的行；INSERT 列出将插入的行

如果需要程序解析，加 `-f json`。可用字段：`plan_id`、`approve_command`、`expires_at`、`rows`、`risk`、`warnings`、`sample`、`sample_note`。

**拿到预览后，按下面的模板回复用户，然后停止，等待用户操作：**

```text
我已生成写操作计划（尚未执行），需要你在终端批准：

库：<target>
语句：<SQL>
影响行数：<rows>　风险：<risk>
警告：<warnings；没有则写"无">
<原样粘贴预览里的 changes / 样本表格>

确认无误后请在终端执行：
    pgadmin-cli approve <plan_id>
（确认 1 输入 yes，风险为 HIGH 时输入表名，表名带引号时连引号一起输入；确认 2 输入写操作口令；计划 30 分钟内有效）
```

用户说已批准后：
- 用 `query` 复核数据是否符合预期，并把结果告诉用户。
- 如果用户反馈 approve 时报 `PLAN_DRIFT` 或 `PLAN_EXPIRED`，说明数据已经变了或计划已过期。重新执行 `exec`，生成新的预览，再请用户批准。
- 如果用户反馈 `PLAN_INVALID`，说明计划文件内容异常、已被丢弃。重新执行 `exec`。
- 如果用户反馈 `COMMIT_UNKNOWN`：**不要重新 `exec`**。先用 `query` 核实变更是否已生效，再告诉用户。

CLI 强制执行的规则：
- UPDATE 和 DELETE 必须带 WHERE，且不能是常量表达式（如 `WHERE true`、`WHERE 1=1`）。CLI 识别不了所有恒真条件，所以 WHERE 要写精确，真正的兜底是行数上限。
- 影响行数超过 100 时报 `ROW_LIMIT_EXCEEDED`。
- 影响 0 行时不会生成计划。
- 禁止执行：DATABASE/ROLE 级 DDL、ALTER SYSTEM、COPY、DO、CALL、VACUUM、SET、LOCK、事务控制语句、CONCURRENTLY，以及危险函数。

**需要修改的行数超过 100 时：**
1. 先用 `query` 统计出准确行数，告诉用户。
2. 让用户在两种做法中选择：
   - 按主键区间分批，每批不超过 100 行，例如 `where id between 1 and 100 and <原条件>`。每一批都需要用户批准。
   - 用户明确同意后，加 `--max-rows N`（N 最大 10000）。这种情况风险为 HIGH，批准时需要输入表名。

## 输出解析要点

- 需要程序解析时一律加 `-f json`。输出是对象数组，列顺序保持不变：
  - 数值（包括 bigint、numeric）输出为 JSON 数字。
  - json/jsonb 列直接嵌入为 JSON。
  - NULL 输出为 `null`。
  - 重名列依次命名为 `a`、`a-2`。
- 只有退出码为 0 时，stdout 才是有效结果。退出码非 0 时，读 stderr：
  - 第一行 `error[CODE]: 消息`。
  - 中间缩进的行是 PostgreSQL 的 DETAIL、HINT、LINE。
  - 最后一行 `hint:` 说明下一步该怎么做。
- 退出码含义：

  | 退出码 | 含义 |
  |---|---|
  | 1 | 参数错误 |
  | 2 | 登录问题 |
  | 3 | SQL 错误 |
  | 4 | 被护栏拦截或需要人工确认 |
  | 5 | 连接问题 |
  | 6 | 超时或被中断 |
  | 7 | 提交结果未知（`COMMIT_UNKNOWN`）：不要重试，先核实数据 |

- 服务端错误信息的语言取决于数据库 locale，可能是中文。判断错误类型要以 SQLSTATE 和 error CODE 为准。

## 常用写法

```bash
# 估算行数（不扫表）/ 精确计数
pgadmin-cli query -d 'S/db' -f json "select reltuples::bigint as est from pg_class where oid = 'sales.t_order'::regclass"
pgadmin-cli query -d 'S/db' -f json "select count(*) from sales.t_order where status = 1"
# 按列名查找所在的表
pgadmin-cli query -d 'S/db' -f json "select table_schema, table_name from information_schema.columns where column_name ilike '%phone%'"
# 抽样查看最新数据
pgadmin-cli query -d 'S/db' -f json --limit 20 "select * from sales.t_order order by id desc"
# 查看本机待批准的计划
pgadmin-cli plans ls -f json
```
