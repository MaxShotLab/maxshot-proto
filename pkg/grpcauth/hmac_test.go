package grpcauth_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	commonv1 "github.com/MaxShotLab/maxshot-proto/gen/go/maxshot/common/v1"
	contractgrantv1 "github.com/MaxShotLab/maxshot-proto/gen/go/maxshot/contract_grant/v1"
	gatewayinternalv1 "github.com/MaxShotLab/maxshot-proto/gen/go/maxshot/gateway_internal/v1"
	providersyncv1 "github.com/MaxShotLab/maxshot-proto/gen/go/maxshot/provider_sync/v1"
	"github.com/MaxShotLab/maxshot-proto/pkg/grpcauth"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type goldenFile struct {
	Version string         `json:"version"`
	Vectors []goldenVector `json:"vectors"`
}

type goldenVector struct {
	Name                  string `json:"name"`
	FullMethod            string `json:"full_method"`
	ServiceID             string `json:"service_id"`
	KeyID                 string `json:"key_id"`
	Secret                string `json:"secret"`
	Timestamp             string `json:"timestamp"`
	Nonce                 string `json:"nonce"`
	BatchID               string `json:"batch_id"`
	TermID                string `json:"term_id"`
	BoundaryIndex         int32  `json:"boundary_index"`
	PayloadHex            string `json:"payload_hex"`
	ExpectedPayloadSHA256 string `json:"expected_payload_sha256"`
	ExpectedCanonical     string `json:"expected_canonical"`
	ExpectedSignature     string `json:"expected_signature"`
}

func TestGoldenVectorsAndProtobufWireParity(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden_vectors.json")
	if err != nil {
		t.Fatalf("read golden_vectors.json: %v", err)
	}
	var gf goldenFile
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatalf("unmarshal golden_vectors.json: %v", err)
	}

	for _, v := range gf.Vectors {
		t.Run(v.Name, func(t *testing.T) {
			payload, err := hex.DecodeString(v.PayloadHex)
			if err != nil {
				t.Fatalf("decode payload_hex: %v", err)
			}
			// Verify Go deterministic protobuf wire bytes match golden payload_hex for unary vector
			if v.BatchID != "" {
				msg := &contractgrantv1.IssueAitCreditGrantsRequest{
					BatchId:       v.BatchID,
					TermId:        v.TermID,
					BoundaryIndex: v.BoundaryIndex,
				}
				marshaled, err := proto.MarshalOptions{Deterministic: true}.Marshal(msg)
				if err != nil {
					t.Fatalf("marshal msg: %v", err)
				}
				if hex.EncodeToString(marshaled) != v.PayloadHex {
					t.Fatalf("wire bytes mismatch: got %x want %s", marshaled, v.PayloadHex)
				}
			}

			gotHash := grpcauth.PayloadHashHex(payload)
			if gotHash != v.ExpectedPayloadSHA256 {
				t.Fatalf("payload sha256 mismatch: got %s want %s", gotHash, v.ExpectedPayloadSHA256)
			}
			gotCanonical := grpcauth.BuildCanonicalString(v.FullMethod, v.ServiceID, v.KeyID, v.Timestamp, v.Nonce, gotHash)
			if gotCanonical != v.ExpectedCanonical {
				t.Fatalf("canonical mismatch:\ngot:  %q\nwant: %q", gotCanonical, v.ExpectedCanonical)
			}
			gotSig := grpcauth.SignCanonical(v.Secret, gotCanonical)
			if gotSig != v.ExpectedSignature {
				t.Fatalf("signature mismatch: got %s want %s", gotSig, v.ExpectedSignature)
			}
			if !grpcauth.VerifySignature(v.Secret, gotCanonical, v.ExpectedSignature) {
				t.Fatalf("VerifySignature returned false for valid golden signature")
			}
		})
	}
}

type mockGrantServer struct {
	contractgrantv1.UnimplementedAitCreditGrantServiceServer
	seenCaller string
}

func (s *mockGrantServer) IssueAitCreditGrants(ctx context.Context, req *contractgrantv1.IssueAitCreditGrantsRequest) (*contractgrantv1.IssueAitCreditGrantsResponse, error) {
	caller, _ := grpcauth.CallerServiceID(ctx)
	s.seenCaller = caller
	return &contractgrantv1.IssueAitCreditGrantsResponse{
		Results: []*contractgrantv1.AitGrantItemResult{
			{GrantId: req.BatchId, Status: contractgrantv1.GrantItemStatus_GRANT_ITEM_STATUS_CREDITED},
		},
	}, nil
}

type mockProviderSyncServer struct {
	providersyncv1.UnimplementedProviderSyncServiceServer
}

func (s *mockProviderSyncServer) WatchSyncEvents(req *providersyncv1.WatchSyncEventsRequest, stream grpc.ServerStreamingServer[providersyncv1.WatchSyncEventsResponse]) error {
	return stream.Send(&providersyncv1.WatchSyncEventsResponse{
		EventKind:            providersyncv1.SyncEventKind_SYNC_EVENT_KIND_CATALOG_PUBLISHED,
		LatestCatalogVersion: "cat-v1",
	})
}

func (s *mockProviderSyncServer) GetPriceFreshnessSnapshot(ctx context.Context, req *providersyncv1.GetPriceFreshnessSnapshotRequest) (*providersyncv1.GetPriceFreshnessSnapshotResponse, error) {
	return &providersyncv1.GetPriceFreshnessSnapshotResponse{
		PriceFreshnessRevision: req.GetPriceFreshnessRevision(),
		GeneratedAtUnixMs:      1795670000000,
		Items: []*providersyncv1.OfferingPriceFreshness{
			{
				OfferingId:              "off-1",
				ProviderRateCardVersion: "prov-rc-1",
				CustomerRateCardVersion: "cust-rc-1",
				PriceVerifiedAtUnixMs:   1795670000000,
				PriceExpiresAtUnixMs:    1795671800000,
			},
		},
	}, nil
}

func TestLoopbackUnaryStreamACLAndSkew(t *testing.T) {
	fixedNow := time.Unix(1795670000, 0).UTC()
	secrets := map[string]string{
		"contract-svc:k1": "secret-contract-k1",
		"gateway-dp:k1":   "secret-gateway-k1",
	}

	srvCfg := grpcauth.ServerConfig{
		ResolveSecret: func(serviceID, keyID string) (string, bool) {
			v, ok := secrets[serviceID+":"+keyID]
			return v, ok
		},
		AllowedCallers: map[string][]string{
			"/maxshot.contract_grant.v1.AitCreditGrantService/IssueAitCreditGrants": {"contract-svc"},
			"/maxshot.provider_sync.v1.ProviderSyncService/*":                       {"gateway-dp"},
		},
		Now: func() time.Time { return fixedNow },
	}

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	grpcSrv := grpc.NewServer(
		grpc.UnaryInterceptor(grpcauth.UnaryServerInterceptor(srvCfg)),
		grpc.StreamInterceptor(grpcauth.StreamServerInterceptor(srvCfg)),
	)
	grantImpl := &mockGrantServer{}
	contractgrantv1.RegisterAitCreditGrantServiceServer(grpcSrv, grantImpl)
	providersyncv1.RegisterProviderSyncServiceServer(grpcSrv, &mockProviderSyncServer{})
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()

	// 1. Authorized unary call from contract-svc succeeds
	contractConn, err := grpc.NewClient(
		lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(grpcauth.UnaryClientInterceptor(grpcauth.ClientConfig{
			ServiceID: "contract-svc",
			KeyID:     "k1",
			Secret:    "secret-contract-k1",
			Now:       func() time.Time { return fixedNow },
		})),
	)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer contractConn.Close()

	grantClient := contractgrantv1.NewAitCreditGrantServiceClient(contractConn)
	resp, err := grantClient.IssueAitCreditGrants(context.Background(), &contractgrantv1.IssueAitCreditGrantsRequest{
		BatchId: "b1", TermId: "t1", BoundaryIndex: 1,
	})
	if err != nil {
		t.Fatalf("expected authorized call to succeed, got: %v", err)
	}
	if len(resp.Results) != 1 || grantImpl.seenCaller != "contract-svc" {
		t.Fatalf("unexpected response or caller: %+v caller=%q", resp, grantImpl.seenCaller)
	}

	// 2. Unauthorized caller (gateway-dp calling IssueAitCreditGrants) is rejected by ACL with PermissionDenied
	gwConn, err := grpc.NewClient(
		lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(grpcauth.UnaryClientInterceptor(grpcauth.ClientConfig{
			ServiceID: "gateway-dp",
			KeyID:     "k1",
			Secret:    "secret-gateway-k1",
			Now:       func() time.Time { return fixedNow },
		})),
		grpc.WithStreamInterceptor(grpcauth.StreamClientInterceptor(grpcauth.ClientConfig{
			ServiceID: "gateway-dp",
			KeyID:     "k1",
			Secret:    "secret-gateway-k1",
			Now:       func() time.Time { return fixedNow },
		})),
	)
	if err != nil {
		t.Fatalf("dial gw: %v", err)
	}
	defer gwConn.Close()

	_, err = contractgrantv1.NewAitCreditGrantServiceClient(gwConn).IssueAitCreditGrants(
		context.Background(),
		&contractgrantv1.IssueAitCreditGrantsRequest{BatchId: "b2"},
	)
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied for gateway-dp on IssueAitCreditGrants, got: %v", err)
	}

	// 3. Server-streaming call (gateway-dp calling WatchSyncEvents) succeeds via wildcard ACL
	stream, err := providersyncv1.NewProviderSyncServiceClient(gwConn).WatchSyncEvents(
		context.Background(),
		&providersyncv1.WatchSyncEventsRequest{GatewayNodeId: "node-1", NodeRole: "dataplane"},
	)
	if err != nil {
		t.Fatalf("watch stream start: %v", err)
	}
	ev, err := stream.Recv()
	if err != nil || ev.GetLatestCatalogVersion() != "cat-v1" {
		t.Fatalf("watch stream recv failed: ev=%+v err=%v", ev, err)
	}

	// 3b. Authorized unary call (gateway-dp calling GetPriceFreshnessSnapshot) succeeds; contract-svc is denied
	freshResp, err := providersyncv1.NewProviderSyncServiceClient(gwConn).GetPriceFreshnessSnapshot(
		context.Background(),
		&providersyncv1.GetPriceFreshnessSnapshotRequest{PriceFreshnessRevision: "fresh-v1"},
	)
	if err != nil || freshResp.GetPriceFreshnessRevision() != "fresh-v1" || len(freshResp.GetItems()) != 1 {
		t.Fatalf("GetPriceFreshnessSnapshot failed: resp=%+v err=%v", freshResp, err)
	}
	_, err = providersyncv1.NewProviderSyncServiceClient(contractConn).GetPriceFreshnessSnapshot(
		context.Background(),
		&providersyncv1.GetPriceFreshnessSnapshotRequest{PriceFreshnessRevision: "fresh-v1"},
	)
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied for contract-svc on GetPriceFreshnessSnapshot, got: %v", err)
	}

	// 4. Expired timestamp is rejected with Unauthenticated
	staleConn, err := grpc.NewClient(
		lis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(grpcauth.UnaryClientInterceptor(grpcauth.ClientConfig{
			ServiceID: "contract-svc",
			KeyID:     "k1",
			Secret:    "secret-contract-k1",
			Now:       func() time.Time { return fixedNow.Add(-10 * time.Minute) },
		})),
	)
	if err != nil {
		t.Fatalf("dial stale: %v", err)
	}
	defer staleConn.Close()

	_, err = contractgrantv1.NewAitCreditGrantServiceClient(staleConn).IssueAitCreditGrants(
		context.Background(),
		&contractgrantv1.IssueAitCreditGrantsRequest{BatchId: "b3"},
	)
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated for stale timestamp, got: %v", err)
	}
}

func TestExtendedContractsRoundTrip(t *testing.T) {
	scope := &gatewayinternalv1.ResolvePrincipalScopeResponse{
		Authenticated:                  true,
		MaxConcurrentStreams:           4,
		RpmLimit:                       120,
		TpmLimit:                       200000,
		SearchPolicy:                   commonv1.SearchPolicy_SEARCH_POLICY_PREMIUM_ONLY,
		MediaSharesSubscriptionWindows: true,
		AitCoverageThrottledModelIds:   []string{"model-heavy-1"},
	}
	b, err := proto.Marshal(scope)
	if err != nil || len(b) == 0 {
		t.Fatalf("marshal ResolvePrincipalScopeResponse: %v", err)
	}

	offering := &providersyncv1.OfferingRecord{
		OfferingId:          "off-1",
		CustomerChargeMode:  commonv1.CustomerChargeMode_CUSTOMER_CHARGE_MODE_PROVIDER_ACTUAL_COST,
		HoldBufferBps:       11500,
		MarkupMultiplierDec: "1.000000",
		MandatoryReasoningPolicy: &providersyncv1.MandatoryReasoningPolicy{
			Mandatory:        true,
			SupportedEfforts: []string{"low", "medium", "high"},
			DefaultEffort:    "medium",
		},
		CustomerRateCard: &providersyncv1.RateCard{
			RateCardVersion:     "rc-v1",
			MinimumChargeUsdDec: "0.010000",
			MediaPricingFormula: &providersyncv1.MediaPricingFormula{
				FormulaKind:       providersyncv1.MediaPricingFormulaKind_MEDIA_PRICING_FORMULA_KIND_VIDEO_TOKENS,
				VideoTokenFps:     24,
				VideoTokenDivisor: 1024,
			},
		},
	}
	if _, err := proto.Marshal(offering); err != nil {
		t.Fatalf("marshal OfferingRecord: %v", err)
	}

	grantReq := &contractgrantv1.IssueAitCreditGrantsRequest{
		BatchId:       "b-summary",
		TermId:        "t1",
		BoundaryIndex: 2,
		BoundarySummary: &contractgrantv1.BoundaryBatchSummary{
			BatchSequence:               1,
			TotalBatches:                1,
			BoundaryTotalGrantCredits:   500000,
			OnchainTotalStakedAitWeiDec: "1000000000000000000000",
			FinalizedBlockNumber:        22000000,
		},
	}
	if _, err := proto.Marshal(grantReq); err != nil {
		t.Fatalf("marshal IssueAitCreditGrantsRequest: %v", err)
	}

	pricingSource := providersyncv1.PricingSourceKind_PRICING_SOURCE_KIND_AUTOMATIC_FEED
	freeLabeled := true
	freeEligible := true
	coldStart := true
	premiumPct := int32(60)
	percentileDec := "72.50"
	bypassReason := gatewayinternalv1.FreeQuotaBypassReason_FREE_QUOTA_BYPASS_REASON_PAID_ADDON_REQUIRED
	subsidyCampaignID := "camp-1"
	subsidyCampaignVer := "camp-v1"
	subsidyReserved := int64(250000)
	subsidyFallback := false
	snap := &providersyncv1.CatalogSnapshot{
		CatalogVersion: "cat-prd-v1",
		Models: []*providersyncv1.CustomerModelRecord{
			{
				ModelId:          "z-ai/glm-5.3",
				FreeModelLabeled: &freeLabeled,
			},
		},
		Offerings: []*providersyncv1.OfferingRecord{
			{
				OfferingId:        "off-openrouter-1",
				ProviderId:        "openrouter",
				ProtocolAdapter:   "openrouter-dynamic",
				PricingSourceKind: &pricingSource,
				FreeQuotaEligible: &freeEligible,
				ColdStartObservation: &coldStart,
				DynamicRoutingPolicy: &providersyncv1.DynamicUpstreamRoutingPolicy{
					EnforceRequireParameters:       true,
					EnforceDataCollectionDeny:      true,
					ZeroRetentionSubsetRestricted: true,
					ZeroRetentionCapabilities:      []string{"tools"},
				},
				PriceAdjustment: &providersyncv1.OfferingPriceAdjustment{
					AdjustmentVersion:     "adj-1",
					Kind:                  providersyncv1.PriceAdjustmentKind_PRICE_ADJUSTMENT_KIND_CAMPAIGN,
					PublicLabel:           "限时补贴",
					InternalReason:        "internal-only",
					SubsidyCampaignId:     "camp-1",
					SubsidyCampaignVersion: "camp-v1",
					ActivityMultiplierDec: "0.800000",
				},
			},
		},
		TierGroups: []*providersyncv1.TierGroupRecord{
			{
				GroupId:         "tg-text-premium",
				PremiumAbovePct: &premiumPct,
				MemberEvidences: []*providersyncv1.TierMemberEvidence{
					{
						ModelId:                 "z-ai/glm-5.3",
						Basis:                   providersyncv1.TierAssignmentBasis_TIER_ASSIGNMENT_BASIS_PRICE_PERCENTILE,
						PercentileDec:           &percentileDec,
						ComparableBaseCostUsdDec: "0.0000014",
					},
				},
			},
		},
		SubsidyCampaigns: []*providersyncv1.SubsidyCampaignRecord{
			{
				CampaignId:                           "camp-1",
				CampaignVersion:                      "camp-v1",
				OfferingIds:                          []string{"off-openrouter-1"},
				TotalBudgetMicroUsd:                  100000000,
				ExitRule:                             providersyncv1.SubsidyExitRule_SUBSIDY_EXIT_RULE_RESTORE_REGULAR_PRICE,
				Status:                               providersyncv1.SubsidyCampaignStatus_SUBSIDY_CAMPAIGN_STATUS_ACTIVE,
				StudioQuoteTtlSeconds:                300,
				MaxUnsubmittedQuotesPerAccountModel:  1,
				MaxUnsubmittedQuotesPerAccount:       2,
			},
		},
	}
	rawSnap, err := proto.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal CatalogSnapshot: %v", err)
	}
	var decodedSnap providersyncv1.CatalogSnapshot
	if err := proto.Unmarshal(rawSnap, &decodedSnap); err != nil {
		t.Fatalf("unmarshal CatalogSnapshot: %v", err)
	}
	if decodedSnap.GetSubsidyCampaigns()[0].GetCampaignId() != "camp-1" ||
		decodedSnap.GetOfferings()[0].GetPriceAdjustment().GetAdjustmentVersion() != "adj-1" {
		t.Fatalf("unexpected decoded CatalogSnapshot: %+v", &decodedSnap)
	}

	quoteResp := &gatewayinternalv1.PreviewQuoteResponse{
		Eligible:                true,
		FreeQuotaBypassReason:   &bypassReason,
		SubsidyCampaignId:       &subsidyCampaignID,
		SubsidyCampaignVersion:  &subsidyCampaignVer,
		SubsidyReservedMicroUsd: &subsidyReserved,
		SubsidyFallbackToRegular: &subsidyFallback,
	}
	rawQuote, err := proto.Marshal(quoteResp)
	if err != nil {
		t.Fatalf("marshal PreviewQuoteResponse: %v", err)
	}
	var decodedQuote gatewayinternalv1.PreviewQuoteResponse
	if err := proto.Unmarshal(rawQuote, &decodedQuote); err != nil {
		t.Fatalf("unmarshal PreviewQuoteResponse: %v", err)
	}
	if decodedQuote.GetFreeQuotaBypassReason() != bypassReason || decodedQuote.GetSubsidyReservedMicroUsd() != 250000 {
		t.Fatalf("unexpected decoded PreviewQuoteResponse: %+v", &decodedQuote)
	}
}

type sharedReplayGuard struct {
	seen  bool
	err   error
	calls int
}

func (g *sharedReplayGuard) SeenOrRecord(_ context.Context, _, _ string, _ time.Duration) (bool, error) {
	g.calls++
	seen := g.seen
	g.seen = true
	return seen, g.err
}

func TestSharedReplayGuardAcrossReceivers(t *testing.T) {
	req := &gatewayinternalv1.ClaimDataplaneNonceRequest{Nonce: "n", SignedAtUnixSec: 1}
	raw, err := proto.Marshal(req)
	if err != nil || hex.EncodeToString(raw) != "0a016e1001" {
		t.Fatalf("unexpected wire bytes %x: %v", raw, err)
	}
	method := gatewayinternalv1.BillingExecutionService_ClaimDataplaneNonce_FullMethodName
	now := time.Unix(1795670000, 0)
	timestamp := strconv.FormatInt(now.Unix(), 10)
	guard := &sharedReplayGuard{}
	cfg := grpcauth.ServerConfig{
		ResolveSecret:            func(_, _ string) (string, bool) { return "secret", true },
		AllowedCallers:           map[string][]string{method: {"gateway-dataplane"}},
		Now:                      func() time.Time { return now },
		SharedReplayGuard:        guard,
		RequireSharedReplayGuard: true,
	}
	signature := grpcauth.SignCanonical("secret", grpcauth.BuildCanonicalString(
		method, "gateway-dataplane", "k1", timestamp, "nonce", grpcauth.PayloadHashHex(raw),
	))
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs(
		grpcauth.HeaderServiceID, "gateway-dataplane", grpcauth.HeaderKeyID, "k1",
		grpcauth.HeaderTimestamp, timestamp, grpcauth.HeaderNonce, "nonce",
		grpcauth.HeaderSignature, signature,
	))
	info := &grpc.UnaryServerInfo{FullMethod: method}
	handler := func(context.Context, any) (any, error) { return nil, nil }
	first, second := grpcauth.UnaryServerInterceptor(cfg), grpcauth.UnaryServerInterceptor(cfg)
	if _, err := first(ctx, req, info, handler); err != nil {
		t.Fatal(err)
	}
	if _, err := second(ctx, req, info, handler); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("duplicate: %v", err)
	}
	guard.err = errors.New("store unavailable")
	if _, err := second(ctx, req, info, handler); status.Code(err) != codes.Unavailable {
		t.Fatalf("store failure: %v", err)
	}
	cfg.SharedReplayGuard = nil
	if _, err := grpcauth.UnaryServerInterceptor(cfg)(ctx, req, info, handler); status.Code(err) != codes.Unavailable {
		t.Fatalf("missing guard: %v", err)
	}
	if guard.calls != 3 {
		t.Fatalf("got %d guard calls, want 3", guard.calls)
	}
}

func TestS4MediaContractFieldsRoundTrip(t *testing.T) {
	keyID := "key-studio-media-1"
	costDec := "0.042500"
	receiptID := "gen-output-1"
	prepCostDec := "0.005000"
	prepReceiptID := "prep-frame-extract-1"

	t.Run("ResolvePrincipalScopeRequest", func(t *testing.T) {
		withKey := &gatewayinternalv1.ResolvePrincipalScopeRequest{
			InternalAccountId: "acct-1",
			ClientRegion:      "US",
			InternalApiKeyId:  &keyID,
		}
		raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(withKey)
		if err != nil {
			t.Fatalf("marshal ResolvePrincipalScopeRequest: %v", err)
		}
		var decoded gatewayinternalv1.ResolvePrincipalScopeRequest
		if err := proto.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal ResolvePrincipalScopeRequest: %v", err)
		}
		if decoded.InternalApiKeyId == nil || decoded.GetInternalApiKeyId() != keyID {
			t.Fatalf("InternalApiKeyId mismatch: got %v want %s", decoded.InternalApiKeyId, keyID)
		}

		withoutKey := &gatewayinternalv1.ResolvePrincipalScopeRequest{
			InternalAccountId: "acct-1",
			ClientRegion:      "US",
		}
		rawNoKey, err := proto.MarshalOptions{Deterministic: true}.Marshal(withoutKey)
		if err != nil {
			t.Fatalf("marshal ResolvePrincipalScopeRequest without key: %v", err)
		}
		var decodedNoKey gatewayinternalv1.ResolvePrincipalScopeRequest
		if err := proto.Unmarshal(rawNoKey, &decodedNoKey); err != nil {
			t.Fatalf("unmarshal ResolvePrincipalScopeRequest without key: %v", err)
		}
		if decodedNoKey.InternalApiKeyId != nil {
			t.Fatalf("expected nil InternalApiKeyId, got %q", decodedNoKey.GetInternalApiKeyId())
		}
	})

	t.Run("PreviewQuoteRequest", func(t *testing.T) {
		req := &gatewayinternalv1.PreviewQuoteRequest{
			InternalAccountId: "acct-1",
			Channel:           gatewayinternalv1.ExecutionChannel_EXECUTION_CHANNEL_API,
			ModelId:           "model-image-1",
			InternalApiKeyId:  &keyID,
		}
		raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
		if err != nil {
			t.Fatalf("marshal PreviewQuoteRequest: %v", err)
		}
		var decoded gatewayinternalv1.PreviewQuoteRequest
		if err := proto.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal PreviewQuoteRequest: %v", err)
		}
		if decoded.InternalApiKeyId == nil || decoded.GetInternalApiKeyId() != keyID {
			t.Fatalf("InternalApiKeyId mismatch: got %v want %s", decoded.InternalApiKeyId, keyID)
		}
	})

	t.Run("AuthorizeAndHoldRequest", func(t *testing.T) {
		req := &gatewayinternalv1.AuthorizeAndHoldRequest{
			TraceId:           "trace-1",
			IdempotencyScope:  "studio:submit",
			IdempotencyKey:    "idem-1",
			InternalAccountId: "acct-1",
			Channel:           gatewayinternalv1.ExecutionChannel_EXECUTION_CHANNEL_API,
			ModelId:           "model-video-1",
			InternalApiKeyId:  &keyID,
		}
		raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
		if err != nil {
			t.Fatalf("marshal AuthorizeAndHoldRequest: %v", err)
		}
		var decoded gatewayinternalv1.AuthorizeAndHoldRequest
		if err := proto.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal AuthorizeAndHoldRequest: %v", err)
		}
		if decoded.InternalApiKeyId == nil || decoded.GetInternalApiKeyId() != keyID {
			t.Fatalf("InternalApiKeyId mismatch: got %v want %s", decoded.InternalApiKeyId, keyID)
		}
	})

	t.Run("SettleRequest", func(t *testing.T) {
		req := &gatewayinternalv1.SettleRequest{
			RequestId:                 "req-1",
			SettlementIdempotencyKey:  "settle-1",
			LeaseToken:                "lease-1",
			Outcome:                   gatewayinternalv1.SettlementOutcome_SETTLEMENT_OUTCOME_PARTIALLY_DELIVERED,
			CustomerChargeMode:        commonv1.CustomerChargeMode_CUSTOMER_CHARGE_MODE_PROVIDER_ACTUAL_COST,
			MediaOutputs: []*gatewayinternalv1.MediaOutputSettlementItem{
				{
					OutputId:                   "out-1",
					OutputIndex:                0,
					Delivered:                  true,
					ProviderReportedCostUsdDec: &costDec,
					ProviderReceiptId:          &receiptID,
				},
			},
			PreprocessingComponents: []*gatewayinternalv1.PreprocessingComponentSettlement{
				{
					ComponentCode: "ref_image_normalize",
					Quantity:      2,
				},
				{
					ComponentCode:              "video_frame_extract",
					Quantity:                   4,
					ProviderReportedCostUsdDec: &prepCostDec,
					ReceiptId:                  &prepReceiptID,
				},
			},
		}
		raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
		if err != nil {
			t.Fatalf("marshal SettleRequest: %v", err)
		}
		var decoded gatewayinternalv1.SettleRequest
		if err := proto.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal SettleRequest: %v", err)
		}
		if len(decoded.GetMediaOutputs()) != 1 {
			t.Fatalf("got %d media outputs, want 1", len(decoded.GetMediaOutputs()))
		}
		out := decoded.GetMediaOutputs()[0]
		if out.ProviderReportedCostUsdDec == nil || out.GetProviderReportedCostUsdDec() != costDec {
			t.Fatalf("ProviderReportedCostUsdDec mismatch: got %v want %s", out.ProviderReportedCostUsdDec, costDec)
		}
		if out.ProviderReceiptId == nil || out.GetProviderReceiptId() != receiptID {
			t.Fatalf("ProviderReceiptId mismatch: got %v want %s", out.ProviderReceiptId, receiptID)
		}
		comps := decoded.GetPreprocessingComponents()
		if len(comps) != 2 {
			t.Fatalf("got %d preprocessing components, want 2", len(comps))
		}
		if comps[0].GetComponentCode() != "ref_image_normalize" || comps[0].GetQuantity() != 2 || comps[0].ProviderReportedCostUsdDec != nil || comps[0].ReceiptId != nil {
			t.Fatalf("unexpected formula preprocessing component: %+v", comps[0])
		}
		if comps[1].GetComponentCode() != "video_frame_extract" || comps[1].GetQuantity() != 4 || comps[1].GetProviderReportedCostUsdDec() != prepCostDec || comps[1].GetReceiptId() != prepReceiptID {
			t.Fatalf("unexpected actual-cost preprocessing component: %+v", comps[1])
		}
	})
}

func TestS5BFFAndAdminContractFieldsRoundTrip(t *testing.T) {
	if got := gatewayinternalv1.AccountManagementService_ListDeposits_FullMethodName; got != "/maxshot.gateway_internal.v1.AccountManagementService/ListDeposits" {
		t.Fatalf("unexpected ListDeposits method name: %s", got)
	}
	if got := gatewayinternalv1.StudioAdminService_GetModerationAssetMedia_FullMethodName; got != "/maxshot.gateway_internal.v1.StudioAdminService/GetModerationAssetMedia" {
		t.Fatalf("unexpected GetModerationAssetMedia method name: %s", got)
	}

	t.Run("PurchaseSubscriptionRequest", func(t *testing.T) {
		autoRenewFalse := false
		withFlag := &gatewayinternalv1.PurchaseSubscriptionRequest{
			AccountId:      "acct-1",
			PlanVersionId:  "plan-v1",
			IdempotencyKey: "idem-1",
			AutoRenew:      &autoRenewFalse,
		}
		raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(withFlag)
		if err != nil {
			t.Fatalf("marshal PurchaseSubscriptionRequest: %v", err)
		}
		var decoded gatewayinternalv1.PurchaseSubscriptionRequest
		if err := proto.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal PurchaseSubscriptionRequest: %v", err)
		}
		if decoded.AutoRenew == nil || decoded.GetAutoRenew() {
			t.Fatalf("expected AutoRenew=false, got %v", decoded.AutoRenew)
		}

		withoutFlag := &gatewayinternalv1.PurchaseSubscriptionRequest{
			AccountId:      "acct-1",
			PlanVersionId:  "plan-v1",
			IdempotencyKey: "idem-2",
		}
		rawDefault, err := proto.MarshalOptions{Deterministic: true}.Marshal(withoutFlag)
		if err != nil {
			t.Fatalf("marshal default PurchaseSubscriptionRequest: %v", err)
		}
		var decodedDefault gatewayinternalv1.PurchaseSubscriptionRequest
		if err := proto.Unmarshal(rawDefault, &decodedDefault); err != nil {
			t.Fatalf("unmarshal default PurchaseSubscriptionRequest: %v", err)
		}
		if decodedDefault.AutoRenew != nil {
			t.Fatalf("expected nil AutoRenew when omitted, got %v", *decodedDefault.AutoRenew)
		}
	})

	t.Run("CreateTopupOrderRequest", func(t *testing.T) {
		srcTx := "0xabc123"
		dstChain := "8453"
		dstToken := "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913"
		req := &gatewayinternalv1.CreateTopupOrderRequest{
			AccountId:               "acct-1",
			IdempotencyKey:          "topup-1",
			Channel:                 "lifi",
			SourceChainId:           "1",
			RequestedUsdCents:       2500,
			SourceTxHash:            &srcTx,
			DestinationChainId:      &dstChain,
			DestinationTokenAddress: &dstToken,
		}
		raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
		if err != nil {
			t.Fatalf("marshal CreateTopupOrderRequest: %v", err)
		}
		var decoded gatewayinternalv1.CreateTopupOrderRequest
		if err := proto.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal CreateTopupOrderRequest: %v", err)
		}
		if decoded.GetSourceTxHash() != srcTx || decoded.GetDestinationChainId() != dstChain || decoded.GetDestinationTokenAddress() != dstToken {
			t.Fatalf("CreateTopupOrderRequest mismatch: %+v", &decoded)
		}
	})

	t.Run("RecordStripePaymentRequest", func(t *testing.T) {
		acct := "acct-stripe-1"
		req := &gatewayinternalv1.RecordStripePaymentRequest{
			EventId:           "evt_1",
			PaymentId:         "pi_1",
			CheckoutSessionId: "cs_1",
			Currency:          "usd",
			PaidMinorUnits:    2000,
			OccurredAtUnixMs:  1795670000000,
			AccountId:         &acct,
		}
		raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
		if err != nil {
			t.Fatalf("marshal RecordStripePaymentRequest: %v", err)
		}
		var decoded gatewayinternalv1.RecordStripePaymentRequest
		if err := proto.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("unmarshal RecordStripePaymentRequest: %v", err)
		}
		if decoded.AccountId == nil || decoded.GetAccountId() != acct {
			t.Fatalf("RecordStripePaymentRequest.AccountId mismatch: got %v", decoded.AccountId)
		}
	})

	t.Run("ListDeposits", func(t *testing.T) {
		req := &gatewayinternalv1.ListDepositsRequest{
			AccountId: "acct-1",
			Page:      &commonv1.CursorPageRequest{Limit: 20},
		}
		rawReq, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
		if err != nil {
			t.Fatalf("marshal ListDepositsRequest: %v", err)
		}
		var decodedReq gatewayinternalv1.ListDepositsRequest
		if err := proto.Unmarshal(rawReq, &decodedReq); err != nil {
			t.Fatalf("unmarshal ListDepositsRequest: %v", err)
		}
		if decodedReq.GetAccountId() != "acct-1" || decodedReq.GetPage().GetLimit() != 20 {
			t.Fatalf("ListDepositsRequest mismatch: %+v", &decodedReq)
		}

		resp := &gatewayinternalv1.ListDepositsResponse{
			Deposits: []*gatewayinternalv1.DepositEvent{
				{
					ChainId:          8453,
					TxHash:           "0xdeadbeef",
					LogIndex:         3,
					TokenAddress:     "0x833589fcd6edb6e08f4c7c32d4f71b54bda02913",
					AmountRawDec:     "10000000",
					CreditedMicroUsd: 10000000,
					BlockNumber:      123456,
					Confirmations:    12,
					Status:           "credited",
					CreatedAtUnixMs:  1795670000000,
					UpdatedAtUnixMs:  1795670001000,
				},
			},
		}
		rawResp, err := proto.MarshalOptions{Deterministic: true}.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal ListDepositsResponse: %v", err)
		}
		var decodedResp gatewayinternalv1.ListDepositsResponse
		if err := proto.Unmarshal(rawResp, &decodedResp); err != nil {
			t.Fatalf("unmarshal ListDepositsResponse: %v", err)
		}
		if len(decodedResp.GetDeposits()) != 1 || decodedResp.GetDeposits()[0].GetStatus() != "credited" || decodedResp.GetDeposits()[0].GetCreditedMicroUsd() != 10000000 {
			t.Fatalf("ListDepositsResponse mismatch: %+v", &decodedResp)
		}
	})

	t.Run("GetModerationAssetMedia", func(t *testing.T) {
		req := &gatewayinternalv1.GetModerationAssetMediaRequest{
			Operator: &gatewayinternalv1.OperatorContext{
				OperatorId:           "op-1",
				AuthenticationMethod: gatewayinternalv1.OperatorAuthenticationMethod_OPERATOR_AUTHENTICATION_METHOD_TOTP,
				Reason:               "review flagged image",
				IdempotencyKey:       "mod-preview-1",
				StepUpProofRef:       "totp:op-1:1",
			},
			AssetId: "asset-123",
		}
		rawReq, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
		if err != nil {
			t.Fatalf("marshal GetModerationAssetMediaRequest: %v", err)
		}
		var decodedReq gatewayinternalv1.GetModerationAssetMediaRequest
		if err := proto.Unmarshal(rawReq, &decodedReq); err != nil {
			t.Fatalf("unmarshal GetModerationAssetMediaRequest: %v", err)
		}
		if decodedReq.GetAssetId() != "asset-123" || decodedReq.GetOperator().GetOperatorId() != "op-1" {
			t.Fatalf("GetModerationAssetMediaRequest mismatch: %+v", &decodedReq)
		}

		resp := &gatewayinternalv1.GetModerationAssetMediaResponse{
			AssetId:         "asset-123",
			MimeType:        "image/png",
			SizeBytes:       4096,
			PresignedUrl:    "https://rustfs.internal/bucket/asset-123?X-Amz-Signature=abc",
			ExpiresAtUnixMs: 1795670300000,
		}
		rawResp, err := proto.MarshalOptions{Deterministic: true}.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal GetModerationAssetMediaResponse: %v", err)
		}
		var decodedResp gatewayinternalv1.GetModerationAssetMediaResponse
		if err := proto.Unmarshal(rawResp, &decodedResp); err != nil {
			t.Fatalf("unmarshal GetModerationAssetMediaResponse: %v", err)
		}
		if decodedResp.GetAssetId() != "asset-123" || decodedResp.GetPresignedUrl() != resp.PresignedUrl || decodedResp.GetSizeBytes() != 4096 {
			t.Fatalf("GetModerationAssetMediaResponse mismatch: %+v", &decodedResp)
		}
	})
}
