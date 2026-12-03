package agentruntimestate

import (
	"context"
	"errors"
	"testing"
)

func TestPrefixCacheHitPct(t *testing.T) {
	if got := prefixCacheHitPct(0, 0); got != nil {
		t.Fatalf("prefixCacheHitPct(0, 0) = %v, want nil", *got)
	}
	if got := prefixCacheHitPct(100, 300); got == nil || *got != 75.0 {
		t.Fatalf("prefixCacheHitPct(100, 300) = %v, want 75.0", got)
	}
	if got := prefixCacheHitPct(700, 1500); got == nil || *got != 68.2 {
		t.Fatalf("prefixCacheHitPct(700, 1500) = %v, want 68.2", got)
	}
}

func TestTenantModelUsageRejectsInvalidArguments(t *testing.T) {
	var nilSvc *Service
	if _, err := nilSvc.TenantModelUsage(context.Background(), TenantModelUsageQuery{TenantID: "tenant_acme"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("nil service err = %v, want ErrInvalid", err)
	}
	svc := &Service{}
	if _, err := svc.TenantModelUsage(context.Background(), TenantModelUsageQuery{TenantID: ""}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty tenant err = %v, want ErrInvalid", err)
	}
}
