package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type WorkBuddyCreditWindow struct {
	Kind            string     `json:"kind"`
	Used            *float64   `json:"used,omitempty"`
	Limit           *float64   `json:"limit,omitempty"`
	Remaining       *float64   `json:"remaining,omitempty"`
	Utilization     *float64   `json:"utilization,omitempty"`
	ResetsAt        *time.Time `json:"resets_at,omitempty"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
	ExpiringCredits *float64   `json:"expiring_credits,omitempty"`
	Outlasts        *float64   `json:"outlasts,omitempty"`
}

type WorkBuddyUsage struct {
	Plan    string                  `json:"plan"`
	Windows []WorkBuddyCreditWindow `json:"windows"`
	Partial bool                    `json:"partial,omitempty"`
}

type workBuddyUsageCache struct {
	identity  [sha256.Size]byte
	info      *UsageInfo
	timestamp time.Time
}

type workBuddyMeterError struct {
	status  int
	message string
}

func (err *workBuddyMeterError) Error() string {
	return err.message
}

func workBuddyUsageIdentity(account *Account) [sha256.Size]byte {
	return sha256.Sum256([]byte(strings.Join([]string{
		account.Type, account.GetCredential("site"), account.GetCredential("base_url"),
		account.GetCredential("uid"), account.GetCredential("domain"),
		account.GetCredential("enterprise_id"), account.GetCredential("access_token"),
	}, "\x00")))
}

func (s *AccountUsageService) getWorkBuddyUsage(ctx context.Context, account *Account, force bool) (*UsageInfo, error) {
	now := time.Now()
	if account.Type != AccountTypeOAuth {
		return &UsageInfo{
			Source: "active", UpdatedAt: &now, ErrorCode: "quota_unknown",
			Error: "WorkBuddy API Key不提供官方积分查询，请到WorkBuddy查看余额",
		}, nil
	}
	if s.workBuddyGateway == nil {
		return nil, errors.New("WorkBuddy积分查询服务未配置")
	}
	identity := workBuddyUsageIdentity(account)
	readCache := func() *UsageInfo {
		if force || s.cache == nil {
			return nil
		}
		value, found := s.cache.workBuddyCache.Load(account.ID)
		if !found {
			return nil
		}
		cached, ok := value.(*workBuddyUsageCache)
		if !ok || cached.identity != identity {
			return nil
		}
		ttl := apiCacheTTL
		if cached.info.Error != "" || (cached.info.WorkBuddyUsage != nil && cached.info.WorkBuddyUsage.Partial) {
			ttl = apiErrorCacheTTL
		}
		if time.Since(cached.timestamp) >= ttl {
			return nil
		}
		copy := *cached.info
		return &copy
	}
	if cached := readCache(); cached != nil {
		return cached, nil
	}
	fetch := func() (any, error) {
		if cached := readCache(); cached != nil {
			return cached, nil
		}
		info := s.fetchWorkBuddyUsage(ctx, account)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if s.cache != nil {
			s.cache.workBuddyCache.Store(account.ID, &workBuddyUsageCache{identity: identity, info: info, timestamp: time.Now()})
		}
		return info, nil
	}
	if s.cache == nil {
		result, err := fetch()
		if err != nil {
			return nil, err
		}
		return result.(*UsageInfo), nil
	}
	result, err, _ := s.cache.apiFlight.Do(fmt.Sprintf("workbuddy:%d:%x", account.ID, identity), fetch)
	if err != nil {
		return nil, err
	}
	copy := *result.(*UsageInfo)
	return &copy, nil
}

func (s *AccountUsageService) fetchWorkBuddyUsage(ctx context.Context, account *Account) *UsageInfo {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	now := time.Now()
	info := &UsageInfo{Source: "active", UpdatedAt: &now}
	summary, err := s.workBuddyMeter(ctx, account, "/billing/meter/get-user-resource-summary", nil)
	if err != nil {
		info.Error = err.Error()
		info.ErrorCode = "usage_unavailable"
		var meterError *workBuddyMeterError
		if errors.As(err, &meterError) {
			switch meterError.status {
			case http.StatusUnauthorized:
				info.ErrorCode = "unauthenticated"
			case http.StatusTooManyRequests:
				info.ErrorCode = "rate_limited"
			case 0:
				info.ErrorCode = "network_error"
			}
		}
		return info
	}
	usage := parseWorkBuddyCreditSummary(summary, account)
	info.WorkBuddyUsage = usage
	if len(usage.Windows) == 0 && account.GetCredential("enterprise_id") != "" {
		enterprise, fetchErr := s.workBuddyMeter(ctx, account, "/billing/meter/get-enterprise-user-usage", nil)
		if fetchErr != nil {
			info.ErrorCode, info.Error = "usage_unavailable", fetchErr.Error()
			return info
		}
		info.WorkBuddyUsage = parseWorkBuddyEnterpriseUsage(enterprise, usage.Plan)
	} else {
		packages, partial := s.workBuddyPackages(ctx, account, now)
		completeWorkBuddyCredits(usage, summary, packages, account, now)
		usage.Partial = usage.Partial || partial
	}
	if len(info.WorkBuddyUsage.Windows) == 0 {
		info.ErrorCode = "quota_unknown"
		info.Error = "WorkBuddy未返回可读取的积分额度"
	}
	checked := time.Now()
	info.UpdatedAt = &checked
	return info
}

func (s *AccountUsageService) workBuddyMeter(ctx context.Context, account *Account, endpoint string, payload map[string]any) (map[string]any, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, errors.New("无法构造WorkBuddy积分请求")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, workBuddyBaseURL(account)+endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("WorkBuddy积分接口地址无效")
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := s.workBuddyGateway.doWorkBuddyUpstream(request, "", account)
	if err != nil {
		return nil, &workBuddyMeterError{message: "WorkBuddy积分服务暂不可用"}
	}
	defer response.Body.Close()
	content, err := io.ReadAll(io.LimitReader(response.Body, (4<<20)+1))
	if err != nil || len(content) > 4<<20 {
		return nil, &workBuddyMeterError{status: response.StatusCode, message: "WorkBuddy积分响应无法读取"}
	}
	var envelope struct {
		Code json.Number    `json:"code"`
		Data map[string]any `json:"data"`
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.UseNumber()
	decodeErr := decoder.Decode(&envelope)
	code, codeErr := envelope.Code.Int64()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, &workBuddyMeterError{status: response.StatusCode, message: fmt.Sprintf("WorkBuddy积分查询失败（HTTP %d）", response.StatusCode)}
	}
	if decodeErr != nil || codeErr != nil || decoder.Decode(new(any)) != io.EOF {
		return nil, &workBuddyMeterError{status: response.StatusCode, message: "WorkBuddy返回了无法解析的积分数据"}
	}
	if code != 0 {
		return nil, &workBuddyMeterError{status: response.StatusCode, message: fmt.Sprintf("WorkBuddy积分查询失败（code %d）", code)}
	}
	if envelope.Data == nil {
		return nil, &workBuddyMeterError{status: response.StatusCode, message: "WorkBuddy未返回积分数据"}
	}
	return envelope.Data, nil
}

var workBuddyPaidPackages = []string{
	"TCACA_code_002_AkiJS3ZHF5", "TCACA_code_005_maRGyrHhw1", "TCACA_code_003_FAnt7lcmRT",
	"TCACA_code_023_4xbGhMrE6q", "TCACA_code_026_BaESVICNoi", "TCACA_code_027_0FCGVA6vSa",
	"TCACA_code_043_6oIkxT7Z0S", "TCACA_code_009_0XmEQc2xOf", "TCACA_code_038_OhvqZtiPKr", "TCACA_code_036_lupO5WgNdG",
}

var workBuddyFreePackages = []string{
	"TCACA_code_001_PqouKr6QWV", "TCACA_code_008_cfWoLwvjU4", "TCACA_code_035_ArVxJcGDsm",
	"TCACA_code_006_DbXS0lrypC", "TCACA_code_039_KRcQj7wUat", "TCACA_code_040_mi9rCYg46x",
	"TCACA_code_007_nzdH5h4Nl0", "TCACA_code_028_NtpWi0jzXs", "TCACA_code_037_WxOD3MpI2o",
	"TCACA_code_029_6wCGEWquYy", "TCACA_code_030_BjSt89qTvr",
}

func (s *AccountUsageService) workBuddyPackages(ctx context.Context, account *Account, now time.Time) ([]map[string]any, bool) {
	beijing := now.In(time.FixedZone("UTC+8", 8*60*60)).Format("2006-01-02")
	lists := []struct {
		endpoint string
		payload  map[string]any
	}{
		{"/billing/meter/get-user-resource-paid-packages", map[string]any{"PackageCodes": workBuddyPaidPackages, "NeedRenewInfo": true}},
		{"/billing/meter/get-user-resource-free-packages", map[string]any{
			"PackageCodes": workBuddyFreePackages, "SlicePeriodStartTime": beijing + " 00:00:00", "SlicePeriodEndTime": beijing + " 23:59:59",
		}},
	}
	var packages []map[string]any
	partial := false
	for _, list := range lists {
		for page := 1; ; page++ {
			list.payload["PageNumber"], list.payload["PageSize"], list.payload["Status"] = page, 200, []int{0, 3}
			data, err := s.workBuddyMeter(ctx, account, list.endpoint, list.payload)
			if err != nil {
				partial = true
				break
			}
			items, ok := data["Accounts"].([]any)
			if !ok {
				partial = true
				break
			}
			for _, item := range items {
				if resource, ok := item.(map[string]any); ok {
					packages = append(packages, resource)
				} else {
					partial = true
				}
			}
			total, totalKnown := workBuddyCapacity(data["TotalCount"])
			if len(items) < 200 || (totalKnown && page*200 >= int(total)) {
				break
			}
		}
	}
	return packages, partial
}

func workBuddyCapacity(value any) (float64, bool) {
	if value == nil {
		return 0, false
	}
	text := fmt.Sprint(value)
	if text == "" || strings.TrimSpace(text) != text {
		return 0, false
	}
	number, err := strconv.ParseFloat(text, 64)
	return number, err == nil && number >= 0 && !math.IsNaN(number) && !math.IsInf(number, 0)
}

func workBuddyCreditWindow(kind string, resource map[string]any) (WorkBuddyCreditWindow, bool) {
	total, hasTotal := workBuddyCapacity(resource["CycleTotalCapacity"])
	remaining, hasRemaining := workBuddyCapacity(resource["CycleRemainCapacity"])
	used, hasUsed := workBuddyCapacity(resource["CycleUsedCapacity"])
	window := WorkBuddyCreditWindow{Kind: kind}
	if !hasTotal {
		if hasRemaining && (resource["CycleTotalCapacity"] == nil || resource["CycleTotalCapacity"] == "") {
			window.Kind, window.Remaining = "prepaid", &remaining
			return window, true
		}
		return window, false
	}
	if !hasUsed && !hasRemaining {
		return window, false
	}
	if !hasUsed {
		used = math.Max(0, total-remaining)
	}
	if !hasRemaining {
		remaining = math.Max(0, total-used)
	}
	window.Used, window.Limit, window.Remaining = &used, &total, &remaining
	if total > 0 {
		percentage := 100 * used / total
		window.Utilization = &percentage
	}
	return window, true
}

func addWorkBuddyCredits(target *WorkBuddyCreditWindow, source WorkBuddyCreditWindow) {
	if target.Remaining == nil {
		remaining := 0.0
		target.Remaining = &remaining
	}
	*target.Remaining += *source.Remaining
	if source.Limit == nil {
		return
	}
	if target.Limit == nil {
		limit, used := 0.0, 0.0
		target.Limit, target.Used = &limit, &used
	}
	*target.Limit += *source.Limit
	*target.Used += *source.Used
	if *target.Limit > 0 {
		percentage := 100 * *target.Used / *target.Limit
		target.Utilization = &percentage
	}
}

func workBuddyPlanPackage(code string, summary map[string]any, account *Account) bool {
	if code == "" {
		return false
	}
	if code == workBuddyString(summary["SubscriptionPackageCode"]) {
		return true
	}
	switch code {
	case "TCACA_code_002_AkiJS3ZHF5", "TCACA_code_005_maRGyrHhw1", "TCACA_code_003_FAnt7lcmRT",
		"TCACA_code_023_4xbGhMrE6q", "TCACA_code_026_BaESVICNoi", "TCACA_code_027_0FCGVA6vSa",
		"TCACA_code_043_6oIkxT7Z0S", "TCACA_code_035_ArVxJcGDsm", "TCACA_code_039_KRcQj7wUat", "TCACA_code_040_mi9rCYg46x":
		return true
	case "TCACA_code_008_cfWoLwvjU4":
		return account.GetCredential("site") != WorkBuddySiteAI
	}
	return false
}

func parseWorkBuddyCreditSummary(summary map[string]any, account *Account) *WorkBuddyUsage {
	usage := &WorkBuddyUsage{Plan: workBuddyString(summary["SubscriptionPackageName"], account.GetCredential("plan")), Windows: []WorkBuddyCreditWindow{}}
	if usage.Plan == "" {
		if paid, known := summary["IsPaidUser"].(bool); known {
			usage.Plan = "Free plan"
			if paid {
				usage.Plan = "Pro"
			}
		}
	}
	plan := WorkBuddyCreditWindow{Kind: "plan"}
	extra := WorkBuddyCreditWindow{Kind: "extra"}
	prepaid := WorkBuddyCreditWindow{Kind: "prepaid"}
	groups, _ := summary["CreditGroups"].([]any)
	resources, _ := summary["Packages"].([]any)
	knownGroups := make([]any, 0, len(groups))
	for _, item := range groups {
		resource, ok := item.(map[string]any)
		if !ok {
			usage.Partial = true
			continue
		}
		if _, known := workBuddyCapacity(resource["CycleTotalCapacity"]); known {
			knownGroups = append(knownGroups, resource)
		} else if resource["CycleTotalCapacity"] != nil && resource["CycleTotalCapacity"] != "" {
			usage.Partial = true
		}
	}
	if len(knownGroups) > 0 {
		resources = knownGroups
	}
	for _, item := range resources {
		resource, ok := item.(map[string]any)
		if !ok {
			usage.Partial = true
			continue
		}
		kind := "extra"
		if (len(knownGroups) > 0 && resource["Kind"] == "plan_base") || (len(knownGroups) == 0 && workBuddyPlanPackage(workBuddyString(resource["PackageCode"]), summary, account)) {
			kind = "plan"
		}
		window, valid := workBuddyCreditWindow(kind, resource)
		if !valid {
			usage.Partial = true
			continue
		}
		switch window.Kind {
		case "plan":
			addWorkBuddyCredits(&plan, window)
		case "extra":
			addWorkBuddyCredits(&extra, window)
		case "prepaid":
			addWorkBuddyCredits(&prepaid, window)
		}
	}
	if len(knownGroups) > 0 {
		packages, _ := summary["Packages"].([]any)
		for _, item := range packages {
			resource, ok := item.(map[string]any)
			if !ok {
				continue
			}
			window, valid := workBuddyCreditWindow("prepaid", resource)
			if valid && window.Limit == nil {
				addWorkBuddyCredits(&prepaid, window)
			}
		}
	}
	if plan.Limit != nil {
		usage.Windows = append(usage.Windows, plan)
	}
	if extra.Limit != nil && *extra.Limit > 0 {
		usage.Windows = append(usage.Windows, extra)
	}
	if plan.Limit != nil || extra.Limit != nil {
		total := WorkBuddyCreditWindow{Kind: "total"}
		if plan.Remaining != nil {
			addWorkBuddyCredits(&total, plan)
		}
		if extra.Remaining != nil {
			addWorkBuddyCredits(&total, extra)
		}
		usage.Windows = append(usage.Windows, total)
	}
	if prepaid.Remaining != nil {
		usage.Windows = append(usage.Windows, prepaid)
	}
	return usage
}

func workBuddyCreditTime(value any) *time.Time {
	if milliseconds, valid := workBuddyCapacity(value); valid && milliseconds > 0 {
		parsed := time.UnixMilli(int64(milliseconds)).UTC()
		return &parsed
	}
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		parsed, err = time.ParseInLocation("2006-01-02 15:04:05", text, time.FixedZone("UTC+8", 8*60*60))
	}
	if err != nil {
		return nil
	}
	parsed = parsed.UTC()
	return &parsed
}

func workBuddyPackageEnd(resource map[string]any) *time.Time {
	for _, field := range []string{"DeductionEndTime", "ExpiredTime", "CycleEndTime"} {
		if parsed := workBuddyCreditTime(resource[field]); parsed != nil {
			return parsed
		}
	}
	return nil
}

func workBuddyPackageRemaining(resource map[string]any) (float64, bool) {
	for _, field := range []string{"CycleCapacityRemainPrecise", "CycleCapacityRemain"} {
		if resource[field] != nil && resource[field] != "" {
			return workBuddyCapacity(resource[field])
		}
	}
	return 0, false
}

func workBuddyExtraPackage(code string, account *Account) bool {
	switch code {
	case "TCACA_code_028_NtpWi0jzXs", "TCACA_code_037_WxOD3MpI2o", "TCACA_code_009_0XmEQc2xOf",
		"TCACA_code_038_OhvqZtiPKr", "TCACA_code_036_lupO5WgNdG", "TCACA_code_007_nzdH5h4Nl0",
		"TCACA_code_029_6wCGEWquYy", "TCACA_code_030_BjSt89qTvr":
		return true
	case "TCACA_code_008_cfWoLwvjU4", "TCACA_code_006_DbXS0lrypC":
		return account.GetCredential("site") == WorkBuddySiteAI
	}
	return false
}

func workBuddyPackageCredits(resource map[string]any) (float64, float64, bool) {
	capacity, valid := workBuddyCapacity(resource["CycleCapacitySizePrecise"])
	remaining, readable := workBuddyPackageRemaining(resource)
	if fmt.Sprint(resource["CapacityType"]) == "4" {
		slices, _ := resource["SlicePeriodUsageDetails"].([]any)
		if len(slices) > 0 {
			if slice, ok := slices[0].(map[string]any); ok {
				capacity, valid = workBuddyCapacity(slice["SlicePeriodCapacitySizePrecise"])
				remaining, readable = workBuddyCapacity(slice["SlicePeriodCapacityRemainPrecise"])
			}
		}
	}
	return capacity, remaining, valid && readable
}

func completeWorkBuddyCredits(usage *WorkBuddyUsage, summary map[string]any, packages []map[string]any, account *Account, now time.Time) {
	counted := make(map[string]bool)
	prepaidCodes := make(map[string]bool)
	resources, _ := summary["Packages"].([]any)
	for _, item := range resources {
		if resource, ok := item.(map[string]any); ok {
			code := workBuddyString(resource["PackageCode"])
			counted[code] = true
			window, valid := workBuddyCreditWindow("prepaid", resource)
			if valid && window.Limit == nil {
				prepaidCodes[code] = true
			}
		}
	}
	base, extra, total := -1, -1, -1
	for index, window := range usage.Windows {
		switch window.Kind {
		case "plan":
			base = index
		case "extra":
			extra = index
		case "total":
			total = index
		}
	}
	if base >= 0 && extra < 0 {
		missing := WorkBuddyCreditWindow{Kind: "extra"}
		for _, resource := range packages {
			code := workBuddyString(resource["PackageCode"])
			end := workBuddyPackageEnd(resource)
			if counted[code] || !workBuddyExtraPackage(code, account) || (end != nil && !end.After(now)) {
				continue
			}
			capacity, remaining, valid := workBuddyPackageCredits(resource)
			if !valid || capacity <= 0 {
				continue
			}
			remaining = math.Min(remaining, capacity)
			used := capacity - remaining
			addWorkBuddyCredits(&missing, WorkBuddyCreditWindow{Kind: "extra", Used: &used, Limit: &capacity, Remaining: &remaining})
		}
		if missing.Limit != nil {
			extra = len(usage.Windows)
			usage.Windows = append(usage.Windows, missing)
			if total >= 0 {
				addWorkBuddyCredits(&usage.Windows[total], missing)
			}
		}
	}
	for _, resource := range packages {
		code := workBuddyString(resource["PackageCode"])
		capacityType := fmt.Sprint(resource["CapacityType"])
		if base >= 0 && (code == workBuddyString(summary["SubscriptionPackageCode"]) || (workBuddyString(summary["SubscriptionPackageCode"]) == "" && capacityType == "4" && workBuddyPlanPackage(code, summary, account))) {
			reset := workBuddyCreditTime(resource["CycleEndTime"])
			if reset != nil && reset.After(now) {
				usage.Windows[base].ResetsAt = reset
				if total >= 0 {
					usage.Windows[total].ResetsAt = reset
				}
			}
		}
	}
	for _, resource := range packages {
		code := workBuddyString(resource["PackageCode"])
		if (!counted[code] && !workBuddyExtraPackage(code, account)) || code == "TCACA_code_001_PqouKr6QWV" || fmt.Sprint(resource["CapacityType"]) == "4" {
			continue
		}
		remaining, valid := workBuddyPackageRemaining(resource)
		end := workBuddyPackageEnd(resource)
		if !valid || remaining <= 0 || end == nil || !end.After(now) {
			continue
		}
		kind := "extra"
		if prepaidCodes[code] {
			kind = "prepaid"
		} else if workBuddyPlanPackage(code, summary, account) {
			kind = "plan"
		}
		for index := range usage.Windows {
			window := &usage.Windows[index]
			if window.Kind != kind && (window.Kind != "total" || kind == "prepaid") {
				continue
			}
			if window.ExpiresAt == nil || end.Before(*window.ExpiresAt) {
				amount := remaining
				window.ExpiresAt, window.ExpiringCredits = end, &amount
			} else if end.Equal(*window.ExpiresAt) {
				*window.ExpiringCredits += remaining
			}
			if kind == "extra" && window.Kind == "total" && window.ResetsAt != nil && end.After(*window.ResetsAt) {
				if window.Outlasts == nil {
					amount := 0.0
					window.Outlasts = &amount
				}
				*window.Outlasts += remaining
			}
		}
	}
	if total >= 0 && extra >= 0 && usage.Windows[total].Outlasts != nil {
		*usage.Windows[total].Outlasts = math.Min(*usage.Windows[total].Outlasts, *usage.Windows[extra].Remaining)
	}
}

func parseWorkBuddyEnterpriseUsage(data map[string]any, plan string) *WorkBuddyUsage {
	usage := &WorkBuddyUsage{Plan: plan, Windows: []WorkBuddyCreditWindow{}}
	if usage.Plan == "" || usage.Plan == "Free plan" {
		usage.Plan = "Enterprise"
	}
	window, known := workBuddyCreditWindow("total", map[string]any{"CycleTotalCapacity": data["limitNum"], "CycleUsedCapacity": data["credit"]})
	if known {
		window.ResetsAt = workBuddyCreditTime(data["cycleResetTime"])
		usage.Windows = append(usage.Windows, window)
	}
	return usage
}
