# B1 双 DP 本地验收

[English](b1-local.md)

基于 #53 固定提交 `e663c5530a9b69f5a428eeedf99065beaa1eeca4`。在仓库根目录运行，使用本机 Docker 套接字、已缓存的 Go 依赖和本机镜像 `postgres:16`、`redis:8.4-alpine`。

```sh
bash tests/integration/b1-local.sh
bash tests/integration/b1-local.sh online
```

CP 和双 DP 从同一工作树构建。两个版本的 Score 在仓外构建，Redis 探针通过临时构建覆盖使用 5 秒租约和 100 RPM。各 DP 的插件套接字独立。容器仅共享回环网络，每轮新建数据库，每例独立 schema 和 Redis 进程，不读取宿主 DSN。

- `continuous` 在 A 保持同一条托管 K1 SSE，跨准备失败、恢复到 B 和双机断联。静态 K2 逐台探测，经本机 HTTP/2 代理核旧连接新流和新连接，另测直连 HTTP。原流正常终帧一次后删除 K1，更换 DP2，使用实际观测的 Hello 能力重放旧 Prepared ACK，逐台恢复，再发布静态 A 新修订。
- `forced` 阻塞终帧直到取消。`online` 只丢弃 DP1 撤销消息，CallerKey 更新和心跳继续。两者核原后端停止、租约回调与 Redis Lua 移除。在线场景独立读回 PostgreSQL 行和代次，以 DELETE 发起及 204 返回夹住提交时刻，用同一单调时钟计算提交至 mock 退出的耗时区间。
- `history` 与 `history-delete` 核六项预览 403、零提交，再从已提交详情重建五项，重新预览并回退，逐台验流量。

基线五例样本耗时 26.12 秒。K1 正常终帧一次，另两例独立取消，每条受测租约均一次释放回调、一次移除。在线场景成功交换 202 次，提交至 mock 退出为 4.765627919–4.768932961 秒。逐请求证据见运行详细输出。

仅作本地开发验证。未覆盖真实 L7 隔离、排空证明、生产身份与授权、精确提交和宿主取消启动时间、时钟误差与取消预算、任意排队或发送未知项、观察端退役、Score 运行时故障、Redis 故障、CP 切换和负载。5 秒探测从 DELETE 返回计时，停止断言从发起计时。生产 R1 仍待验收。
