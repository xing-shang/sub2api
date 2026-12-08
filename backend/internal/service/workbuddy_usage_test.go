package service

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func workBuddyUsageTestObject(t *testing.T, content string) map[string]any {
	t.Helper()
	var object map[string]any
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.UseNumber()
	require.NoError(t, decoder.Decode(&object))
	return object
}

func workBuddyUsageTestWindow(t *testing.T, usage *WorkBuddyUsage, kind string) WorkBuddyCreditWindow {
	t.Helper()
	for _, window := range usage.Windows {
		if window.Kind == kind {
			return window
		}
	}
	t.Fatalf("missing credit window %q", kind)
	return WorkBuddyCreditWindow{}
}

func TestWorkBuddyUsageCreditSummaryGroupsAndExpiry(t *testing.T) {
	account := &Account{Credentials: map[string]any{"site": "cn"}}
	summary := workBuddyUsageTestObject(t, `{
		"SubscriptionPackageName":"体验版","SubscriptionPackageCode":"","IsPaidUser":false,
		"Packages":[{"PackageCode":"TCACA_code_007_nzdH5h4Nl0","CycleTotalCapacity":"3337","CycleRemainCapacity":"3323.94000085","CycleUsedCapacity":"13.05999915"},{"PackageCode":"TCACA_code_008_cfWoLwvjU4","CycleTotalCapacity":"500","CycleRemainCapacity":"500","CycleUsedCapacity":"0"}],
		"CreditGroups":[{"Kind":"plan_base","CycleTotalCapacity":"500","CycleRemainCapacity":"500","CycleUsedCapacity":"0"},{"Kind":"benefit","CycleTotalCapacity":"3337","CycleRemainCapacity":"3323.94000085","CycleUsedCapacity":"13.05999915"}]
	}`)
	usage := parseWorkBuddyCreditSummary(summary, account)
	require.Equal(t, "体验版", usage.Plan)
	require.Len(t, usage.Windows, 3)
	require.InDelta(t, 3837, *workBuddyUsageTestWindow(t, usage, "total").Limit, 1e-9)
	require.InDelta(t, 13.05999915, *workBuddyUsageTestWindow(t, usage, "total").Used, 1e-9)
	require.InDelta(t, 3823.94000085, *workBuddyUsageTestWindow(t, usage, "total").Remaining, 1e-9)
	require.Zero(t, *workBuddyUsageTestWindow(t, usage, "plan").Used)
	packages := []map[string]any{
		workBuddyUsageTestObject(t, `{"PackageCode":"TCACA_code_007_nzdH5h4Nl0","CapacityType":1,"CycleCapacityRemainPrecise":"86.94000085","DeductionEndTime":1796778000000}`),
		workBuddyUsageTestObject(t, `{"PackageCode":"TCACA_code_007_nzdH5h4Nl0","CapacityType":1,"CycleCapacityRemainPrecise":"100","CycleEndTime":"2027-01-08 09:00:00"}`),
		workBuddyUsageTestObject(t, `{"PackageCode":"TCACA_code_008_cfWoLwvjU4","CapacityType":4,"CycleCapacityRemainPrecise":"500","CycleStartTime":"2026-12-01 00:00:00","CycleEndTime":"2026-12-31 23:59:59"}`),
	}
	completeWorkBuddyCredits(usage, summary, packages, account, time.Date(2026, 12, 9, 0, 0, 0, 0, time.FixedZone("UTC+8", 8*3600)))
	total := workBuddyUsageTestWindow(t, usage, "total")
	require.Equal(t, "2026-12-31T15:59:59Z", total.ResetsAt.Format(time.RFC3339))
	require.Equal(t, "2026-12-09T01:00:00Z", total.ExpiresAt.Format(time.RFC3339))
	require.InDelta(t, 86.94000085, *total.ExpiringCredits, 1e-9)
	require.Equal(t, 100.0, *total.Outlasts)
	require.False(t, usage.Partial)
}

func TestWorkBuddyUsageUnknownBalancesAndZero(t *testing.T) {
	account := &Account{Credentials: map[string]any{"site": "cn"}}
	for _, value := range []string{`{"CycleRemainCapacity":"0"}`, `{"CycleTotalCapacity":"","CycleRemainCapacity":"0"}`} {
		resource := workBuddyUsageTestObject(t, value)
		usage := parseWorkBuddyCreditSummary(map[string]any{"Packages": []any{resource}}, account)
		prepaid := workBuddyUsageTestWindow(t, usage, "prepaid")
		require.Zero(t, *prepaid.Remaining)
		require.Nil(t, prepaid.Limit)
		require.Nil(t, prepaid.Used)
		require.Nil(t, prepaid.Utilization)
	}
	empty := parseWorkBuddyCreditSummary(map[string]any{}, account)
	require.Empty(t, empty.Windows)
	require.Empty(t, empty.Plan)
	groupsOnly := workBuddyUsageTestObject(t, `{"CreditGroups":[{"Kind":"plan_base","CycleTotalCapacity":"500","CycleRemainCapacity":"0","CycleUsedCapacity":"500"}]}`)
	full := parseWorkBuddyCreditSummary(groupsOnly, account)
	require.Equal(t, 100.0, *workBuddyUsageTestWindow(t, full, "total").Utilization)
	bad := workBuddyUsageTestObject(t, `{"Packages":[{"CycleTotalCapacity":"broken","CycleRemainCapacity":"200"}]}`)
	invalid := parseWorkBuddyCreditSummary(bad, account)
	require.Empty(t, invalid.Windows)
	require.True(t, invalid.Partial)
	for _, value := range []any{"NaN", "+Inf", "-1", " 500", math.Inf(1)} {
		_, valid := workBuddyCapacity(value)
		require.False(t, valid)
	}
}

func TestWorkBuddyUsageLegacyPlanAndUnlistedExtra(t *testing.T) {
	account := &Account{Credentials: map[string]any{"site": "cn"}}
	summary := workBuddyUsageTestObject(t, `{"IsPaidUser":false,"Packages":[{"PackageCode":"TCACA_code_008_cfWoLwvjU4","CycleTotalCapacity":"500","CycleRemainCapacity":"500","CycleUsedCapacity":"0"}]}`)
	usage := parseWorkBuddyCreditSummary(summary, account)
	packages := []map[string]any{
		workBuddyUsageTestObject(t, `{"PackageCode":"TCACA_code_007_nzdH5h4Nl0","CapacityType":4,"CycleCapacitySizePrecise":"1000","CycleCapacityRemainPrecise":"900","CycleEndTime":"2027-01-01 00:00:00","SlicePeriodUsageDetails":[{"SlicePeriodCapacitySizePrecise":"20","SlicePeriodCapacityRemainPrecise":"15"}]}`),
	}
	completeWorkBuddyCredits(usage, summary, packages, account, time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC))
	extra := workBuddyUsageTestWindow(t, usage, "extra")
	require.Equal(t, 20.0, *extra.Limit)
	require.Equal(t, 15.0, *extra.Remaining)
	require.Equal(t, 5.0, *extra.Used)
	require.Equal(t, 520.0, *workBuddyUsageTestWindow(t, usage, "total").Limit)
	require.False(t, usage.Partial)
	require.Nil(t, extra.ExpiresAt)
}

func TestWorkBuddyUsagePrepaidSummaryCountedOnceAndExpiresSeparately(t *testing.T) {
	account := &Account{Credentials: map[string]any{"site": "cn"}}
	summary := workBuddyUsageTestObject(t, `{
		"CreditGroups":[{"Kind":"plan_base","CycleTotalCapacity":"500","CycleUsedCapacity":"0","CycleRemainCapacity":"500"},{"Kind":"addon","CycleRemainCapacity":"20"}],
		"Packages":[{"PackageCode":"TCACA_code_008_cfWoLwvjU4","CycleTotalCapacity":"500","CycleUsedCapacity":"0","CycleRemainCapacity":"500"},{"PackageCode":"TCACA_code_009_0XmEQc2xOf","CycleRemainCapacity":"20"}]
	}`)
	usage := parseWorkBuddyCreditSummary(summary, account)
	require.Equal(t, 20.0, *workBuddyUsageTestWindow(t, usage, "prepaid").Remaining)
	require.Equal(t, 500.0, *workBuddyUsageTestWindow(t, usage, "total").Remaining)
	packages := []map[string]any{workBuddyUsageTestObject(t, `{"PackageCode":"TCACA_code_009_0XmEQc2xOf","CapacityType":1,"CycleCapacityRemainPrecise":"20","CycleEndTime":"2026-12-20 09:00:00"}`)}
	completeWorkBuddyCredits(usage, summary, packages, account, time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC))
	prepaid := workBuddyUsageTestWindow(t, usage, "prepaid")
	require.Equal(t, 20.0, *prepaid.ExpiringCredits)
	require.Equal(t, "2026-12-20T01:00:00Z", prepaid.ExpiresAt.Format(time.RFC3339))
	require.Nil(t, workBuddyUsageTestWindow(t, usage, "total").ExpiresAt)
	require.False(t, usage.Partial)

	unknownGroups := workBuddyUsageTestObject(t, `{"CreditGroups":[{"Kind":"plan_base","CycleTotalCapacity":""}],"Packages":[{"PackageCode":"TCACA_code_008_cfWoLwvjU4","CycleTotalCapacity":"500","CycleRemainCapacity":"500"}]}`)
	fallback := parseWorkBuddyCreditSummary(unknownGroups, account)
	require.Equal(t, 500.0, *workBuddyUsageTestWindow(t, fallback, "plan").Remaining)
	require.False(t, fallback.Partial)
}

type workBuddyUsageTestRepo struct {
	workBuddyCopyRepo
}

func (repo *workBuddyUsageTestRepo) GetByIDs(ctx context.Context, ids []int64) ([]*Account, error) {
	var accounts []*Account
	for _, id := range ids {
		account, err := repo.GetByID(ctx, id)
		if err != nil {
			return nil, err
		}
		if account != nil {
			accounts = append(accounts, account)
		}
	}
	return accounts, nil
}

func TestWorkBuddyUsageOfficialEndpointBatchAndRefreshCache(t *testing.T) {
	var summaries atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		require.Equal(t, http.MethodPost, request.Method)
		require.Equal(t, "Bearer workbuddy-usage-test", request.Header.Get("Authorization"))
		require.Equal(t, "usage-test-user", request.Header.Get("X-User-Id"))
		require.Equal(t, "application/json", request.Header.Get("Accept"))
		require.Empty(t, request.Header.Get("Content-Encoding"))
		content, err := io.ReadAll(request.Body)
		require.NoError(t, err)
		require.NotContains(t, string(content), `"stream"`)
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/billing/meter/get-user-resource-summary":
			summaries.Add(1)
			io.WriteString(writer, `{"code":0,"data":{"IsPaidUser":false,"Packages":[{"PackageCode":"TCACA_code_008_cfWoLwvjU4","CycleTotalCapacity":"500","CycleUsedCapacity":"20","CycleRemainCapacity":"480"}]}}`)
		case "/billing/meter/get-user-resource-paid-packages", "/billing/meter/get-user-resource-free-packages":
			payload := workBuddyUsageTestObject(t, string(content))
			require.NotEmpty(t, payload["PackageCodes"])
			io.WriteString(writer, `{"code":0,"data":{"Accounts":[],"TotalCount":0}}`)
		default:
			t.Errorf("unexpected provider usage endpoint %s", request.URL.Path)
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{
		"access_token": "workbuddy-usage-test", "uid": "usage-test-user", "site": "cn", "base_url": upstream.URL,
	}}
	repo := &workBuddyUsageTestRepo{workBuddyCopyRepo: workBuddyCopyRepo{account: account}}
	service := &AccountUsageService{accountRepo: repo, cache: NewUsageCache(), workBuddyGateway: &OpenAIGatewayService{accountRepo: repo}}
	first, err := service.GetUsage(context.Background(), 91)
	require.NoError(t, err)
	require.Equal(t, 480.0, *workBuddyUsageTestWindow(t, first.WorkBuddyUsage, "total").Remaining)
	require.Empty(t, first.Error)
	second, err := service.GetUsage(context.Background(), 91)
	require.NoError(t, err)
	require.Equal(t, first.UpdatedAt, second.UpdatedAt)
	require.Equal(t, int32(1), summaries.Load())
	batch, failures, err := service.GetUsageBatch(context.Background(), []int64{91, 91}, false)
	require.NoError(t, err)
	require.Empty(t, failures)
	require.Equal(t, 480.0, *workBuddyUsageTestWindow(t, batch[91].WorkBuddyUsage, "total").Remaining)
	require.Equal(t, int32(1), summaries.Load())
	_, err = service.GetUsage(context.Background(), 91, true)
	require.NoError(t, err)
	require.Equal(t, int32(2), summaries.Load())
}

func TestWorkBuddyUsageAPIKeyAndFailuresStayUnknown(t *testing.T) {
	keyAccount := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeAPIKey}
	repo := &workBuddyCopyRepo{account: keyAccount}
	service := &AccountUsageService{accountRepo: repo}
	usage, err := service.GetUsage(context.Background(), 91)
	require.NoError(t, err)
	require.Equal(t, "quota_unknown", usage.ErrorCode)
	require.Nil(t, usage.WorkBuddyUsage)
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				writer.WriteHeader(status)
				io.WriteString(writer, `{"code":12153,"msg":"secret must not be rendered"}`)
			}))
			defer upstream.Close()
			account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "sensitive", "base_url": upstream.URL}}
			repo := &workBuddyCopyRepo{account: account}
			service := &AccountUsageService{accountRepo: repo, workBuddyGateway: &OpenAIGatewayService{accountRepo: repo}}
			info, err := service.GetUsage(context.Background(), 91)
			require.NoError(t, err)
			require.Nil(t, info.WorkBuddyUsage)
			require.NotEmpty(t, info.ErrorCode)
			require.NotContains(t, info.Error, "secret")
			require.NotContains(t, info.Error, "sensitive")
			require.False(t, info.NeedsReauth)
		})
	}
}

func TestWorkBuddyUsageEnterpriseAndPartialPackages(t *testing.T) {
	data := workBuddyUsageTestObject(t, `{"limitNum":"1000","credit":"200","cycleStartTime":"2026-12-01 00:00:00","cycleResetTime":"2027-01-01 00:00:00"}`)
	usage := parseWorkBuddyEnterpriseUsage(data, "")
	total := workBuddyUsageTestWindow(t, usage, "total")
	require.Equal(t, 20.0, *total.Utilization)
	require.Equal(t, 800.0, *total.Remaining)
	require.Equal(t, "2026-12-31T16:00:00Z", total.ResetsAt.Format(time.RFC3339))
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/billing/meter/get-user-resource-summary" {
			io.WriteString(writer, `{"code":0,"data":{"CreditGroups":[{"Kind":"plan_base","CycleTotalCapacity":"500","CycleUsedCapacity":"10","CycleRemainCapacity":"490"}]}}`)
			return
		}
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer upstream.Close()
	account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{"access_token": "workbuddy-usage-test", "base_url": upstream.URL}}
	repo := &workBuddyCopyRepo{account: account}
	service := &AccountUsageService{accountRepo: repo, workBuddyGateway: &OpenAIGatewayService{accountRepo: repo}}
	info, err := service.GetUsage(context.Background(), 91)
	require.NoError(t, err)
	require.True(t, info.WorkBuddyUsage.Partial)
	require.Equal(t, 490.0, *workBuddyUsageTestWindow(t, info.WorkBuddyUsage, "total").Remaining)
	require.Empty(t, info.Error)
}

func TestWorkBuddyUsageUnauthorizedRefreshPreservesMeterBody(t *testing.T) {
	var refreshes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		require.NoError(t, err)
		require.JSONEq(t, "{}", string(body))
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/v2/plugin/auth/token/refresh":
			refreshes.Add(1)
			require.Empty(t, request.Header.Get("Authorization"))
			require.Equal(t, "original-refresh", request.Header.Get("X-Refresh-Token"))
			io.WriteString(writer, `{"code":0,"data":{"accessToken":"new-access","refreshToken":"new-refresh","expiresIn":3600}}`)
		case "/billing/meter/get-user-resource-summary":
			if request.Header.Get("Authorization") == "Bearer original-access" {
				writer.WriteHeader(http.StatusUnauthorized)
				io.WriteString(writer, `{"code":401}`)
				return
			}
			require.Equal(t, "Bearer new-access", request.Header.Get("Authorization"))
			require.Empty(t, request.Header.Get("Content-Encoding"))
			io.WriteString(writer, `{"code":0,"data":{"CreditGroups":[{"Kind":"plan_base","CycleTotalCapacity":"500","CycleRemainCapacity":"300","CycleUsedCapacity":"200"}]}}`)
		default:
			t.Errorf("unexpected endpoint %s", request.URL.Path)
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{
		"access_token": "original-access", "refresh_token": "original-refresh", "base_url": upstream.URL,
		"expires_at": time.Now().Add(time.Hour).UnixMilli(),
	}}
	repo := &workBuddyCopyRepo{account: account}
	service := &AccountUsageService{accountRepo: repo, workBuddyGateway: &OpenAIGatewayService{accountRepo: repo}}
	data, err := service.workBuddyMeter(context.Background(), account, "/billing/meter/get-user-resource-summary", nil)
	require.NoError(t, err)
	require.Equal(t, 300.0, *workBuddyUsageTestWindow(t, parseWorkBuddyCreditSummary(data, account), "total").Remaining)
	require.Equal(t, int32(1), refreshes.Load())
	stored, err := repo.GetByID(context.Background(), 91)
	require.NoError(t, err)
	require.Equal(t, "new-refresh", stored.GetCredential("refresh_token"))
}

func TestWorkBuddyUsageEnterpriseEndpoint(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		require.Equal(t, "team-usage-test", request.Header.Get("X-Enterprise-Id"))
		require.Equal(t, "team-usage-test", request.Header.Get("X-Tenant-Id"))
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/billing/meter/get-user-resource-summary":
			io.WriteString(writer, `{"code":0,"data":{"Packages":[]}}`)
		case "/billing/meter/get-enterprise-user-usage":
			io.WriteString(writer, `{"code":0,"data":{"limitNum":"1000","credit":"250","cycleResetTime":"2027-01-01 00:00:00"}}`)
		default:
			t.Errorf("unexpected enterprise meter endpoint %s", request.URL.Path)
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	account := &Account{ID: 91, Platform: PlatformWorkBuddy, Type: AccountTypeOAuth, Credentials: map[string]any{
		"access_token": "enterprise-test-access", "enterprise_id": "team-usage-test", "base_url": upstream.URL,
	}}
	repo := &workBuddyCopyRepo{account: account}
	service := &AccountUsageService{accountRepo: repo, workBuddyGateway: &OpenAIGatewayService{accountRepo: repo}}
	info, err := service.GetUsage(context.Background(), 91)
	require.NoError(t, err)
	require.Empty(t, info.Error)
	require.Equal(t, "Enterprise", info.WorkBuddyUsage.Plan)
	require.Equal(t, 750.0, *workBuddyUsageTestWindow(t, info.WorkBuddyUsage, "total").Remaining)
}
