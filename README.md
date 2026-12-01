# `maxshot-proto` — Maxshot 契约与全局架构中枢仓

`MaxShotLab/maxshot-proto` 是 Maxshot 全局“6 业务仓 + 1 契约架构仓”体系中的无依赖底层契约仓库，统一维护：

1. **全量 Protobuf `.proto` 契约源**（跨仓异地组网交互 + Gateway 站内私网全模态账本交互）；
2. **预生成双语言 gRPC Stubs**（`gen/go` 与 `gen/ts`，下游无需在本地或 CI 安装 `protoc` / `buf`）；
3. **跨语言逐字节一致的 `grpc-hmac` 双向拦截器中间件**（Go `pkg/grpcauth` 与 TypeScript `@maxshot/proto/grpcauth`，含方法级 ACL、±5 分钟时间窗、Nonce 防重放与双密钥平滑轮换）；
4. **全局技术架构文档、Archify 交互式可视化图与跨仓 ADR**（位于 [`architecture/`](./architecture/) 与 [`adr/`](./adr/)）。

---

## 1. 目录结构与服务承载矩阵

```text
maxshot-proto/
├── proto/maxshot/
│   ├── common/v1/types.proto              # 模态、Tier、资金桶顺序、Key 策略、拒绝码、预算周期、分页游标
│   ├── provider_sync/v1/provider_sync.proto   # [跨仓] Provider 后端 <-> Gateway 后端（轻量事件流、快照/密文拉取、对账明细）
│   ├── contract_grant/v1/contract_grant.proto # [跨仓] 合约后端 <-> Gateway 后端（Term同步、钱包资格、7天发放、合约状态）
│   └── gateway_internal/v1/execution.proto    # [同机房] Go 数据面 / Studio / BFF / 运营台 <-> billing-service（Go 计费核心：全模态账本 + 账号管理与运营后台）
├── gen/go/                                # Go 预编译 Stubs (Client + Server)
├── gen/ts/                                # TypeScript 预编译 Stubs (@grpc/grpc-js Client + Server)
├── pkg/grpcauth/                          # Go Unary & Stream 双向 HMAC + ACL 拦截器
├── ts/grpcauth/                           # TS Unary & Stream 双向 HMAC + ACL 拦截器
├── testdata/golden_vectors.json           # Go <-> TS 共享的黄金签名与二进制编码向量
├── architecture/                          # 全局架构总纲与 Archify 交互式可视化
└── adr/                                   # 跨仓架构决策记录 (ADR-0001..0003)
```

### 全局 8 大 gRPC 服务与方法级 ACL 归属表

| Protobuf Package | gRPC Service | 服务端承载方（Server） | 允许调用方 `service_id`（Client） | 核心职责 |
| --- | --- | --- | --- | --- |
| `maxshot.provider_sync.v1` | `ProviderSyncService` | **Provider 后端**（Go 或 TS） | `gateway-dataplane`, `gateway-billing`, `gateway-studio`, `gateway-studio-worker`, `gateway-finance`, `gateway-bff`（仅目录拉取） | `WatchSyncEvents` 轻量版本号流（含权威版本头）、节点同步心跳（`node_role`: dataplane / billing / studio / finance / bff）、`GetCatalogSnapshot`（含精确十进制费率、`SourceGroup` / `TierGroup` / `ModelTierOverride`、媒体能力与计费公式、Curation、7天观测性能）、按角色注册公钥及拉取独立信封（凭证仅向 dataplane / Studio 执行端 / finance 各自下发）、分钟级直方图指标上报、账期结算单同步 |
| `maxshot.provider_sync.v1` | `GatewayReconciliationService` | **Gateway 计费服务**（`billing-service`，Go） | `provider-service` | 按时间窗 / `offering_id` / `native_request_id` 按需分页拉取脱敏逐笔 `Attempt` 计量结算记录；接收 Provider Portal 确认的发票核对与争议调账并写入 Gateway Finance 差异账本（`PRV-R14 / ADM-R17 / ADM-R18`） |
| `maxshot.contract_grant.v1` | `ContractBackendService` | **合约后端**（Go 或 TS） | `gateway-billing`, `gateway-finance`, `gateway-admin` | 接收 Gateway 下发的权威 `FundedTerm` 配置与 1:1 钱包绑定/条款签署推送；供合约后端启动/断网恢复时按游标增量拉取补齐（`ListFundedTerms` / `PullWalletEligibilityUpdates`）；向运营台与 finance 提供只读合约暂停位、全局代币指标与单账户质押边界权益视图（`ADM-R20..R23`） |
| `maxshot.contract_grant.v1` | `AitCreditGrantService` | **Gateway 计费服务**（`billing-service`，Go） | `contract-service` | 供合约后端启动/重连拉取 `FundedTerm` 与钱包资格增量，接收 7 天边界 `W(t)` 质押 `AIT Earned Credit` 批量入账（响应仅代表暂存 `STAGED`，含边界批次完整性汇总与链上 finalized 区块锚点），并提供 `GetGrantBoundaryStatus` 供对端轮询边界与批次的实际入账状态（调用方不得将暂存展示为已到账） |
| `maxshot.gateway_internal.v1` | `BillingExecutionService` | **Gateway 计费服务**（`billing-service`，Go） | `gateway-dataplane`, `gateway-studio`, `gateway-studio-worker`, `gateway-bff`, `gateway-finance` | 主体/限流/资格解析（支撑无 DB `/v1/models`、`EvaluateCatalogDiscovery` `/v1/discovery/models` 与 Redis 限流）、提交前 `PreviewQuote`（含 `/me/funding-estimate` 资金窗口/桶余额、5 分钟 Studio 锁价 `quote_id` 与 Dollar 确认）、全模态统一 `AuthorizeAndHold` / `MarkSending` / `ExtendExecutionLease` / `Settle`（含 `provider_actual` 计费、差额补扣与分档自动释放：普通文本 30 分钟、实际成本文本与 Studio 24 小时）及 `MarkUncertain` / `ResolveUncertain`（Studio 运营裁决经 `studio-service` 携带操作者上下文调用，`gateway-finance` 仅自动裁决分支）、`RecordAttemptObservation` 尝试观测上报、`ClaimExecutionRecovery` 失效执行认领恢复、`GetBillingCatalogState` 权威目录版本与冻结路由状态、`ClaimDataplaneNonce` 仅供 dataplane 领取已验签 BFF 请求的 nonce |
| `maxshot.gateway_internal.v1` | `AccountManagementService` | **Gateway 计费服务**（`billing-service`，Go） | `gateway-bff` | Web 主站账号生命周期（全部方法为内部接口，`account_id` 取自已认证 Web principal，绝不信任公网请求体）：注册与身份供给、API Key 创建/更新/吊销/列表、订阅购买/续费/换计划/取消、发票查询、充值订单与 deposit 地址、Stripe 支付回执、钱包 1:1 绑定、`AcceptFundedTerm` 条款接受与查询、账号合并两阶段、用量与明细、站内通知、推荐返佣与归因 |
| `maxshot.gateway_internal.v1` | `BillingAdminService` | **Gateway 计费服务**（`billing-service`，Go） | `gateway-admin` | 运营台管理面：计划草稿/校验/影响预览/发布与销售开关、`SetSpendingLock` 消费锁、手工账本调整、充值审核与存款 Reorg 解挂、争议/退款裁决（`RefundSettledRequest`）、推荐奖励吊销、`FundedTerm` 上架与锁定、覆盖节流策略、系统设置与免费模型配额策略（变更需携带 `OperatorContext`，支持 TOTP / 钱包签名 step-up 验证与幂等键） |
| `maxshot.gateway_internal.v1` | `StudioAdminService` | **Gateway Studio 服务**（`studio-service`，Go） | `gateway-admin` | Studio 运营裁决闭环入口：不确定作业人工裁决（`ResolveUncertainJob`）、素材审核（`ModerateMaterial`）与申诉处理（`ResolveAppeal`）；`admin-service` 经此入口高敏写入，`studio-service` 再经 `BillingExecutionService.ResolveUncertain` 与账本同事务收敛 |

> 注：本表为仓库级归属速查；精确到方法与身份裁决分支的 ACL 细则以 Gateway Tech PRD（`maxshot-gateway/docs/spec/2026-11-28-gateway-backend-tech-prd.zh-CN.md`）§10.2 为权威（dataplane、BFF、Studio API、Studio worker、finance、admin 使用独立服务身份和方法级 ACL，默认拒绝）。`service_id` 权威命名见 [ADR-0004](./adr/0004-gateway-pure-go-and-service-id-naming.md)。

> 注：本表为仓库级归属速查；精确到方法与身份裁决分支的 ACL 细则以 Gateway Tech PRD §10.2 为准（dataplane、BFF、Studio API、Studio worker、finance、admin 使用独立服务身份和方法级 ACL）。

---

## 2. 安装与引用方式

在业务仓库根目录执行下面的命令，取得最新正式 tag。若需要指定版本，将 `PROTO_TAG` 设为 [Tags 页面](https://github.com/MaxShotLab/maxshot-proto/tags) 上已有的 tag。后续命令会将依赖固定到选中的版本。

```bash
PROTO_TAG=$(git ls-remote --tags --refs --sort=-version:refname https://github.com/MaxShotLab/maxshot-proto.git |
  awk '$2 ~ /^refs\/tags\/v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$/ { sub(/^refs\/tags\//, "", $2); print $2; exit }')
: "${PROTO_TAG:?No stable proto tag found}"
```

### 方式一（推荐）：Git Submodule 挂载至 `./proto`（单仓自包含文档 + 免私库凭据构建）

在业务仓库根目录使用**同 Org 相对路径**挂载本仓库并锁定语义化 Tag（自动继承主仓的 HTTPS/SSH/CI Token 鉴权，且 Docker Build 与 AI 开发环境可直接读取完整 `.proto`、架构总纲与测试向量）：

```bash
git submodule add ../maxshot-proto.git proto
git -C proto fetch --tags
git -C proto checkout "$PROTO_TAG"
git add .gitmodules proto
```

- **Go 仓库绑定（`go.mod`）**：

```bash
go mod edit -require="github.com/MaxShotLab/maxshot-proto@$PROTO_TAG"
go mod edit -replace=github.com/MaxShotLab/maxshot-proto=./proto
```

- **TypeScript 仓库绑定（`package.json`）**：

```json
{
  "dependencies": {
    "@grpc/grpc-js": "^1.12.4",
    "@maxshot/proto": "file:./proto"
  }
}
```

- **克隆、CI 与 Makefile 防漏检规范**：
  - 首次克隆使用 `git clone --recurse-submodules <repo-url>`（或后续补拉 `git submodule update --init --recursive`）；
  - GitHub Actions `actions/checkout@v4` 配置 `submodules: recursive`（跨私有仓需提供 Org 读权限 PAT / Deploy Key）；
  - 建议在业务仓 `Makefile` 构建入口添加防呆检查：`test -f proto/buf.yaml || git submodule update --init --recursive`。
- **按语义化 Tag 升级契约版本（严禁直接在下游 `./proto` 内修改代码）**：

```bash
git -C proto fetch --tags
git -C proto checkout "$PROTO_TAG"
git add proto && git commit -m "chore(proto): bump maxshot-proto to $PROTO_TAG"
```

---

### 方式二（备选）：包管理器按 Git Tag 远程直拉

#### Go 仓库引入（配合 `GOPRIVATE=github.com/MaxShotLab/*`）

```bash
go get "github.com/MaxShotLab/maxshot-proto@$PROTO_TAG"
```

#### TypeScript 仓库引入（拉取时会自动执行 `prepare` 编译 `dist/`）

如果业务仓库使用 pnpm 10，先在其 `pnpm-workspace.yaml` 的 `onlyBuiltDependencies` 中加入 `@maxshot/proto`，授权构建这个 Git 依赖。已有条目可以保留。

```yaml
onlyBuiltDependencies:
  - "@maxshot/proto"
```

```bash
pnpm add "github:MaxShotLab/maxshot-proto#$PROTO_TAG" '@grpc/grpc-js@^1.12.4'
```

---

## 3. 全语言组合接入示例（Go / TypeScript 任意组合互通）

由于 `Provider 后端` 与 `合约后端` 最终选型可能是 **Go** 也可能是 **TypeScript**，本仓库所有服务均同时生成了 **Go Client/Server** 与 **TS Client/Server**，并通过 `testdata/golden_vectors.json` 保证跨语言 Protobuf 线格式与 `HMAC-SHA256` 签名 100% 互通。

---

### 场景一：`Provider 后端` ↔ `Gateway 后端`（`provider_sync.v1`）

#### 组合 1A：`Provider 后端` 使用 **Go**（承载 `ProviderSyncService` Server + 按需查对账明细 Client）

```go
package main

import (
	"context"
	"net"

	providersyncv1 "github.com/MaxShotLab/maxshot-proto/gen/go/maxshot/provider_sync/v1"
	"github.com/MaxShotLab/maxshot-proto/pkg/grpcauth"
	"google.golang.org/grpc"
)

type providerServer struct {
	providersyncv1.UnimplementedProviderSyncServiceServer
}

func (s *providerServer) WatchSyncEvents(req *providersyncv1.WatchSyncEventsRequest, stream grpc.ServerStreamingServer[providersyncv1.WatchSyncEventsResponse]) error {
	return stream.Send(&providersyncv1.WatchSyncEventsResponse{
		EventKind:                providersyncv1.SyncEventKind_SYNC_EVENT_KIND_CATALOG_PUBLISHED,
		LatestCatalogVersion:     "cat_20261126_01",
		LatestCredentialRevision: "cred_rev_01",
	})
}

func (s *providerServer) GetCatalogSnapshot(ctx context.Context, req *providersyncv1.GetCatalogSnapshotRequest) (*providersyncv1.GetCatalogSnapshotResponse, error) {
	return &providersyncv1.GetCatalogSnapshotResponse{
		Snapshot: &providersyncv1.CatalogSnapshot{CatalogVersion: "cat_20261126_01"},
	}, nil
}

func startGoProviderServer(wireguardAddr string, secrets map[string]string) error {
	authCfg := grpcauth.ServerConfig{
		ResolveSecret: func(svcID, keyID string) (string, bool) {
			sec, ok := secrets[svcID+":"+keyID]
			return sec, ok
		},
		AllowedCallers: map[string][]string{
			"/maxshot.provider_sync.v1.ProviderSyncService/*": {"gateway-dataplane", "gateway-billing", "gateway-finance"},
		},
	}
	srv := grpc.NewServer(
		grpc.UnaryInterceptor(grpcauth.UnaryServerInterceptor(authCfg)),
		grpc.StreamInterceptor(grpcauth.StreamServerInterceptor(authCfg)),
	)
	providersyncv1.RegisterProviderSyncServiceServer(srv, &providerServer{})
	lis, err := net.Listen("tcp", wireguardAddr) // 仅绑定 WireGuard 专网网卡 IP
	if err != nil {
		return err
	}
	return srv.Serve(lis)
}
```

#### 组合 1B：`Provider 后端` 使用 **TypeScript**（承载 `ProviderSyncService` Server + 按需查对账明细 Client）

```ts
import * as grpc from "@grpc/grpc-js";
import { grpcauth, providerSyncV1 } from "@maxshot/proto";

export function startTsProviderServer(
  wireguardAddr: string,
  secrets: Record<string, string>,
): grpc.Server {
  const server = new grpc.Server({
    interceptors: [
      grpcauth.createHmacServerInterceptor({
        resolveSecret: (svcId, keyId) => secrets[`${svcId}:${keyId}`],
        allowedCallers: {
          "/maxshot.provider_sync.v1.ProviderSyncService/*": [
            "gateway-dataplane",
            "gateway-billing",
            "gateway-finance",
          ],
        },
      }),
    ],
  });

  const impl: Partial<providerSyncV1.ProviderSyncServiceServer> = {
    watchSyncEvents(call) {
      call.write({
        eventKind: providerSyncV1.SyncEventKind.SYNC_EVENT_KIND_CATALOG_PUBLISHED,
        latestCatalogVersion: "cat_20261126_01",
        latestCredentialRevision: "cred_rev_01",
        publishedAtUnixMs: BigInt(Date.now()),
      });
    },
    getCatalogSnapshot(call, callback) {
      callback(null, {
        snapshot: {
          catalogVersion: "cat_20261126_01",
          generatedAtUnixMs: BigInt(Date.now()),
          catalogs: [],
          providers: [],
          models: [],
          offerings: [],
          tierGroups: [],
          autoPool: [],
        },
      });
    },
    reportOfferingMetrics(call, callback) {
      callback(null, { accepted: true });
    },
  };

  server.addService(
    providerSyncV1.ProviderSyncServiceService,
    impl as providerSyncV1.ProviderSyncServiceServer,
  );
  server.bindAsync(wireguardAddr, grpc.ServerCredentials.createSsl(null, []), () => {});
  return server;
}
```

#### 组合 1C：`Gateway 后端` 订阅轻量事件流并按版本拉取（`gateway-dataplane` & `billing-service`，均 Go）

- **Go Client（`gateway-dataplane` 订阅 `WatchSyncEvents` + 按版本拉取快照/密文 + 上报节点生效版本）**：
  ```go
  clientCfg := grpcauth.ClientConfig{
      ServiceID: "gateway-dataplane",
      KeyID:     "k1",
      Secret:    os.Getenv("MS_HMAC_SECRET_GATEWAY_DATAPLANE"),
  }
  conn, _ := grpc.NewClient(
      "provider.internal.wg:9090",
      grpc.WithTransportCredentials(tlsCreds),
      grpc.WithUnaryInterceptor(grpcauth.UnaryClientInterceptor(clientCfg)),
      grpc.WithStreamInterceptor(grpcauth.StreamClientInterceptor(clientCfg)),
  )
  prvClient := providersyncv1.NewProviderSyncServiceClient(conn)
  stream, _ := prvClient.WatchSyncEvents(ctx, &providersyncv1.WatchSyncEventsRequest{
      GatewayNodeId: "gw-dp-01",
      NodeRole:      "dataplane",
  })
  ev, _ := stream.Recv()
  snapResp, _ := prvClient.GetCatalogSnapshot(ctx, &providersyncv1.GetCatalogSnapshotRequest{
      CatalogVersion: ev.GetLatestCatalogVersion(),
  })
  _, _ = prvClient.ReportNodeSyncState(ctx, &providersyncv1.ReportNodeSyncStateRequest{
      GatewayNodeId:          "gw-dp-01",
      NodeRole:               "dataplane",
      AppliedCatalogVersion:  snapResp.GetSnapshot().GetCatalogVersion(),
  })
  ```

- **Go Server & Client（`billing-service` 同步定价副本 + 暴露 `GatewayReconciliationService` 供 Provider 查争议明细）**：
  ```go
  // 1. 作为 Client 拉取快照写入 billing.catalog_snapshots_replica
  billingCfg := grpcauth.ClientConfig{
      ServiceID: "gateway-billing",
      KeyID:     "k1",
      Secret:    os.Getenv("MS_HMAC_SECRET_GATEWAY_BILLING"),
  }
  prvConn, _ := grpc.NewClient(
      "provider.internal.wg:9090",
      grpc.WithTransportCredentials(tlsCreds),
      grpc.WithUnaryInterceptor(grpcauth.UnaryClientInterceptor(billingCfg)),
      grpc.WithStreamInterceptor(grpcauth.StreamClientInterceptor(billingCfg)),
  )
  prvClient := providersyncv1.NewProviderSyncServiceClient(prvConn)
  snapResp, _ := prvClient.GetCatalogSnapshot(ctx, &providersyncv1.GetCatalogSnapshotRequest{CatalogVersion: ""})
  log.Printf("Synced catalog version: %s", snapResp.GetSnapshot().GetCatalogVersion())

  // 2. 作为 Server 暴露脱敏 Attempt 明细按需查询（供 Provider 核查争议单，仅放行 provider-service）
  reconCfg := grpcauth.ServerConfig{
      ResolveSecret: func(svcID, keyID string) (string, bool) {
          sec, ok := secrets[svcID+":"+keyID]
          return sec, ok
      },
      AllowedCallers: map[string][]string{
          "/maxshot.provider_sync.v1.GatewayReconciliationService/*": {"provider-service"},
      },
  }
  reconSrv := grpc.NewServer(
      grpc.UnaryInterceptor(grpcauth.UnaryServerInterceptor(reconCfg)),
      grpc.StreamInterceptor(grpcauth.StreamServerInterceptor(reconCfg)),
  )
  providersyncv1.RegisterGatewayReconciliationServiceServer(reconSrv, &reconciliationServer{})
  ```

---

### 场景二：`合约后端` ↔ `Gateway 后端`（`contract_grant.v1`）

#### 组合 2A：`合约后端` 使用 **Go**（承载 `ContractBackendService` Server + 调用 `AitCreditGrantService` Client）

```go
// 1. 承载 ContractBackendService Server（接收 Gateway 下发的 FundedTerm 与钱包绑定推送，提供合约暂停状态）
type contractServer struct {
	contractgrantv1.UnimplementedContractBackendServiceServer
}

func (s *contractServer) PushFundedTerms(ctx context.Context, req *contractgrantv1.PushFundedTermsRequest) (*contractgrantv1.PushFundedTermsResponse, error) {
	return &contractgrantv1.PushFundedTermsResponse{Accepted: true}, nil
}

// 2. 作为 Client 向 Gateway Billing 推送 7 天边界 AIT Earned Credit
grantClient := contractgrantv1.NewAitCreditGrantServiceClient(gatewayBillingConn)
resp, err := grantClient.IssueAitCreditGrants(ctx, &contractgrantv1.IssueAitCreditGrantsRequest{
	BatchId:       "term1_b1",
	TermId:        "term_2026_q4",
	BoundaryIndex: 1,
	Items: []*contractgrantv1.AitGrantItem{
		{
			GrantId:                            "term_2026_q4:1:acc_1001",
			TermId:                             "term_2026_q4",
			ProgramId:                          "prog_genesis_01",
			FundingReservationId:               "resv_2026_q4",
			BoundaryIndex:                      1,
			AccountId:                          "acc_1001",
			WalletAddress:                      "0xabc...",
			CumulativeEligibleAitWeiSecondsDec: "604800000000000000000000",
			CumulativeEntitlementCredits:       230136,
			GrantCredits:                       230136,
			FinalizedBlockNumber:               21500000,
		},
	},
})
```

#### 组合 2B：`合约后端` 使用 **TypeScript**（承载 `ContractBackendService` Server + 调用 `AitCreditGrantService` Client）

```ts
import * as grpc from "@grpc/grpc-js";
import { contractGrantV1, grpcauth } from "@maxshot/proto";

// 1. 承载 ContractBackendService Server（ACL 仅放行 gateway-billing / gateway-admin）
const contractServer = new grpc.Server({
  interceptors: [
    grpcauth.createHmacServerInterceptor({
      resolveSecret: (svc, kid) => lookupSecret(svc, kid),
      allowedCallers: {
        "/maxshot.contract_grant.v1.ContractBackendService/*": [
          "gateway-billing",
          "gateway-admin",
        ],
      },
    }),
  ],
});

contractServer.addService(contractGrantV1.ContractBackendServiceService, {
  pushFundedTerms(call, cb) {
    cb(null, { accepted: true });
  },
  pushWalletEligibility(call, cb) {
    cb(null, { accepted: true, highestSequence: 1n });
  },
  getContractOperationalStatus(call, cb) {
    cb(null, {
      mintPaused: false,
      burnPaused: false,
      withdrawPaused: false,
      positionPauseAll: false,
      maxBridgeGlobalPaused: false,
      directedBridgePauses: [],
      ethereumHeadBlock: 21500064n,
      ethereumFinalizedBlock: 21500000n,
      ethereumFinalizedTimestampUnixSec: 1795670000n,
      activeTermId: "term_2026_q4",
      nextGrantBoundaryUnixSec: 1796274800n,
    });
  },
});

// 2. 作为 Client 调用 Gateway Billing 推送 7 天质押额度
const hmac = grpcauth.createHmacClientInterceptor({
  serviceId: "contract-service",
  keyId: "k1",
  secret: process.env.MS_HMAC_SECRET_CONTRACT!,
});
const grantClient = new contractGrantV1.AitCreditGrantServiceClient(
  "gateway-billing.internal.wg:9091",
  grpc.credentials.createSsl(),
);
grantClient.issueAitCreditGrants(
  { batchId: "term1_b1", termId: "term_2026_q4", boundaryIndex: 1, items: [] },
  new grpc.Metadata(),
  { interceptors: [hmac] },
  (err, res) => {
    if (err) throw err;
    console.log("Grant results:", res.results);
  },
);
```

---

### 场景三：`Gateway 后端` 同机房内部全模态账本调用（`gateway_internal.v1`）

- **Go `gateway-dataplane`（Client）**：
  - `GET /v1/models`：调用 `ResolvePrincipalScope` 获取 API Key 的 `allowed_catalog_ids` / `model_allowlist`（可做短 TTL Redis 缓存 + 吊销即时失效），零 PG 直连完成模型列表过滤；
  - 推理请求：依次执行 `AuthorizeAndHold` → `MarkSending` → `Settle`（缺失最终 Usage 时传 `SETTLEMENT_OUTCOME_PENDING_RECONCILIATION`，由账本打上 24 小时自动释放时间戳并交 `finance-worker` 补拉）。
- **Go `studio-service` & `studio-worker` / `app-adapter`（Client）**：
  - 提交前报价：调用 `PreviewQuote` 获取预估、Hard Max、分项明细、`F` 免费模型超额回落提示以及 Studio 是否需弹窗确认 Dollar（`requires_dollar_confirmation`）；
  - 异步图/视频生成：`AuthorizeAndHold`（校验最多 3 个并发 Pending 视频）→ `MarkSending` → 长作业 `ExtendExecutionLease` → `Settle`（支持部分交付按实际完成项结算）；若超时未返回终态则调 `MarkUncertain` 进入人工队列，由运营台或 24h 自动释放任务调用 `ResolveUncertain` 闭环。

---

## 4. 本地开发与契约变更规范

```bash
# 1. 检查 .proto 风格规范
pnpm proto:lint

# 2. 检查是否引入破坏性变更（对比 main 分支）
pnpm proto:breaking

# 3. 重新生成 gen/go 与 gen/ts 并编译 TS 包
make generate

# 4. 运行 Go + TS 双语言黄金测试向量与回环 gRPC 测试
make test
```

禁止直接修改 `gen/` 下的生成代码。修改 `.proto` 后执行 `make check`，确认生成代码同步且测试通过。CI 还会逐一对比所有正式版本 tag，检查 Protobuf 兼容性。

## 5. 发布版本

1. 打开 [Actions → Release](https://github.com/MaxShotLab/maxshot-proto/actions/workflows/release.yml)，点击右上方 **Run workflow**，选择 `main`，在 **Stable version without v (prepare a release PR)** 填写完整版本号（例如 `0.4.0`），**Merged release PR number (retry publishing)** 留空。再点击表单里的 **Run workflow**。CI 会检查版本号并创建或更新版本 PR，同步 `package.json` 和 [CHANGELOG.md](./CHANGELOG.md)。
2. 核对版本 PR 的变更说明和 CI 结果。如果 GitHub 提示批准自动创建的 PR 所触发的工作流，先点击 **Approve workflows to run**。如 `main` 已合入其他改动，先用同一个版本号重新运行发布准备，再审核并手动合并版本 PR。
3. 版本 PR 合并后，CI 在实际合入的提交上运行完整校验。通过后，GitHub Actions 在该提交创建 tag 和 GitHub Release。日常功能 PR 的合并会运行常规 CI。

发布失败后可用同一工作流重试，留空 `version`，只填写已合并版本 PR 的编号 `release_pr`。如果合入的内容和审核过的版本 PR 不一致，使用相同版本号从当前 `main` 重新准备版本 PR。
