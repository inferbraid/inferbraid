# B2.2 Redis 排空演练

[English](README.md#b22-drain-drill)

在插件模块目录运行，需本机已安装 `redis-server` 和 `redis-cli`。

```bash
INFERBRAID_TEST_REDIS_MIGRATION=1 go test -run '^TestRedisMigrationWindow$' -count=1 -timeout=120s -v .
```

测试启动独占的临时 Redis，先后运行同一构建的两个插件进程。两次准入相隔 3 秒，停止接新后，旧进程续租并释放其中一份租约，另一份自然过期。此时 RPM 仍为 2。Redis 固定窗口从首次准入开始，键空间提前清空也不能立即切换。测试从末次成功响应起等待至少 60 秒，确认所有键均已消退后才启动新进程。核对旧、新进程的 Redis EVAL 调用次数分别为 4、2。

Redis 8.4.0 实测在末次准入后 57.54 秒时键空间已空，60.14 秒才切换。新请求完成后活跃租约为 0，RPM 为 1。

停接新请求和延迟切换由测试模拟运维操作。未运行遗留格式二进制，也未验证真实入口排空。迁移及回退时禁止两种不兼容格式并行使用同一 Redis，禁止删键或清库加速切换。
