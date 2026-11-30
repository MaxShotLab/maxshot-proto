# ADR-0004：Gateway 纯 Go 重构确认与跨仓服务身份（service_id）权威命名

- **状态**：已采纳（2026-11-30）
- **背景**：Gateway 后端重构 Tech PRD v3.2（`maxshot-gateway/docs/spec/2026-11-28-gateway-backend-tech-prd.zh-CN.md`，commit `f3a6862`）定稿，配套契约 `maxshot-proto` v0.2.0（`b0638f3`）已发布并被 Gateway 仓 submodule 锁定。本 ADR 记录 PRD v3.2 确认的跨仓架构决策，作为 `README.md` 服务承载矩阵与各仓 ACL 配置的权威依据；与 [ADR-0003](./0003-protobuf-contract-review-decisions.md)（含 1A–8A）配合阅读，不重复其已记录的契约决策（如 Refund Reserve、`GetGrantBoundaryStatus` 暂存语义）。
- **核心决策**：
  1. **Gateway 七服务 100% 纯 Go（目标态）**：`gateway-dataplane`、`billing-service`、`finance-worker`、`studio-service`、`studio-worker`、`app-adapter`、`admin-service` 全部以 Go 1.23+ 重写。服务承载归属相应确认为：
     - `billing-service`（Go）承载 `BillingExecutionService`、`AccountManagementService`、`BillingAdminService`、`GatewayReconciliationService`、`AitCreditGrantService`；
     - `studio-service`（Go）承载 `StudioAdminService`；`admin-service` 的高敏写经该入口进入，`studio-service` 再经 `BillingExecutionService.ResolveUncertain` 携带操作者上下文与账本同事务收敛（澄清 ADR-0003 1A 中 "TS Studio / TS finance" 为当时现役代码语境，非目标态）。
  2. **`x-ms-service-id` 跨仓服务身份权威命名（禁用简写）**：`gateway-dataplane`、`gateway-billing`、`gateway-studio`、`gateway-studio-worker`、`gateway-finance`、`gateway-bff`、`gateway-admin`、`provider-service`、`contract-service`。禁止在配置、ACL 表与文档中使用 `gateway-dp`、`provider-svc`、`contract-svc` 等简写，避免与硬编码校验（如 PRD §6.2 校验① 仅放行 `service_id == "contract-service"`）漂移。
  3. **方法级 ACL 权威源**：以 PRD §10.2 为准（默认拒绝、按完整 RPC 方法授权）：`BillingExecutionService` 方法级分配给 dataplane / studio / studio-worker / bff / finance 五身份（finance 仅自动裁决分支，人工裁决经 `gateway-studio` 绑定操作者上下文）；`AccountManagementService` 仅 `gateway-bff`；`BillingAdminService`、`StudioAdminService` 仅 `gateway-admin`；`ProviderSyncService` 开放六身份目录/心跳，凭证仅按 `target_node_roles` 下发 dataplane / studio / finance，公钥注册仅协调身份 `gateway-billing`；`GatewayReconciliationService` 仅 `provider-service`；`ContractBackendService` 为 `gateway-billing`（推 Term/资格）+ `gateway-finance`、`gateway-admin`（按需只读）；`AitCreditGrantService` 仅 `contract-service`。
  4. **Provider 后端与合约后端实现语言维持待定**：`maxshot-proto` 持续维护 Go / TS 双端对等 stub、`grpcauth` 双语言拦截器与 `testdata/golden_vectors.json` 跨语言互通验证；两仓选型落定前，各文档保留双语言接入示例。
- **后果**：
  - `README.md` 服务承载矩阵、目录注释与接入示例已按本决策同步（Gateway 侧不再出现 TS 目标态描述）；
  - 各仓 ACL 配置（`grpcauth` `AllowedCallers` / `allowedCallers`、密钥分发台账）在实现时必须使用第 2 条的权威命名；
  - 后续若 PRD §10.2 方法级分配变化，应先修订本 ADR 或新增 ADR，再同步 `README.md`。
