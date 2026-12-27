# Admin 范围授权与执行证据

[English](admin-evidence.md) | 简体中文

merged 和 CP 启动时可读取 `--admin-grants-file`。按根令牌等级保护文件，轮换后重启。每项需要独立令牌、主体、非空命名空间、发布组和权限列表。Bearer 请求和会话使用同一授权。下例仅开放合成账号的日志和执行查询。

```json
[{"token":"example-reader","subject":"reader","namespaces":["demo"],"releaseGroups":["blue"],"permissions":["telemetry.logs.read"]}]
```

merged 开启 `--enable-telemetry`，分离部署在 CP、DP 两端开启。先检查能力视图中的 `telemetry.executions`。使用宿主响应 ID 查询 `GET /admin/v1/telemetry/executions?namespace=demo&releaseGroup=blue&requestId=example`，可加精确的 `attemptId`。日志按请求 ID 搜索也必须同时指定域和组。Host 未匹配时没有域内事件，不能凭 ID 或当前发布推断版本。

分页查询 `GET /admin/v1/telemetry/logs` 时，固定时间窗口和过滤条件。将 `nextCursor` 作为下一次的 `cursor`，读取 ID 严格小于本页最后一条记录的日志。末页省略 `nextCursor`。旧版曾返回首条未展示记录的 ID，保存的游标没有版本标记，无法安全区分，沿用可能漏行。升级后请从首页重新查询。

`GET /admin/v1/telemetry/overview` 按毫秒计，包含起止时刻。超过 24 小时的窗口按分钟聚合，首尾不足一分钟的部分只计算仍保留的日志。时间或行数限制可能使计数偏低甚至为零，也会影响平均值、趋势和排行。查询完整分钟时，起点取 `:00.000`，终点取 `:59.999`。趋势从请求起点按天分桶，完整分钟按分钟起点归桶。覆盖范围未知时，零条记录不能证明没有流量。可选字段 `latency.exact` 只表示最近最多 10,000 条匹配明细的分位数精度，不代表窗口覆盖完整。超过 24 小时的查询省略 `latency`。

进程内环形存储保留 4096 条记录，最多查询十分钟内最近 256 条匹配事实。重启、覆盖、队列饱和、时钟偏差和 mTLS 批次失败均可能造成缺失。时间取自宿主，水位为匹配记录的最新观测时间。丢弃数为 null 表示无法确定范围内损失，截断标记表示超过查询上限。只有配对成功的 dispatch 结果有微秒耗时。事件或实现缺失时保留未知。宿主使用 1024 条非阻塞队列，分离部署每批最多 64 条，指标标签不写请求 ID。

插件版本 GET 路径加 `/impact?releaseGroup=blue`。需要插件、发布及相关依赖读取权限。以组内已提交版本和固定声明为基线，缺基线时显示未知。存在隐藏依赖时阻断披露。删除事务检查当前草稿引用，删除声明保留不可变发布记录。目录仅说明 CP 本机能力，只核对已挂载版本的 Prepare 回执，未报告的版本安装情况未知。

通用配置只开放宿主批准且敏感策略为 deny 的 schema。缺失、非法、未批准及旧接口无标记时只读。JSON 限 16 KiB、256 个节点、深度八层，拒绝引用和脚本，不提供通用凭据注入。上游认证使用 BackendPool 的 credentialRef。拒绝内联 JWT 签名密钥，主 API Key 保留专用只写转换。升级前检查旧配置，不安全的历史声明可能被省略或拒绝。

仓外 L1、L2 挂载携带配置时，宿主校验仅含标量字段且拒绝额外属性的对象 schema，拒绝敏感字段，并逐项匹配命名空间、发布组、资源、挂载 ID 和阶段。签名安装还绑定编译后配置的精确摘要和 schema。评分权重与可选性由编译器处理。开发宿主需在本地目录显式设置 `configSchema`、`sensitivePolicy: "deny"` 和非空 `configScopes` 数组，每项包含 `namespace`、`releaseGroup`、`resource`、`mountId`、`stage`。参见[离线夹具](../tests/e2e/full/config_policy_test.go)。仅有仓外目录条目不开放 Dashboard 通用编辑。凭据必须与配置分离。
