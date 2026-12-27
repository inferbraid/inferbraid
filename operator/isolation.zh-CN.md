# Operator 写者隔离（预览）

[English](isolation.md)

按[部署说明](README.md#deploy-scaffolding)调整示例命名空间。Core 专用 Operator 令牌只绑定一个命名空间（当前为 `default`）和一个发布组。非回环环境使用 TLS。启动时读取令牌文件。Core 逐次校验写者，不授予草稿删除权。每次非空调谐先检查整批声明和 Operator 专用库存，再读 Secret、写草稿，发布前复查库存。越界或不支持的来源阻止发布，保留已提交计划。支持静态端点和同命名空间 Pod 选择器，暂不支持 Service、EndpointSlice。

- `--credential-secret=key=token:value` 将 Credential `key` 绑定到 Secret `token` 的 `value` 键。不同 Credential 可重复传参，省略则全部拒绝。同步修改 Role 的 `resourceNames`。GET 会返回整个 Secret，每份材料单独存放，隔离挂载的 Admin 身份。
- [可选角色](config/rbac/writers.yaml)默认未绑定，仅允许修改指定的既有对象。替换为审定名称，分配给不同可信身份。目标写者能改变凭据去向，池、路由、插件、Entry、Pod、标签、工作负载、Secret 和 RBAC 变更仅限可信平台人员。五类 status 仅控制器可写。RBAC 权限会叠加，须核查全部有效授权，样例无法约束集群管理员或其他绑定。
- 冻结变更，停止旧写者，撤销所有副本的旧 Admin 权限及旧 Kubernetes 绑定。确认旧写入失败、版本不变后再给新写者授权。轮换挂载令牌，Core 与控制器用匹配的新令牌重启。单 Core 先停机再换令牌，重启后先验旧令牌拒绝，再恢复调谐。不承诺热加载或写者代次转管。隔离存疑则保持停写。
- 单独轮换材料 Secret。核验新的不可变版本、授权请求只命中一次模拟上游并带新标记、拒绝请求零上游、状态和日志无材料。读取已脱敏，重启后允许重新投影一次 Credential，后续稳定扫描不得新增发布。失败时停写并独立核验上次准入计划。

## 验收

仅在授权的全新一次性集群，从仓库根目录运行。套件会修改集群资源。

```sh
INFERBRAID_TEST_KUBECONFIG=/path/to/disposable.yaml INFERBRAID_TEST_CORE_BINARY=/path/to/inferbraid make test-k8s-e2e
```

另做上述轮换演练。调整部署后用 `kubectl --kubeconfig=/path/to/disposable.yaml auth can-i --as=system:serviceaccount:inferbraid-system:inferbraid-operator -n default get secret/token` 核权限。指定 Secret GET 和 status 更新应允许，其他 Secret、列举 Secret、修改目标应拒绝。两个维护者均不得写 status 或对方的对象。离线 merged/split 用模拟 Kubernetes 和本地 SQLite，未验证真集群 RBAC、真实令牌挂载或高可用。

## 离线重启

在 Unix 环境从 operator 目录运行当前版本的 Core。

```sh
(cd .. && make build)
INFERBRAID_TEST_CORE_BINARY="$PWD/../bin/inferbraid" go test ./cmd/operator -run '^TestOfflineCore$' -count=1
```

移除插件并停机后，夹具把权威 SQLite 库冻结到独立目录。缺少见证时，split CP 就绪检查返回 503（`recovery_required`），轮换后的 Operator 查询回执返回 401。使用新一代标识和 Core CLI 基于冻结副本提供的一次性 Unix 套接字见证后，CP 恢复就绪。split 和无需见证的 merged 都要恢复原发布回执、计划摘要和库存对象。此副本仅用于模拟[独立见证](../docs/split-recovery.zh-CN.md)，不能证明生产环境的来源可信性或写入隔离。
