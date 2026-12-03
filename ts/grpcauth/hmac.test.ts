import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";
import * as grpc from "@grpc/grpc-js";

import {
  CustomerChargeMode,
  SearchPolicy,
} from "../../gen/ts/maxshot/common/v1/types.js";
import {
  AitCreditGrantServiceClient,
  AitCreditGrantServiceService,
  GrantItemStatus,
  IssueAitCreditGrantsRequest,
  type AitCreditGrantServiceServer,
} from "../../gen/ts/maxshot/contract_grant/v1/contract_grant.js";
import {
  AuthorizeAndHoldRequest,
  ClaimDataplaneNonceRequest,
  CreateTopupOrderRequest,
  ExecutionChannel,
  FreeQuotaBypassReason,
  GetModerationAssetMediaRequest,
  GetModerationAssetMediaResponse,
  ListDepositsRequest,
  ListDepositsResponse,
  OperatorAuthenticationMethod,
  PreviewQuoteRequest,
  PreviewQuoteResponse,
  PurchaseSubscriptionRequest,
  RecordStripePaymentRequest,
  ResolvePrincipalScopeRequest,
  ResolvePrincipalScopeResponse,
  SettleRequest,
  SettlementOutcome,
} from "../../gen/ts/maxshot/gateway_internal/v1/execution.js";
import {
  CatalogSnapshot,
  MediaPricingFormulaKind,
  OfferingRecord,
  PriceAdjustmentKind,
  PricingSourceKind,
  ProviderSyncServiceClient,
  ProviderSyncServiceService,
  SubsidyCampaignStatus,
  SubsidyExitRule,
  SyncEventKind,
  TierAssignmentBasis,
  type ProviderSyncServiceServer,
} from "../../gen/ts/maxshot/provider_sync/v1/provider_sync.js";
import {
  buildCanonicalString,
  createHmacClientInterceptor,
  createHmacServerInterceptor,
  payloadHashHex,
  signCanonical,
  verifySignature,
} from "./index.js";

const __dirname = path.dirname(fileURLToPath(import.meta.url));

interface GoldenVector {
  name: string;
  full_method: string;
  service_id: string;
  key_id: string;
  secret: string;
  timestamp: string;
  nonce: string;
  batch_id?: string;
  term_id?: string;
  boundary_index?: number;
  payload_hex: string;
  expected_payload_sha256: string;
  expected_canonical: string;
  expected_signature: string;
}

test("TS matches shared golden_vectors.json and Go protobuf wire bytes", () => {
  const raw = fs.readFileSync(
    path.resolve(__dirname, "../../testdata/golden_vectors.json"),
    "utf8",
  );
  const parsed = JSON.parse(raw) as { vectors: GoldenVector[] };

  for (const v of parsed.vectors) {
    if (v.batch_id) {
      const encoded = Buffer.from(
        IssueAitCreditGrantsRequest.encode({
          batchId: v.batch_id,
          termId: v.term_id ?? "",
          boundaryIndex: v.boundary_index ?? 0,
          items: [],
        }).finish(),
      );
      assert.equal(
        encoded.toString("hex"),
        v.payload_hex,
        `ts-proto wire bytes must match Go for ${v.name}`,
      );
    }

    const buf = Buffer.from(v.payload_hex, "hex");
    const pHash = payloadHashHex(buf);
    assert.equal(pHash, v.expected_payload_sha256);

    const canonical = buildCanonicalString(
      v.full_method,
      v.service_id,
      v.key_id,
      v.timestamp,
      v.nonce,
      pHash,
    );
    assert.equal(canonical, v.expected_canonical);

    const sig = signCanonical(v.secret, canonical);
    assert.equal(sig, v.expected_signature);
    assert.equal(verifySignature(v.secret, canonical, v.expected_signature), true);
  }
});

test("TS loopback gRPC server + client interceptors enforce HMAC, ACL, and streaming", async () => {
  const fixedUnixSec = 1795670000;
  let replayStoreAvailable = true;
  const seen = new Set<string>();
  const secrets: Record<string, string> = {
    "contract-svc:k1": "secret-contract-k1",
    "gateway-dp:k1": "secret-gateway-k1",
  };

  const server = new grpc.Server({
    interceptors: [
      createHmacServerInterceptor({
        resolveSecret: (svc, kid) => secrets[`${svc}:${kid}`],
        allowedCallers: {
          "/maxshot.contract_grant.v1.AitCreditGrantService/IssueAitCreditGrants": [
            "contract-svc",
          ],
          "/maxshot.provider_sync.v1.ProviderSyncService/*": ["gateway-dp"],
        },
        nowUnixSec: () => fixedUnixSec,
        requireSharedReplayGuard: true,
        sharedReplayGuard: {
          async seenOrRecord(serviceId, nonce, ttl) {
            assert.equal(ttl, 600_000);
            if (!replayStoreAvailable) throw new Error("store unavailable");
            const key = JSON.stringify([serviceId, nonce]);
            if (seen.has(key)) return true;
            seen.add(key);
            return false;
          },
        },
      }),
    ],
  });

  const grantImpl: Partial<AitCreditGrantServiceServer> = {
    issueAitCreditGrants(call, callback) {
      callback(null, {
        results: [
          {
            grantId: call.request.batchId,
            status: GrantItemStatus.GRANT_ITEM_STATUS_CREDITED,
            detail: "ok",
            creditedAmount: 230136n,
            issuedAtUnixSec: 1795670000n,
            expiresAtUnixSec: 1796274800n,
          },
        ],
      });
    },
  };

  const providerImpl: Partial<ProviderSyncServiceServer> = {
    watchSyncEvents(call) {
      call.write({
        eventKind: SyncEventKind.SYNC_EVENT_KIND_CATALOG_PUBLISHED,
        latestCatalogVersion: "cat-ts-v1",
        latestCredentialRevision: "cred-rev-1",
        publishedAtUnixMs: 1795670000000n,
      });
      call.end();
    },
    getPriceFreshnessSnapshot(call, callback) {
      callback(null, {
        priceFreshnessRevision: call.request.priceFreshnessRevision,
        generatedAtUnixMs: 1795670000000n,
        items: [
          {
            offeringId: "off-1",
            providerRateCardVersion: "prov-rc-1",
            customerRateCardVersion: "cust-rc-1",
            priceVerifiedAtUnixMs: 1795670000000n,
            priceExpiresAtUnixMs: 1795671800000n,
          },
        ],
      });
    },
  };

  server.addService(
    AitCreditGrantServiceService,
    grantImpl as AitCreditGrantServiceServer,
  );
  server.addService(
    ProviderSyncServiceService,
    providerImpl as ProviderSyncServiceServer,
  );

  const port = await new Promise<number>((resolve, reject) => {
    server.bindAsync(
      "127.0.0.1:0",
      grpc.ServerCredentials.createInsecure(),
      (err, boundPort) => (err ? reject(err) : resolve(boundPort)),
    );
  });

  try {
    // 1. Authorized unary call succeeds
    const contractClient = new AitCreditGrantServiceClient(
      `127.0.0.1:${port}`,
      grpc.credentials.createInsecure(),
    );
    const unaryResp = await new Promise<{ results: { grantId: string }[] }>(
      (resolve, reject) => {
        contractClient.issueAitCreditGrants(
          { batchId: "batch-ts-1", termId: "t1", boundaryIndex: 1, items: [] },
          new grpc.Metadata(),
          {
            interceptors: [
              createHmacClientInterceptor({
                serviceId: "contract-svc",
                keyId: "k1",
                secret: "secret-contract-k1",
                nowUnixSec: () => fixedUnixSec,
              }),
            ],
          },
          (err, res) => (err ? reject(err) : resolve(res)),
        );
      },
    );
    assert.equal(unaryResp.results[0]?.grantId, "batch-ts-1");
    replayStoreAvailable = false;
    await assert.rejects(
      new Promise((resolve, reject) => {
        contractClient.issueAitCreditGrants(
          { batchId: "store-down", termId: "t1", boundaryIndex: 1, items: [] },
          new grpc.Metadata(),
          { interceptors: [createHmacClientInterceptor({
            serviceId: "contract-svc",
            keyId: "k1",
            secret: "secret-contract-k1",
            nowUnixSec: () => fixedUnixSec,
          })] },
          (err, res) => (err ? reject(err) : resolve(res)),
        );
      }),
      { code: grpc.status.UNAVAILABLE },
    );
    replayStoreAvailable = true;
    contractClient.close();

    // 2. Disallowed caller triggers PERMISSION_DENIED
    const gwGrantClient = new AitCreditGrantServiceClient(
      `127.0.0.1:${port}`,
      grpc.credentials.createInsecure(),
    );
    await assert.rejects(
      () =>
        new Promise((resolve, reject) => {
          gwGrantClient.issueAitCreditGrants(
            { batchId: "batch-denied", termId: "t1", boundaryIndex: 1, items: [] },
            new grpc.Metadata(),
            {
              interceptors: [
                createHmacClientInterceptor({
                  serviceId: "gateway-dp",
                  keyId: "k1",
                  secret: "secret-gateway-k1",
                  nowUnixSec: () => fixedUnixSec,
                }),
              ],
            },
            (err, res) => (err ? reject(err) : resolve(res)),
          );
        }),
      (err: grpc.ServiceError) => err.code === grpc.status.PERMISSION_DENIED,
    );
    gwGrantClient.close();

    // 3. Server-streaming call succeeds under wildcard ACL
    const providerClient = new ProviderSyncServiceClient(
      `127.0.0.1:${port}`,
      grpc.credentials.createInsecure(),
    );
    const versions: string[] = [];
    await new Promise<void>((resolve, reject) => {
      const stream = providerClient.watchSyncEvents(
        {
          gatewayNodeId: "gw-1",
          nodeRole: "dataplane",
          lastSeenCatalogVersion: "",
          lastSeenCredentialRevision: "",
        },
        new grpc.Metadata(),
        {
          interceptors: [
            createHmacClientInterceptor({
              serviceId: "gateway-dp",
              keyId: "k1",
              secret: "secret-gateway-k1",
              nowUnixSec: () => fixedUnixSec,
            }),
          ],
        },
      );
      stream.on("data", (chunk: { latestCatalogVersion: string }) => {
        if (chunk.latestCatalogVersion) versions.push(chunk.latestCatalogVersion);
      });
      stream.on("error", reject);
      stream.on("end", () => resolve());
    });
    assert.deepEqual(versions, ["cat-ts-v1"]);

    // 3b. Authorized GetPriceFreshnessSnapshot succeeds for gateway-dp; contract-svc is denied
    const freshnessResp = await new Promise<{
      priceFreshnessRevision: string;
      items: { offeringId: string }[];
    }>((resolve, reject) => {
      providerClient.getPriceFreshnessSnapshot(
        { priceFreshnessRevision: "fresh-ts-v1" },
        new grpc.Metadata(),
        {
          interceptors: [
            createHmacClientInterceptor({
              serviceId: "gateway-dp",
              keyId: "k1",
              secret: "secret-gateway-k1",
              nowUnixSec: () => fixedUnixSec,
            }),
          ],
        },
        (err, res) => (err ? reject(err) : resolve(res)),
      );
    });
    assert.equal(freshnessResp.priceFreshnessRevision, "fresh-ts-v1");
    assert.equal(freshnessResp.items[0]?.offeringId, "off-1");

    await assert.rejects(
      () =>
        new Promise((resolve, reject) => {
          providerClient.getPriceFreshnessSnapshot(
            { priceFreshnessRevision: "fresh-ts-v1" },
            new grpc.Metadata(),
            {
              interceptors: [
                createHmacClientInterceptor({
                  serviceId: "contract-svc",
                  keyId: "k1",
                  secret: "secret-contract-k1",
                  nowUnixSec: () => fixedUnixSec,
                }),
              ],
            },
            (err, res) => (err ? reject(err) : resolve(res)),
          );
        }),
      (err: grpc.ServiceError) => err.code === grpc.status.PERMISSION_DENIED,
    );
    providerClient.close();
  } finally {
    await new Promise<void>((resolve) => server.tryShutdown(() => resolve()));
  }
});

test("Extended 1A-8A contracts encode and decode cleanly in TS", () => {
  const scopeBytes = ResolvePrincipalScopeResponse.encode({
    authenticated: true,
    rejectCode: 0,
    rejectMessage: "",
    accountId: "acc-1",
    apiKeyId: "key-1",
    keyFundingStrategy: 1,
    allowAitEarnedCredit: true,
    dollarRelayEnabled: false,
    allowBasicToPremium: true,
    allowedCatalogIds: ["catalog_text"],
    modelAllowlist: [],
    activePlanId: "plan_plus",
    planBasicGroupIds: [],
    planPremiumGroupIds: [],
    maxConcurrentStreams: 4,
    rpmLimit: 120,
    tpmLimit: 200000n,
    spendingLocked: false,
    keyExpiresAtUnixMs: 0n,
    searchPolicy: SearchPolicy.SEARCH_POLICY_PREMIUM_ONLY,
    mediaSharesSubscriptionWindows: true,
    aitCoverageThrottledModelIds: ["model-heavy-1"],
  }).finish();
  const decodedScope = ResolvePrincipalScopeResponse.decode(scopeBytes);
  assert.equal(decodedScope.searchPolicy, SearchPolicy.SEARCH_POLICY_PREMIUM_ONLY);
  assert.equal(decodedScope.mediaSharesSubscriptionWindows, true);

  const offeringBytes = OfferingRecord.encode(
    OfferingRecord.fromPartial({
      offeringId: "off-1",
      customerChargeMode: CustomerChargeMode.CUSTOMER_CHARGE_MODE_PROVIDER_ACTUAL_COST,
      holdBufferBps: 11500,
      markupMultiplierDec: "1.000000",
      customerRateCard: {
        rateCardVersion: "rc-v1",
        minimumChargeUsdDec: "0.010000",
        mediaPricingFormula: {
          formulaKind: MediaPricingFormulaKind.MEDIA_PRICING_FORMULA_KIND_VIDEO_TOKENS,
          videoTokenFps: 24,
          videoTokenDivisor: 1024,
        },
      },
    }),
  ).finish();
  const decodedOffering = OfferingRecord.decode(offeringBytes);
  assert.equal(
    decodedOffering.customerChargeMode,
    CustomerChargeMode.CUSTOMER_CHARGE_MODE_PROVIDER_ACTUAL_COST,
  );
  assert.equal(decodedOffering.holdBufferBps, 11500);

  const snapBytes = CatalogSnapshot.encode(
    CatalogSnapshot.fromPartial({
      catalogVersion: "cat-prd-v1",
      models: [{ modelId: "z-ai/glm-5.3", freeModelLabeled: true }],
      offerings: [
        {
          offeringId: "off-openrouter-1",
          providerId: "openrouter",
          protocolAdapter: "openrouter-dynamic",
          pricingSourceKind: PricingSourceKind.PRICING_SOURCE_KIND_AUTOMATIC_FEED,
          freeQuotaEligible: true,
          coldStartObservation: true,
          dynamicRoutingPolicy: {
            enforceRequireParameters: true,
            enforceDataCollectionDeny: true,
            zeroRetentionSubsetRestricted: true,
            zeroRetentionCapabilities: ["tools"],
          },
          priceAdjustment: {
            adjustmentVersion: "adj-1",
            kind: PriceAdjustmentKind.PRICE_ADJUSTMENT_KIND_CAMPAIGN,
            publicLabel: "限时补贴",
            internalReason: "internal-only",
            subsidyCampaignId: "camp-1",
            subsidyCampaignVersion: "camp-v1",
            activityMultiplierDec: "0.800000",
          },
        },
      ],
      tierGroups: [
        {
          groupId: "tg-text-premium",
          premiumAbovePct: 60,
          memberEvidences: [
            {
              modelId: "z-ai/glm-5.3",
              basis: TierAssignmentBasis.TIER_ASSIGNMENT_BASIS_PRICE_PERCENTILE,
              percentileDec: "72.50",
              comparableBaseCostUsdDec: "0.0000014",
            },
          ],
        },
      ],
      subsidyCampaigns: [
        {
          campaignId: "camp-1",
          campaignVersion: "camp-v1",
          offeringIds: ["off-openrouter-1"],
          totalBudgetMicroUsd: 100000000n,
          exitRule: SubsidyExitRule.SUBSIDY_EXIT_RULE_RESTORE_REGULAR_PRICE,
          status: SubsidyCampaignStatus.SUBSIDY_CAMPAIGN_STATUS_ACTIVE,
          studioQuoteTtlSeconds: 300,
          maxUnsubmittedQuotesPerAccountModel: 1,
          maxUnsubmittedQuotesPerAccount: 2,
        },
      ],
    }),
  ).finish();
  const decodedSnap = CatalogSnapshot.decode(snapBytes);
  assert.equal(decodedSnap.subsidyCampaigns[0]?.campaignId, "camp-1");
  assert.equal(decodedSnap.offerings[0]?.priceAdjustment?.adjustmentVersion, "adj-1");

  const quoteBytes = PreviewQuoteResponse.encode(
    PreviewQuoteResponse.fromPartial({
      eligible: true,
      freeQuotaBypassReason: FreeQuotaBypassReason.FREE_QUOTA_BYPASS_REASON_PAID_ADDON_REQUIRED,
      subsidyCampaignId: "camp-1",
      subsidyCampaignVersion: "camp-v1",
      subsidyReservedMicroUsd: 250000n,
      subsidyFallbackToRegular: false,
    }),
  ).finish();
  const decodedQuote = PreviewQuoteResponse.decode(quoteBytes);
  assert.equal(decodedQuote.freeQuotaBypassReason, FreeQuotaBypassReason.FREE_QUOTA_BYPASS_REASON_PAID_ADDON_REQUIRED);
  assert.equal(decodedQuote.subsidyReservedMicroUsd, 250000n);
});

test("dataplane nonce RPC uses the shared wire format", () => {
  const wire = ClaimDataplaneNonceRequest.encode({ nonce: "n", signedAtUnixSec: 1n }).finish();
  assert.equal(Buffer.from(wire).toString("hex"), "0a016e1001");
});

test("S4 media API key handoff and settlement receipt fields round-trip", () => {
  const scopeBytes = ResolvePrincipalScopeRequest.encode(
    ResolvePrincipalScopeRequest.fromPartial({
      internalAccountId: "acct-1",
      clientRegion: "US",
      internalApiKeyId: "key-studio-media-1",
    }),
  ).finish();
  const decodedScope = ResolvePrincipalScopeRequest.decode(scopeBytes);
  assert.equal(decodedScope.internalApiKeyId, "key-studio-media-1");

  const quoteReqBytes = PreviewQuoteRequest.encode(
    PreviewQuoteRequest.fromPartial({
      internalAccountId: "acct-1",
      channel: ExecutionChannel.EXECUTION_CHANNEL_API,
      modelId: "model-image-1",
      internalApiKeyId: "key-studio-media-1",
    }),
  ).finish();
  const decodedQuoteReq = PreviewQuoteRequest.decode(quoteReqBytes);
  assert.equal(decodedQuoteReq.internalApiKeyId, "key-studio-media-1");

  const holdReqBytes = AuthorizeAndHoldRequest.encode(
    AuthorizeAndHoldRequest.fromPartial({
      traceId: "trace-1",
      idempotencyScope: "studio:submit",
      idempotencyKey: "idem-1",
      internalAccountId: "acct-1",
      channel: ExecutionChannel.EXECUTION_CHANNEL_API,
      modelId: "model-video-1",
      internalApiKeyId: "key-studio-media-1",
    }),
  ).finish();
  const decodedHoldReq = AuthorizeAndHoldRequest.decode(holdReqBytes);
  assert.equal(decodedHoldReq.internalApiKeyId, "key-studio-media-1");

  const settleBytes = SettleRequest.encode(
    SettleRequest.fromPartial({
      requestId: "req-1",
      settlementIdempotencyKey: "settle-1",
      leaseToken: "lease-1",
      outcome: SettlementOutcome.SETTLEMENT_OUTCOME_PARTIALLY_DELIVERED,
      customerChargeMode: CustomerChargeMode.CUSTOMER_CHARGE_MODE_PROVIDER_ACTUAL_COST,
      mediaOutputs: [
        {
          outputId: "out-1",
          outputIndex: 0,
          delivered: true,
          providerReportedCostUsdDec: "0.042500",
          providerReceiptId: "gen-output-1",
        },
      ],
      preprocessingComponents: [
        {
          componentCode: "ref_image_normalize",
          quantity: 2n,
        },
        {
          componentCode: "video_frame_extract",
          quantity: 4n,
          providerReportedCostUsdDec: "0.005000",
          receiptId: "prep-frame-extract-1",
        },
      ],
    }),
  ).finish();
  const decodedSettle = SettleRequest.decode(settleBytes);
  assert.equal(decodedSettle.mediaOutputs[0]?.providerReportedCostUsdDec, "0.042500");
  assert.equal(decodedSettle.mediaOutputs[0]?.providerReceiptId, "gen-output-1");
  assert.equal(decodedSettle.preprocessingComponents.length, 2);
  assert.equal(decodedSettle.preprocessingComponents[0]?.componentCode, "ref_image_normalize");
  assert.equal(decodedSettle.preprocessingComponents[0]?.quantity, 2n);
  assert.equal(decodedSettle.preprocessingComponents[0]?.providerReportedCostUsdDec, undefined);
  assert.equal(decodedSettle.preprocessingComponents[1]?.providerReportedCostUsdDec, "0.005000");
  assert.equal(decodedSettle.preprocessingComponents[1]?.receiptId, "prep-frame-extract-1");
});

test("S5 BFF topup/subscription/deposit and Studio admin media preview fields round-trip", () => {
  const purchaseBytes = PurchaseSubscriptionRequest.encode(
    PurchaseSubscriptionRequest.fromPartial({
      accountId: "acct-1",
      planVersionId: "plan-v1",
      idempotencyKey: "idem-1",
      autoRenew: false,
    }),
  ).finish();
  const decodedPurchase = PurchaseSubscriptionRequest.decode(purchaseBytes);
  assert.equal(decodedPurchase.autoRenew, false);

  const topupBytes = CreateTopupOrderRequest.encode(
    CreateTopupOrderRequest.fromPartial({
      accountId: "acct-1",
      idempotencyKey: "topup-1",
      channel: "lifi",
      sourceChainId: "1",
      requestedUsdCents: 2500n,
      sourceTxHash: "0xabc123",
      destinationChainId: "8453",
      destinationTokenAddress: "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913",
    }),
  ).finish();
  const decodedTopup = CreateTopupOrderRequest.decode(topupBytes);
  assert.equal(decodedTopup.sourceTxHash, "0xabc123");
  assert.equal(decodedTopup.destinationChainId, "8453");
  assert.equal(decodedTopup.destinationTokenAddress, "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913");

  const stripeBytes = RecordStripePaymentRequest.encode(
    RecordStripePaymentRequest.fromPartial({
      eventId: "evt_1",
      paymentId: "pi_1",
      checkoutSessionId: "cs_1",
      currency: "usd",
      paidMinorUnits: 2000n,
      occurredAtUnixMs: 1795670000000n,
      accountId: "acct-stripe-1",
    }),
  ).finish();
  const decodedStripe = RecordStripePaymentRequest.decode(stripeBytes);
  assert.equal(decodedStripe.accountId, "acct-stripe-1");

  const depositsReqBytes = ListDepositsRequest.encode(
    ListDepositsRequest.fromPartial({ accountId: "acct-1", page: { limit: 20 } }),
  ).finish();
  assert.equal(ListDepositsRequest.decode(depositsReqBytes).accountId, "acct-1");

  const depositsRespBytes = ListDepositsResponse.encode(
    ListDepositsResponse.fromPartial({
      deposits: [
        {
          chainId: 8453n,
          txHash: "0xdeadbeef",
          logIndex: 3,
          tokenAddress: "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913",
          amountRawDec: "10000000",
          creditedMicroUsd: 10000000n,
          blockNumber: 123456n,
          confirmations: 12,
          status: "credited",
        },
      ],
    }),
  ).finish();
  const decodedDepositsResp = ListDepositsResponse.decode(depositsRespBytes);
  assert.equal(decodedDepositsResp.deposits[0]?.status, "credited");
  assert.equal(decodedDepositsResp.deposits[0]?.creditedMicroUsd, 10000000n);

  const previewReqBytes = GetModerationAssetMediaRequest.encode(
    GetModerationAssetMediaRequest.fromPartial({
      operator: {
        operatorId: "op-1",
        authenticationMethod: OperatorAuthenticationMethod.OPERATOR_AUTHENTICATION_METHOD_TOTP,
        reason: "review flagged image",
        idempotencyKey: "mod-preview-1",
        stepUpProofRef: "totp:op-1:1",
      },
      assetId: "asset-123",
    }),
  ).finish();
  assert.equal(GetModerationAssetMediaRequest.decode(previewReqBytes).assetId, "asset-123");

  const previewRespBytes = GetModerationAssetMediaResponse.encode(
    GetModerationAssetMediaResponse.fromPartial({
      assetId: "asset-123",
      mimeType: "image/png",
      sizeBytes: 4096n,
      presignedUrl: "https://rustfs.internal/bucket/asset-123?X-Amz-Signature=abc",
      expiresAtUnixMs: 1795670300000n,
    }),
  ).finish();
  const decodedPreviewResp = GetModerationAssetMediaResponse.decode(previewRespBytes);
  assert.equal(decodedPreviewResp.presignedUrl, "https://rustfs.internal/bucket/asset-123?X-Amz-Signature=abc");
  assert.equal(decodedPreviewResp.sizeBytes, 4096n);
});
